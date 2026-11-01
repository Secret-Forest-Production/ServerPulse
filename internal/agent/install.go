package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
)

const (
	serviceUser    = "serverpulse"
	serviceName    = "serverpulse-agent"
	unitPath       = "/etc/systemd/system/serverpulse-agent.service"
	defaultBinPath = "/usr/local/bin/serverpulse"
	stateDir       = "/var/lib/serverpulse"
)

type installOptions struct {
	NodeID           string
	DisplayName      string
	Mode             string
	Listen           string
	TokenName        string
	TokenScope       string
	TokenHash        string
	ClusterTokenHash string
	Workers          []string // "node_id=host:port"
	ConfigPath       string
	BinPath          string
	Force            bool
	NoStart          bool
	Yes              bool
}

// installer performs the install against the real system. Every side effect
// goes through root (path prefix), run (commands), executable and health so
// tests can drive it against a temp dir with fake commands.
type installer struct {
	root        string
	out         io.Writer
	in          *bufio.Reader
	interactive bool
	run         func(name string, args ...string) (string, error)
	executable  func() (string, error)
	health      func(ctx context.Context, addr string) error
}

func newSystemInstaller(in io.Reader, out io.Writer) *installer {
	return &installer{
		out:         out,
		in:          bufio.NewReader(in),
		interactive: isTerminal(in),
		run:         runCommand,
		executable:  os.Executable,
		health:      waitHealthy,
	}
}

func (i *installer) path(p string) string { return filepath.Join(i.root, p) }

func (i *installer) step(format string, args ...any) {
	fmt.Fprintf(i.out, "==> "+format+"\n", args...)
}

func (i *installer) install(ctx context.Context, o installOptions) error {
	cfgPath := i.path(o.ConfigPath)
	_, statErr := os.Stat(cfgPath)
	writeConfig := errors.Is(statErr, os.ErrNotExist) || o.Force

	if writeConfig && i.interactive && !o.Yes {
		i.prompt(&o)
	}

	// 1. Binary
	i.step("Installing binary to %s", o.BinPath)
	if err := i.installBinary(o.BinPath); err != nil {
		return err
	}

	// 2. Service user
	i.step("Ensuring system user %q", serviceUser)
	dockerGroup, err := i.ensureUser()
	if err != nil {
		return err
	}

	// 3. Config
	var tok tokenSetup
	var clusterToken string
	if writeConfig {
		i.step("Writing %s", o.ConfigPath)
		params, t, ct, err := buildParams(o)
		if err != nil {
			return exitcode.Wrap(exitcode.Usage, err)
		}
		tok, clusterToken = t, ct
		raw, err := RenderConfig(params)
		if err != nil {
			return err
		}
		if err := i.writeFile(o.ConfigPath, raw, 0o600); err != nil {
			return err
		}
		if _, err := i.run("chown", serviceUser+":"+serviceUser, cfgPath); err != nil {
			return err
		}
	} else {
		i.step("Keeping existing %s (use --force to regenerate)", o.ConfigPath)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := config.ParseAgent(raw)
	if err != nil {
		return exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s: %w", o.ConfigPath, err))
	}

	// 4. systemd unit
	i.step("Installing systemd unit %s", unitPath)
	group := serviceUser
	if dockerGroup {
		group = "docker"
	}
	unit, err := renderUnit(unitParams{BinPath: o.BinPath, ConfigPath: o.ConfigPath, Group: group})
	if err != nil {
		return err
	}
	if err := i.writeFile(unitPath, unit, 0o644); err != nil {
		return err
	}
	if _, err := i.run("systemctl", "daemon-reload"); err != nil {
		return err
	}

	addr, resolveErr := netutil.ResolveListen(cfg.Listen)
	if o.NoStart {
		i.step("Skipping start (--no-start). Start later with: sudo systemctl enable --now %s", serviceName)
	} else {
		// 5. (Re)start: restart also picks up a new binary on upgrade.
		i.step("Starting %s", serviceName)
		if _, err := i.run("systemctl", "enable", serviceName); err != nil {
			return err
		}
		if _, err := i.run("systemctl", "restart", serviceName); err != nil {
			return err
		}

		// 6. Health check over the same address the CLI will use.
		if resolveErr != nil {
			return fmt.Errorf("agent started but its listen address cannot be resolved: %w", resolveErr)
		}
		i.step("Waiting for the agent to answer on %s", addr)
		hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := i.health(hctx, addr); err != nil {
			fmt.Fprintf(i.out, "\nThe agent did not become healthy. Check its log:\n  journalctl -u %s -n 30 --no-pager\n", serviceName)
			return exitcode.Wrap(exitcode.Unreachable, err)
		}
	}

	i.summary(cfg, addr, tok, clusterToken, o)
	return nil
}

// prompt fills the options a first-time user is most likely to get wrong,
// offering the flag value (or a sensible default) as the default answer.
func (i *installer) prompt(o *installOptions) {
	fmt.Fprintln(i.out, "Setting up a new agent config. Press Enter to accept the [default].")
	o.NodeID = i.ask("Node ID (e.g. stb-1, stb-2, vps)", o.NodeID)
	o.Mode = i.ask("Mode: master (STB 1) or worker (all other nodes)", o.Mode)
	if o.TokenHash == "" {
		o.TokenHash = i.ask("sha256 of an existing token, printed when you installed the first node (empty = create a new token)", "")
	}
	fmt.Fprintln(i.out)
}

func (i *installer) ask(question, def string) string {
	if def != "" {
		fmt.Fprintf(i.out, "%s [%s]: ", question, def)
	} else {
		fmt.Fprintf(i.out, "%s: ", question)
	}
	line, _ := i.in.ReadString('\n')
	if v := strings.TrimSpace(line); v != "" {
		return v
	}
	return def
}

func buildParams(o installOptions) (ConfigParams, tokenSetup, string, error) {
	tok, err := setupToken(o.TokenName, o.TokenScope, o.TokenHash)
	if err != nil {
		return ConfigParams{}, tokenSetup{}, "", err
	}
	p := ConfigParams{
		Generator:          "install",
		NodeID:             o.NodeID,
		DisplayName:        o.DisplayName,
		Mode:               o.Mode,
		Listen:             o.Listen,
		Tokens:             []config.Token{tok.Token},
		ClusterTokenSHA256: o.ClusterTokenHash,
	}
	for _, w := range o.Workers {
		id, addr, ok := strings.Cut(w, "=")
		if !ok {
			return ConfigParams{}, tokenSetup{}, "", fmt.Errorf("--worker %q must look like node_id=host:port", w)
		}
		p.Workers = append(p.Workers, config.Worker{NodeID: id, Address: addr})
	}
	var clusterToken string
	if o.Mode == "master" && len(p.Workers) > 0 {
		if clusterToken, err = auth.NewToken(); err != nil {
			return ConfigParams{}, tokenSetup{}, "", err
		}
		p.ClusterToken = clusterToken
	}
	return p, tok, clusterToken, nil
}

func (i *installer) installBinary(dst string) error {
	src, err := i.executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(src); err == nil {
		src = resolved
	}
	target := i.path(dst)
	if same, _ := filepath.Abs(src); same == target {
		fmt.Fprintln(i.out, "    already running from the install location")
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	// Write then rename: replacing a running binary in place fails with
	// "text file busy", a rename does not.
	return i.writeFile(dst, data, 0o755)
}

func (i *installer) ensureUser() (dockerGroup bool, err error) {
	if _, err := i.run("id", "-u", serviceUser); err != nil {
		shell := "/bin/false"
		for _, s := range []string{"/usr/sbin/nologin", "/sbin/nologin"} {
			if _, err := os.Stat(i.path(s)); err == nil {
				shell = s
				break
			}
		}
		if _, err := i.run("useradd", "--system", "--no-create-home", "--shell", shell, serviceUser); err != nil {
			return false, err
		}
		fmt.Fprintf(i.out, "    created user %s\n", serviceUser)
	}
	if _, err := i.run("getent", "group", "docker"); err != nil {
		fmt.Fprintln(i.out, "    warning: no \"docker\" group found; container data will be unavailable")
		return false, nil
	}
	if _, err := i.run("usermod", "-aG", "docker", serviceUser); err != nil {
		return false, err
	}
	return true, nil
}

func (i *installer) writeFile(p string, data []byte, mode os.FileMode) error {
	full := i.path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".new"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil { // WriteFile's mode is subject to umask
		return err
	}
	return os.Rename(tmp, full)
}

func (i *installer) summary(cfg *config.Agent, addr string, tok tokenSetup, clusterToken string, o installOptions) {
	w := i.out
	if addr == "" {
		addr = cfg.Listen
	}
	fmt.Fprintf(w, "\nServerPulse agent installed: node %s (%s), listening on %s\n", cfg.NodeID, cfg.Mode, addr)

	if tok.Plaintext != "" {
		fmt.Fprintf(w, "\nAccess token for your laptop/CLI. Shown only once, save it in a password manager:\n\n  %s\n", tok.Plaintext)
	}

	fmt.Fprintf(w, "\nTest from your laptop:\n\n  grpcurl -plaintext -import-path proto -proto serverpulse/v1/pulse.proto \\\n    -H \"authorization: Bearer <TOKEN>\" %s serverpulse.v1.PulseService/GetCluster\n", addr)

	hash := tok.Token.SHA256
	if hash == "" && len(cfg.Auth.Tokens) > 0 {
		hash = cfg.Auth.Tokens[0].SHA256
		o.TokenName, o.TokenScope = cfg.Auth.Tokens[0].Name, cfg.Auth.Tokens[0].Scope
	}
	next := fmt.Sprintf("sudo ./serverpulse agent install --node-id NEXT-ID --mode worker \\\n    --token-name %s --token-scope %s --token-hash %s", o.TokenName, o.TokenScope, hash)
	if clusterToken != "" {
		next += " \\\n    --cluster-token-hash " + auth.Hash(clusterToken)
	}
	fmt.Fprintf(w, "\nInstall the next node (copy the binary there, replace NEXT-ID):\n\n  %s\n\n", next)
	if clusterToken != "" {
		fmt.Fprintf(w, "Add more workers to this master later (prints the command for the worker):\n\n  sudo serverpulse agent worker add NODE_ID=HOST[:PORT]\n\n")
	}
}

func runCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func waitHealthy(ctx context.Context, addr string) error {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	client := healthpb.NewHealthClient(conn)
	var lastErr error
	for {
		resp, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
		if err == nil && resp.GetStatus() == healthpb.HealthCheckResponse_SERVING {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return fmt.Errorf("agent not healthy: %w", lastErr)
			}
			return errors.New("agent not healthy")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// requireLinuxRoot guards commands that change the system.
func requireLinuxRoot() error {
	if runtime.GOOS != "linux" {
		return exitcode.Wrap(exitcode.Usage, fmt.Errorf("this command only works on Linux with systemd (current OS: %s)", runtime.GOOS))
	}
	if os.Geteuid() != 0 {
		return exitcode.Wrap(exitcode.Usage, errors.New("this command must be run as root (use sudo)"))
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return exitcode.Wrap(exitcode.Usage, errors.New("systemctl not found; this command needs systemd"))
	}
	return nil
}

func (i *installer) uninstall(purge bool, binPath string) error {
	i.step("Stopping and disabling %s", serviceName)
	_, _ = i.run("systemctl", "disable", "--now", serviceName)
	if err := os.Remove(i.path(unitPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The storage drop-in (`agent storage init`) belongs to the unit.
	if err := os.RemoveAll(i.path(unitPath + ".d")); err != nil {
		return err
	}
	if _, err := i.run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if !purge {
		fmt.Fprintf(i.out, "\nService removed. Config in %s and the binary were kept (use --purge to remove everything).\n", filepath.Dir(config.DefaultAgentPath))
		return nil
	}
	i.step("Removing config, data, binary and user")
	for _, p := range []string{filepath.Dir(config.DefaultAgentPath), stateDir} {
		if err := os.RemoveAll(i.path(p)); err != nil {
			return err
		}
	}
	if err := os.Remove(i.path(binPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, _ = i.run("userdel", serviceUser)
	fmt.Fprintln(i.out, "\nServerPulse agent fully removed.")
	return nil
}
