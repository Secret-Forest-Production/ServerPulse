package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newConfigCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage the CLI config (endpoints and token)",
	}
	cmd.AddCommand(newConfigInitCmd(configPath), newConfigAddCmd(configPath), newConfigRemoveCmd(configPath),
		newConfigListCmd(configPath), newConfigValidateCmd(configPath), newConfigPathCmd(configPath))
	return cmd
}

func newConfigInitCmd(configPath *string) *cobra.Command {
	var (
		endpoints []string
		token     string
		system    bool
		force     bool
		yes       bool
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create the CLI config, then test the connection to every endpoint",
		Example: `  serverpulse config init
  serverpulse config init --endpoint home=stb-1:7443 --endpoint vps=vps:7443 --token spk_... --yes
  sudo serverpulse config init --system   # shared /etc/serverpulse/cli.yaml for every user on a node`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			in := bufio.NewReader(cmd.InOrStdin())
			out := cmd.OutOrStdout()
			interactive := !yes && isTerminal(cmd.InOrStdin())

			cfg := cliconfig.Default()
			for _, e := range endpoints {
				ep, err := cliconfig.ParseEndpointFlag(e)
				if err != nil {
					return exitcode.Wrap(exitcode.Usage, err)
				}
				cfg.Endpoints = append(cfg.Endpoints, ep)
			}
			cfg.Token = token
			if cfg.Token == "" {
				cfg.Token = os.Getenv("SERVERPULSE_TOKEN")
			}

			if interactive {
				if len(cfg.Endpoints) == 0 {
					fmt.Fprintln(out, "Endpoints are agents the CLI connects to: the master (STB 1) and the VPS.")
					if a := ask(in, out, "Master address (e.g. stb-1:7443)", ""); a != "" {
						cfg.Endpoints = append(cfg.Endpoints, cliconfig.Endpoint{Name: "home", Address: withPort(a)})
					}
					if a := ask(in, out, "VPS address (e.g. vps:7443, empty to skip)", ""); a != "" {
						cfg.Endpoints = append(cfg.Endpoints, cliconfig.Endpoint{Name: "vps", Address: withPort(a)})
					}
				}
				if cfg.Token == "" {
					cfg.Token = askSecret(in, out, "Access token (spk_…, printed by `serverpulse agent install`)")
				}
			}
			if cfg.Token != "" && !strings.HasPrefix(cfg.Token, auth.TokenPrefix) {
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("the token should start with %q (did you paste the sha256 hash instead of the token?)", auth.TokenPrefix))
			}
			if err := cfg.Validate(); err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}

			path, err := initPath(*configPath, system)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			if _, err := os.Stat(path); err == nil && !force {
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s already exists (use --force to overwrite)", path))
			}
			raw, err := cliconfig.Marshal(&cfg)
			if err != nil {
				return err
			}
			if err := writeConfig(path, raw, system); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nWrote %s\n\nTesting endpoints:\n", path)

			failed := testEndpoints(cmd.Context(), out, &cfg)
			if failed > 0 {
				fmt.Fprintf(out, "\n%d endpoint(s) failed. Fix the address/token in %s and run `serverpulse config validate`.\n", failed, path)
				return exitcode.Wrap(exitcode.Unreachable, errors.New("endpoint test failed"))
			}
			fmt.Fprintln(out, "\nAll good. Open the dashboard with: serverpulse")
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&endpoints, "endpoint", nil, "endpoint as name=host:port (repeatable)")
	f.StringVar(&token, "token", "", "access token (default: $SERVERPULSE_TOKEN or prompt)")
	f.BoolVar(&system, "system", false, "write the shared "+cliconfig.SystemPath+" instead of the per-user file")
	f.BoolVar(&force, "force", false, "overwrite an existing config")
	f.BoolVarP(&yes, "yes", "y", false, "do not prompt; use flags only")
	return cmd
}

func initPath(flag string, system bool) (string, error) {
	switch {
	case flag != "":
		return flag, nil
	case system:
		if runtime.GOOS == "windows" {
			return "", errors.New("--system is only supported on Linux")
		}
		return cliconfig.SystemPath, nil
	default:
		return cliconfig.UserPath()
	}
}

// writeConfig writes 0600 for a personal file. The shared system file is
// 0640 and group "serverpulse", so members of that group can read it.
func writeConfig(path string, raw []byte, system bool) error {
	dirMode, fileMode := os.FileMode(0o700), os.FileMode(0o600)
	if system {
		dirMode, fileMode = 0o755, 0o640
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	if err := os.WriteFile(path, raw, fileMode); err != nil {
		return err
	}
	if err := os.Chmod(path, fileMode); err != nil {
		return err
	}
	if system {
		if g, err := user.LookupGroup("serverpulse"); err == nil {
			if gid, err := strconv.Atoi(g.Gid); err == nil {
				return os.Chown(path, 0, gid)
			}
		}
	}
	return nil
}

// testEndpoints calls GetAgentInfo on every endpoint and prints ✓/✗.
func testEndpoints(ctx context.Context, out io.Writer, cfg *cliconfig.Config) (failed int) {
	for _, t := range targets(cfg) {
		info, err := agentInfo(ctx, t)
		if err != nil {
			failed++
			fmt.Fprintf(out, "  ✗ %-8s %-22s %s\n", t.Name, t.Address, client.Describe(err))
			continue
		}
		fmt.Fprintf(out, "  ✓ %-8s %-22s node %s, agent %s, token scope %s\n", t.Name, t.Address,
			info.GetNodeId(), info.GetVersion(), scopeName(info.GetCallerScope()))
	}
	return failed
}

func agentInfo(ctx context.Context, t client.Target) (*pulsev1.AgentInfo, error) {
	conn, c, err := client.Dial(t)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := c.GetAgentInfo(ctx, &pulsev1.GetAgentInfoRequest{})
	return resp.GetInfo(), err
}

func scopeName(s pulsev1.TokenScope) string {
	switch s {
	case pulsev1.TokenScope_TOKEN_SCOPE_ADMIN:
		return "admin"
	case pulsev1.TokenScope_TOKEN_SCOPE_READ:
		return "read"
	default:
		return "unknown"
	}
}

func newConfigValidateCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Check the CLI config",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			var names []string
			for _, ep := range l.Config.Endpoints {
				names = append(names, ep.Name+"="+ep.Address)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OK: %s (endpoints: %s)\n", l.Path, strings.Join(names, ", "))
			return nil
		},
	}
}

func newConfigPathCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Show where the CLI looks for its config, and which file is used",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			used := ""
			if l, err := cliconfig.Load(*configPath); err == nil {
				used = l.Path
			}
			for _, p := range cliconfig.SearchPaths(*configPath) {
				mark := "  "
				note := "(not found)"
				if _, err := os.Stat(p); err == nil {
					note = ""
				}
				if p == used {
					mark, note = "→ ", "(in use)"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s%s %s\n", mark, p, note)
			}
			return nil
		},
	}
}

func ask(in *bufio.Reader, out io.Writer, question, def string) string {
	if def != "" {
		fmt.Fprintf(out, "%s [%s]: ", question, def)
	} else {
		fmt.Fprintf(out, "%s: ", question)
	}
	line, _ := in.ReadString('\n')
	if v := strings.TrimSpace(line); v != "" {
		return v
	}
	return def
}

// askSecret reads without echo when stdin is a terminal.
func askSecret(in *bufio.Reader, out io.Writer, question string) string {
	fmt.Fprintf(out, "%s: ", question)
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(out)
		if err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line)
}

// withPort appends the default agent port when the user typed only a host.
func withPort(addr string) string {
	if strings.Contains(addr, ":") {
		return addr
	}
	return addr + ":7443"
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
