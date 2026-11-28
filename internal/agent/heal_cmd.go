package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/healthcheck"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

type healEnv struct {
	loadConfig func(path string) (*config.Agent, error)
	newProbe   func() healthcheck.SystemProbe
	newStore   func(cfg *config.Agent) *storage.Store
}

func systemHealEnv() healEnv {
	return healEnv{
		loadConfig: config.LoadAgent,
		newProbe:   func() healthcheck.SystemProbe { return healthcheck.NewLinuxProbe() },
		newStore: func(cfg *config.Agent) *storage.Store {
			return storage.Open(storage.FromConfig(cfg.Storage, cfg.NodeID, ""), slog.Default())
		},
	}
}

func newHealCmd(env healEnv) *cobra.Command {
	var (
		cfgPath string
		dryRun  bool
		output  string
	)
	cmd := &cobra.Command{
		Use:   "heal",
		Short: "Trigger a manual health check and remediation on this node",
		Long: `Runs one full health check and auto-heal cycle immediately.
Resets LATCHED_FAULT state if the hardware issue has been resolved.
Requires root or appropriate permissions to run mount and systemctl.`,
		Example: `  sudo serverpulse agent heal
  sudo serverpulse agent heal --dry-run
  sudo serverpulse agent heal -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := env.loadConfig(cfgPath)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			if !cfg.HealthCheck.Enabled {
				fmt.Fprintln(cmd.ErrOrStderr(), "⚠ healthcheck is disabled in config (healthcheck.enabled: false)")
				fmt.Fprintln(cmd.ErrOrStderr(), "  Running one-shot check with default config...")
			}

			probe := env.newProbe()
			store := env.newStore(cfg)
			defer store.Close()

			eng := healthcheck.New(cfg.HealthCheck, probe, store.Recheck, nil,
				slog.Default().With("component", "healthcheck"))

			reqID := fmt.Sprintf("manual-heal-%d", timeNow().UnixNano())
			result := eng.TriggerHeal(cmd.Context(), dryRun, reqID)

			if output == "json" {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
			}

			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "State:    %s\n", result.Status.GetState())
			fmt.Fprintf(w, "Attempts: %d / %d\n", result.Status.GetAttempts(), result.Status.GetMaxAttempts())
			if result.Status.GetHardwareFault() {
				fmt.Fprintf(w, "⚠ Hardware fault detected\n")
			}
			if result.Status.GetLastIssue() != "" {
				fmt.Fprintf(w, "Issue:    %s\n", result.Status.GetLastIssue())
			}
			for i, a := range result.ActionsTaken {
				fmt.Fprintf(w, "Action %d: %s\n", i+1, a)
			}
			if result.Message != "" && len(result.ActionsTaken) == 0 {
				fmt.Fprintf(w, "Message:  %s\n", result.Message)
			}

			if result.Status.GetState() == pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
				fmt.Fprintln(cmd.ErrOrStderr(), "\n⚠ Engine is LATCHED. Fix hardware, then run 'agent heal' again.")
				return exitcode.Wrap(exitcode.StorageError, fmt.Errorf("LATCHED_FAULT"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "diagnose only; do not execute mount or docker restart")
	cmd.Flags().StringVarP(&output, "output", "o", "", "output format: json")
	return cmd
}

var timeNow = time.Now
