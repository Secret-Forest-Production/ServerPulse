package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

// NewCommand returns the `serverpulse agent` command tree.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run and manage the node agent",
	}
	cmd.AddCommand(newRunCmd(), newInstallCmd(), newUninstallCmd(), newAgentUpgradeCmd(systemAgentUpgradeEnv()), newTokenCmd(), newConfigCmd(), newCheckCmd(systemCheckEnv()), newWorkerCmd(systemEditEnv()), newClusterCmd(systemEditEnv()), newStorageCmd(systemStorageEnv()), newHealCmd(systemHealEnv()))
	return cmd
}

func newInstallCmd() *cobra.Command {
	o := installOptions{}
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install or upgrade the agent on this node (binary, user, config, systemd)",
		Long: `Installs everything the agent needs on this Linux node and starts it:
copies this binary to /usr/local/bin, creates the "serverpulse" user, writes
/etc/serverpulse/agent.yaml from a commented template, installs and starts
the systemd service, then checks that the agent answers.

Run it again with a newer binary to upgrade; an existing config is kept.
When run in a terminal without --yes, it asks for the node ID, mode and token.`,
		Example: `  # First node (STB 1): creates a new access token
  sudo ./serverpulse agent install --node-id stb-1 --mode master

  # Other nodes: reuse the token hash printed by the first install
  sudo ./serverpulse agent install --node-id stb-2 --mode worker --token-hash <sha256>`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireLinuxRoot(); err != nil {
				return err
			}
			if o.NodeID == "" {
				o.NodeID = DefaultNodeID()
			}
			return newSystemInstaller(cmd.InOrStdin(), cmd.OutOrStdout()).install(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.NodeID, "node-id", "", "node ID (default: derived from hostname)")
	f.StringVar(&o.DisplayName, "display-name", "", "display name (default: node ID)")
	f.StringVar(&o.Mode, "mode", "worker", "master (STB 1) or worker")
	f.StringVar(&o.Listen, "listen", "tailscale:7443", "listen address")
	f.StringVar(&o.TokenName, "token-name", "admin", "name of the access token")
	f.StringVar(&o.TokenScope, "token-scope", "admin", "scope of the access token: read or admin")
	f.StringVar(&o.TokenHash, "token-hash", "", "sha256 of an existing token (default: generate a new token)")
	f.StringVar(&o.ClusterTokenHash, "cluster-token-hash", "", "sha256 of the master's cluster token (workers)")
	f.StringArrayVar(&o.Workers, "worker", nil, "worker to collect from, as node_id=host:port (master; repeatable)")
	f.StringVar(&o.ConfigPath, "config", config.DefaultAgentPath, "config file path")
	f.StringVar(&o.BinPath, "bin", defaultBinPath, "where to install the binary")
	f.BoolVar(&o.Force, "force", false, "overwrite an existing config")
	f.BoolVar(&o.NoStart, "no-start", false, "install without starting the service")
	f.BoolVarP(&o.Yes, "yes", "y", false, "do not ask questions; use flags and defaults")
	return cmd
}

func newUninstallCmd() *cobra.Command {
	var purge bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the agent service (--purge also removes config, data, binary and user)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireLinuxRoot(); err != nil {
				return err
			}
			return newSystemInstaller(cmd.InOrStdin(), cmd.OutOrStdout()).uninstall(purge, defaultBinPath)
		},
	}
	cmd.Flags().BoolVar(&purge, "purge", false, "also remove /etc/serverpulse, /var/lib/serverpulse, the binary and the user")
	return cmd
}

func newRunCmd() *cobra.Command {
	var (
		cfgPath   string
		listen    string
		logLevel  string
		logFormat string
		dataDir   string
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the agent daemon (used by systemd)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadAgent(cfgPath)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			if listen != "" {
				cfg.Listen = listen
			}
			if logLevel != "" {
				cfg.Log.Level = logLevel
			}
			if logFormat != "" {
				cfg.Log.Format = logFormat
			}
			if err := cfg.Validate(); err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}

			// STOR-01: --data-dir beats SERVERPULSE_DATA_DIR beats the file.
			if dataDir == "" {
				dataDir = os.Getenv("SERVERPULSE_DATA_DIR")
			}
			if dataDir != "" {
				cfg.Storage.DataDir = dataDir
				if err := cfg.Validate(); err != nil {
					return exitcode.Wrap(exitcode.Usage, err)
				}
			}

			// The store logs to the console only: its own warnings must
			// not depend on the storage they are about.
			console := consoleHandler(cmd.ErrOrStderr(), cfg.Log)
			store := storage.Open(storage.FromConfig(cfg.Storage, cfg.NodeID, ""), slog.New(console).With("component", "storage"))
			log := agentLogger(console, cfg.Log, store)

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return Run(ctx, cfg, log, store)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")
	cmd.Flags().StringVar(&listen, "listen", "", "override listen address (host:port or tailscale:port)")
	cmd.Flags().StringVar(&logLevel, "log-level", "", "override log level (debug|info|warn|error)")
	cmd.Flags().StringVar(&logFormat, "log-format", "", "override log format (json|text)")
	cmd.Flags().StringVar(&dataDir, "data-dir", "", "override storage.data_dir (also: $SERVERPULSE_DATA_DIR)")
	return cmd
}

func newTokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Create and hash access tokens",
	}

	var name, scope string
	var cluster bool
	newCmd := &cobra.Command{
		Use:   "new",
		Short: "Generate a token and print its config snippet",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			tok, err := auth.NewToken()
			if err != nil {
				return err
			}
			hash := auth.Hash(tok)

			if cluster {
				fmt.Fprintf(out, "Cluster token (shown only once, store it now):\n\n  %s\n\n", tok)
				fmt.Fprintf(out, "On the MASTER, agent.yaml:\n\n  cluster_client:\n    token: %q\n\n", tok)
				fmt.Fprintf(out, "On every WORKER, agent.yaml:\n\n  auth:\n    cluster_token_sha256: %q\n", hash)
				return nil
			}

			if name == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("--name is required"))
			}
			if _, err := auth.ParseScope(scope); err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			fmt.Fprintf(out, "Token (shown only once, store it now):\n\n  %s\n\n", tok)
			fmt.Fprintf(out, "Add to auth.tokens in agent.yaml on EVERY node (needed for fallback):\n\n")
			fmt.Fprintf(out, "    - name: %s\n      sha256: %q\n      scope: %s\n", name, hash, scope)
			return nil
		},
	}
	newCmd.Flags().StringVar(&name, "name", "", "token name, e.g. laptop-admin")
	newCmd.Flags().StringVar(&scope, "scope", "read", "token scope: read or admin")
	newCmd.Flags().BoolVar(&cluster, "cluster", false, "generate the master→worker cluster token instead")

	hashCmd := &cobra.Command{
		Use:   "hash",
		Short: "Read a token from stdin and print its SHA-256",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			tok := strings.TrimSpace(line)
			if tok == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("no token on stdin"))
			}
			fmt.Fprintln(cmd.OutOrStdout(), auth.Hash(tok))
			return nil
		},
	}

	cmd.AddCommand(newCmd, hashCmd)
	return cmd
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage the agent config file",
	}
	var cfgPath string
	validate := &cobra.Command{
		Use:   "validate",
		Short: "Check the agent config without starting the agent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadAgent(cfgPath)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OK: %s (node_id=%s, mode=%s, listen=%s, %d token(s))\n",
				cfgPath, cfg.NodeID, cfg.Mode, cfg.Listen, len(cfg.Auth.Tokens))
			return nil
		},
	}
	validate.Flags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")

	o := installOptions{}
	var output string
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Print a commented agent.yaml template (or write it with --output)",
		Example: `  serverpulse agent config init --node-id stb-2 --token-hash <sha256> > agent.yaml
  sudo serverpulse agent config init --node-id stb-1 --mode master --output /etc/serverpulse/agent.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.NodeID == "" {
				o.NodeID = DefaultNodeID()
			}
			params, tok, _, err := buildParams(o)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			params.Generator = "config init"
			raw, err := RenderConfig(params)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			if tok.Plaintext != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "New access token (shown only once, store it now): %s\n", tok.Plaintext)
			}
			if output == "" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			if _, err := os.Stat(output); err == nil && !o.Force {
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("%s already exists (use --force to overwrite)", output))
			}
			if err := os.WriteFile(output, raw, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Wrote %s\n", output)
			return nil
		},
	}
	f := initCmd.Flags()
	f.StringVar(&o.NodeID, "node-id", "", "node ID (default: derived from hostname)")
	f.StringVar(&o.Mode, "mode", "worker", "master or worker")
	f.StringVar(&o.Listen, "listen", "tailscale:7443", "listen address")
	f.StringVar(&o.TokenName, "token-name", "admin", "name of the access token")
	f.StringVar(&o.TokenScope, "token-scope", "admin", "scope of the access token: read or admin")
	f.StringVar(&o.TokenHash, "token-hash", "", "sha256 of an existing token (default: generate a new token)")
	f.StringVar(&o.ClusterTokenHash, "cluster-token-hash", "", "sha256 of the master's cluster token (workers)")
	f.StringArrayVar(&o.Workers, "worker", nil, "worker as node_id=host:port (master; repeatable)")
	f.StringVar(&output, "output", "", "write to this file (mode 600) instead of stdout")
	f.BoolVar(&o.Force, "force", false, "overwrite --output if it exists")

	cmd.AddCommand(validate, initCmd)
	return cmd
}
