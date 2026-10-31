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
)

// NewCommand returns the `serverpulse agent` command tree.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run and manage the node agent",
	}
	cmd.AddCommand(newRunCmd(), newTokenCmd(), newConfigCmd())
	return cmd
}

func newRunCmd() *cobra.Command {
	var (
		cfgPath   string
		listen    string
		logLevel  string
		logFormat string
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

			log := newLogger(cmd.ErrOrStderr(), cfg.Log)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return Run(ctx, cfg, log)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")
	cmd.Flags().StringVar(&listen, "listen", "", "override listen address (host:port or tailscale:port)")
	cmd.Flags().StringVar(&logLevel, "log-level", "", "override log level (debug|info|warn|error)")
	cmd.Flags().StringVar(&logFormat, "log-format", "", "override log format (json|text)")
	return cmd
}

func newLogger(w io.Writer, c config.Log) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level))
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "text" {
		return slog.New(slog.NewTextHandler(w, opts))
	}
	return slog.New(slog.NewJSONHandler(w, opts))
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
	cmd.AddCommand(validate)
	return cmd
}
