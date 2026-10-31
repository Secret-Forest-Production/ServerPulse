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
	root := &cobra.Command{
		Use:           "serverpulse",
		Short:         "Monitor and manage your nodes from the terminal",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The TUI arrives in milestone M1 step 5.
			fmt.Fprintln(cmd.ErrOrStderr(), "The TUI dashboard is not implemented yet. See `serverpulse --help`.")
			return nil
		},
	}
	root.SetVersionTemplate(version.String() + "\n")
	root.AddCommand(newVersionCmd(), agent.NewCommand())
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
			// Remote agent versions are added with the CLI client (--local
			// is accepted now so scripts keep working later).
			_ = local
			return nil
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "only print the local binary version")
	return cmd
}
