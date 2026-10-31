package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
)

// The commands in this file change an already installed node's agent.yaml,
// so connecting a worker never requires hand-editing YAML (a pasted snippet
// at the wrong indentation is an easy mistake). They edit through the
// config.* helpers, which keep comments and validate the result, write the
// file atomically with its owner and mode intact, then restart the service
// and wait for it to answer, like `agent install` does.

const defaultAgentPort = "7443"

// editEnv holds the side effects of the edit commands so tests can run them
// against a temp config without root or systemd.
type editEnv struct {
	requireRoot func() error
	run         func(name string, args ...string) (string, error)
	health      func(ctx context.Context, addr string) error
}

func systemEditEnv() *editEnv {
	return &editEnv{requireRoot: requireLinuxRoot, run: runCommand, health: waitHealthy}
}

func newWorkerCmd(env *editEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "Manage the workers this master collects from",
	}
	var cfgPath string
	cmd.PersistentFlags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")

	var displayName string
	var noRestart bool
	add := &cobra.Command{
		Use:   "add NODE_ID=HOST[:PORT]",
		Short: "Add a worker to this master (creates the cluster token if needed) and restart",
		Long: `Adds a worker to workers: in this master's agent.yaml. If the master has no
cluster_client.token yet, one is generated. The agent is then restarted, and
the command to run on the worker is printed.`,
		Example: `  sudo serverpulse agent worker add stb-2=100.64.0.12          # port defaults to 7443
  sudo serverpulse agent worker add vps=vps:7443 --display-name "VPS"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := parseWorkerArg(args[0])
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			w.DisplayName = displayName
			out := cmd.OutOrStdout()

			var newToken bool
			cfg, err := env.edit(cfgPath, func(raw []byte) ([]byte, error) {
				cur, err := config.ParseAgent(raw)
				if err != nil {
					return nil, err
				}
				if err := config.RequireMaster(cur); err != nil {
					return nil, err
				}
				if cur.ClusterClient.Token == "" {
					// ParseAgent expands ${VARS}; an unset variable reads as
					// empty. Generating a token here would silently replace
					// the user's env reference, so refuse instead.
					if strings.Contains(string(raw), "${") && strings.Contains(string(raw), "cluster_client") {
						return nil, errors.New("cluster_client.token refers to an environment variable that is not set in this shell " +
							"(sudo drops most variables); run with `sudo -E` or set the variable, so the existing token is kept")
					}
					tok, err := auth.NewToken()
					if err != nil {
						return nil, err
					}
					if raw, err = config.SetClusterClientToken(raw, tok); err != nil {
						return nil, err
					}
					newToken = true
				}
				return config.AddWorker(raw, w)
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Added worker %s (%s) to %s.\n", w.NodeID, w.Address, cfgPath)
			if newToken {
				fmt.Fprintln(out, "Generated a cluster token for this master (saved as cluster_client.token).")
			}
			if err := env.restart(cmd, cfg, noRestart); err != nil {
				return err
			}
			printJoinHelp(out, cfg, w.NodeID)
			return nil
		},
	}
	add.Flags().StringVar(&displayName, "display-name", "", "display name for the worker (default: its node ID)")
	add.Flags().BoolVar(&noRestart, "no-restart", false, "save the config without restarting the agent")

	var removeNoRestart bool
	remove := &cobra.Command{
		Use:     "remove NODE_ID",
		Short:   "Remove a worker from this master and restart",
		Example: `  sudo serverpulse agent worker remove stb-3`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := env.edit(cfgPath, func(raw []byte) ([]byte, error) {
				return config.RemoveWorker(raw, args[0])
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed worker %s from %s.\n", args[0], cfgPath)
			return env.restart(cmd, cfg, removeNoRestart)
		},
	}
	remove.Flags().BoolVar(&removeNoRestart, "no-restart", false, "save the config without restarting the agent")

	list := &cobra.Command{
		Use:     "list",
		Short:   "List the workers configured on this master",
		Example: `  sudo serverpulse agent worker list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadForRead(cfgPath)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(cfg.Workers) == 0 {
				fmt.Fprintf(out, "No workers configured on %s (mode: %s).\n", cfg.NodeID, cfg.Mode)
				if cfg.Mode == "master" {
					fmt.Fprintln(out, "Add one with: sudo serverpulse agent worker add NODE_ID=HOST[:PORT]")
				}
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NODE_ID\tADDRESS\tDISPLAY NAME")
			for _, w := range cfg.Workers {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", w.NodeID, w.Address, w.DisplayName)
			}
			return tw.Flush()
		},
	}

	cmd.AddCommand(add, remove, list)
	return cmd
}

func newClusterCmd(env *editEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Connect this node to a master (join) or print the master's cluster token hash",
	}
	var cfgPath string
	cmd.PersistentFlags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")

	var hash string
	var noRestart bool
	join := &cobra.Command{
		Use:   "join --cluster-token-hash SHA256",
		Short: "Let the master's cluster token in on this worker, then restart",
		Long: `Sets auth.cluster_token_sha256 in this node's agent.yaml so the master can
collect from it, then restarts the agent. The hash is printed by
'serverpulse agent worker add' or 'serverpulse agent cluster show-hash' on
the master.`,
		Example: `  sudo serverpulse agent cluster join --cluster-token-hash <sha256>`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h := strings.ToLower(strings.TrimSpace(hash))
			if h == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("--cluster-token-hash is required (get it on the master with `sudo serverpulse agent cluster show-hash`)"))
			}
			if strings.HasPrefix(h, auth.TokenPrefix) {
				return exitcode.Wrap(exitcode.Usage, errors.New("--cluster-token-hash expects the sha256 hash, not the token itself; get it on the master with `sudo serverpulse agent cluster show-hash`"))
			}
			out := cmd.OutOrStdout()
			var unchanged bool
			cfg, err := env.edit(cfgPath, func(raw []byte) ([]byte, error) {
				if cur, err := config.ParseAgent(raw); err == nil && cur.Auth.ClusterTokenSHA256 == h {
					unchanged = true
					return nil, nil
				}
				return config.SetClusterTokenHash(raw, h)
			})
			if err != nil {
				return err
			}
			if unchanged {
				fmt.Fprintf(out, "%s already accepts this cluster token; nothing to change.\n", cfgPath)
				return nil
			}
			fmt.Fprintf(out, "Set auth.cluster_token_sha256 in %s; node %s now accepts the master's cluster token.\n", cfgPath, cfg.NodeID)
			return env.restart(cmd, cfg, noRestart)
		},
	}
	join.Flags().StringVar(&hash, "cluster-token-hash", "", "sha256 of the master's cluster token")
	join.Flags().BoolVar(&noRestart, "no-restart", false, "save the config without restarting the agent")

	showHash := &cobra.Command{
		Use:   "show-hash",
		Short: "Print the sha256 of this master's cluster token (to join more workers)",
		Example: `  sudo serverpulse agent cluster show-hash
  # then on the new worker:
  sudo serverpulse agent cluster join --cluster-token-hash $(that hash)`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadForRead(cfgPath)
			if err != nil {
				return err
			}
			if err := config.RequireMaster(cfg); err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			if cfg.ClusterClient.Token == "" {
				return exitcode.Wrap(exitcode.NotFound, fmt.Errorf("%s has no cluster_client.token yet; `sudo serverpulse agent worker add NODE_ID=HOST` creates one", cfgPath))
			}
			// Only the hash on stdout so it can be used in scripts.
			fmt.Fprintln(cmd.OutOrStdout(), auth.Hash(cfg.ClusterClient.Token))
			return nil
		},
	}

	cmd.AddCommand(join, showHash)
	return cmd
}

// parseWorkerArg parses NODE_ID=HOST[:PORT], defaulting the port to 7443.
func parseWorkerArg(s string) (config.Worker, error) {
	id, addr, ok := strings.Cut(s, "=")
	id, addr = strings.TrimSpace(id), strings.TrimSpace(addr)
	if !ok || id == "" || addr == "" {
		return config.Worker{}, fmt.Errorf("%q must look like NODE_ID=HOST[:PORT], e.g. stb-2=100.64.0.12", s)
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), defaultAgentPort)
	}
	return config.Worker{NodeID: id, Address: addr}, nil
}

// edit reads the config at path, applies fn, and saves the result. fn may
// return nil bytes to signal "nothing to change". It returns the parsed new
// config for the restart and the messages.
func (e *editEnv) edit(path string, fn func(raw []byte) ([]byte, error)) (*config.Agent, error) {
	if err := e.requireRoot(); err != nil {
		return nil, err
	}
	raw, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	edited, err := fn(raw)
	if err != nil {
		if errors.Is(err, config.ErrWorkerNotFound) {
			return nil, exitcode.Wrap(exitcode.NotFound, err)
		}
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s: %w", path, err))
	}
	if edited == nil {
		edited = raw
	} else if err := replaceConfigFile(path, edited); err != nil {
		return nil, err
	}
	cfg, err := config.ParseAgent(edited)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s: %w", path, err))
	}
	return cfg, nil
}

// restart applies the saved config by restarting the service and waiting
// for the agent to answer on its listen address.
func (e *editEnv) restart(cmd *cobra.Command, cfg *config.Agent, skip bool) error {
	out := cmd.OutOrStdout()
	if skip {
		fmt.Fprintf(out, "Not restarting (--no-restart). Apply it later with: sudo systemctl restart %s\n", serviceName)
		return nil
	}
	fmt.Fprintf(out, "==> Restarting %s\n", serviceName)
	if _, err := e.run("systemctl", "restart", serviceName); err != nil {
		return err
	}
	addr, err := netutil.ResolveListen(cfg.Listen)
	if err != nil {
		return fmt.Errorf("agent restarted but its listen address cannot be resolved: %w", err)
	}
	fmt.Fprintf(out, "==> Waiting for the agent to answer on %s\n", addr)
	ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
	defer cancel()
	if err := e.health(ctx, addr); err != nil {
		fmt.Fprintf(out, "\nThe agent did not become healthy. Check its log:\n  journalctl -u %s -n 30 --no-pager\n", serviceName)
		return exitcode.Wrap(exitcode.Unreachable, err)
	}
	fmt.Fprintln(out, "    agent is healthy")
	return nil
}

// printJoinHelp prints what to run on the new worker. The CLI token hash is
// included in the install line because the worker must accept the same CLI
// tokens as the master for the CLI's fallback (SEC-03).
func printJoinHelp(w io.Writer, cfg *config.Agent, workerID string) {
	hash := auth.Hash(cfg.ClusterClient.Token)
	fmt.Fprintf(w, "\nOn %s (already installed), run:\n\n  sudo serverpulse agent cluster join --cluster-token-hash %s\n", workerID, hash)
	install := fmt.Sprintf("sudo ./serverpulse agent install --node-id %s --mode worker", workerID)
	if len(cfg.Auth.Tokens) > 0 {
		t := cfg.Auth.Tokens[0]
		install += fmt.Sprintf(" \\\n    --token-name %s --token-scope %s --token-hash %s", t.Name, t.Scope, t.SHA256)
	}
	install += " \\\n    --cluster-token-hash " + hash
	fmt.Fprintf(w, "\nIf %s is not installed yet, install it with this instead:\n\n  %s\n", workerID, install)
	fmt.Fprintf(w, "\n%s must also accept your CLI token(s) (auth.tokens, same as on this master) so the CLI\ncan fall back to it when the master is down; `agent install --token-hash` sets that up.\n\n", workerID)
}

// readConfig reads agent.yaml, turning the two common failures into hints.
func readConfig(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s not found; install the agent first with `sudo serverpulse agent install` (or pass --config)", path))
	case errors.Is(err, os.ErrPermission):
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("cannot read %s (mode 600); run with sudo", path))
	}
	return raw, err
}

// loadForRead parses the config for the read-only commands, which do not
// need root when the caller can read the file (e.g. as the serverpulse user).
func loadForRead(path string) (*config.Agent, error) {
	raw, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	cfg, err := config.ParseAgent(raw)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s: %w", path, err))
	}
	return cfg, nil
}

// replaceConfigFile writes data next to path and renames it into place, so
// a crash never leaves a half-written config. The new file gets the old
// one's permission bits and, on Linux, its owner.
func replaceConfigFile(path string, data []byte) (err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp, fi.Mode().Perm()); err != nil {
		return err
	}
	if err = copyOwner(tmp, fi); err != nil {
		return fmt.Errorf("keeping the owner of %s: %w", path, err)
	}
	return os.Rename(tmp, path)
}
