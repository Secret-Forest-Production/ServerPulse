// Package cli builds the `serverpulse` root command: the TUI by default,
// client subcommands, and the `agent` subtree.
package cli

import (
	"github.com/spf13/cobra"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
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

	ver := newVersionCmd(&configPath)
	ver.Flags().StringVar(&configPath, "config", "", "CLI config file")

	nodes := newNodesCmd(&configPath)
	nodes.Flags().StringVar(&configPath, "config", "", "CLI config file")

	ps := newPsCmd(&configPath)
	ps.Flags().StringVar(&configPath, "config", "", "CLI config file")

	storage := newStorageCmd(&configPath)
	storage.Flags().StringVar(&configPath, "config", "", "CLI config file")

	cache := newCacheCmd(&configPath)
	cache.PersistentFlags().StringVar(&configPath, "config", "", "CLI config file")

	startCmd := newActionCmd(&configPath, pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START)
	startCmd.Flags().StringVar(&configPath, "config", "", "CLI config file")

	stopCmd := newActionCmd(&configPath, pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP)
	stopCmd.Flags().StringVar(&configPath, "config", "", "CLI config file")

	restartCmd := newActionCmd(&configPath, pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART)
	restartCmd.Flags().StringVar(&configPath, "config", "", "CLI config file")

	logs := newLogsCmd(&configPath)
	logs.Flags().StringVar(&configPath, "config", "", "CLI config file")

	doc := newDoctorCmd(&configPath)
	doc.Flags().StringVar(&configPath, "config", "", "CLI config file")

	heal := newRemoteHealCmd(&configPath)
	heal.Flags().StringVar(&configPath, "config", "", "CLI config file")

	root.AddCommand(ver, status, nodes, ps, storage, cache, startCmd, stopCmd, restartCmd, logs, doc, heal, newUpgradeCmd(), newCompletionCmd(), cfgCmd, agent.NewCommand())
	return root
}

