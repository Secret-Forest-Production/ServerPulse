// Package cli builds the `serverpulse` root command: the TUI by default,
// client subcommands, and the `agent` subtree.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/agent"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

func NewRoot() *cobra.Command {
	// --config is defined per command rather than as a persistent flag,
	// because `serverpulse agent ...` has its own --config (the agent file).
	var configPath string
	var noFallback bool

	root := &cobra.Command{
		Use:           "serverpulse",
		Short:         "Monitor and manage your nodes from the terminal",
		Long:          "Without a subcommand, serverpulse opens the dashboard.",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDashboard(cmd, configPath, noFallback)
		},
	}
	// No backticks here: cobra would show the quoted text as the flag's value name.
	root.Flags().StringVar(&configPath, "config", "", "CLI config file (default: see \"serverpulse config path\")")
	root.Flags().BoolVar(&noFallback, "no-fallback", false, "never stream directly to workers when a master is down")
	root.SetVersionTemplate(version.String() + "\n")

	status := newStatusCmd(&configPath)
	status.Flags().StringVar(&configPath, "config", "", "CLI config file")
	cfgCmd := newConfigCmd(&configPath)
	cfgCmd.PersistentFlags().StringVar(&configPath, "config", "", "CLI config file")

	root.AddCommand(newVersionCmd(), status, cfgCmd, agent.NewCommand())
	return root
}

func newVersionCmd() *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), version.String())
			// Remote agent versions are added later; --local is accepted
			// now so scripts keep working.
			_ = local
			return nil
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "only print the local binary version")
	return cmd
}
