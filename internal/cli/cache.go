package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newCacheCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cache",
		Short: "Manage the local CLI cache",
	}
	cmd.AddCommand(newCacheClearCmd(configPath))
	return cmd
}

func newCacheClearCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "clear",
		Short: "Clear the local node directory fallback cache",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			cache := openNodeCache(&l.Config)
			if cache == nil {
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("node cache is not available"))
			}
			if err := cache.Clear(); err != nil {
				return exitcode.Wrap(exitcode.General, fmt.Errorf("clear cache: %w", err))
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Fallback node cache cleared.")
			return nil
		},
	}
}
