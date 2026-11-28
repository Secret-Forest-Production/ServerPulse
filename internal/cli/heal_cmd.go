package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newRemoteHealCmd(configPath *string) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:     "heal <node>",
		Short:   "Trigger manual health check & remediation on a remote node",
		Example: "  serverpulse heal stb-2\n  serverpulse heal stb-2 --dry-run",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodeID := args[0]
			cfg, err := loadCLIConfig(*configPath)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			conn, err := dialMaster(cmd.Context(), cfg)
			if err != nil {
				return exitcode.Wrap(exitcode.Unreachable, err)
			}
			defer conn.Close()
			client := pulsev1.NewPulseServiceClient(conn)

			reqID := newRequestID()
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			resp, err := client.TriggerHeal(ctx, &pulsev1.TriggerHealRequest{
				NodeId:    nodeID,
				DryRun:    dryRun,
				RequestId: reqID,
			})
			if err != nil {
				st, _ := status.FromError(err)
				switch st.Code() {
				case codes.PermissionDenied:
					return exitcode.Wrap(exitcode.PermDenied, err)
				case codes.NotFound:
					return exitcode.Wrap(exitcode.NotFound, err)
				case codes.Unavailable, codes.DeadlineExceeded:
					return exitcode.Wrap(exitcode.Unreachable, err)
				case codes.Unimplemented:
					return exitcode.Wrap(exitcode.General, fmt.Errorf("healthcheck not enabled on node %s", nodeID))
				}
				return err
			}

			s := resp.GetStatus()
			if s == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "heal completed (no status returned)")
				return nil
			}

			if isJSONOutput(cmd) {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(resp)
			}

			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Node:     %s\n", nodeID)
			fmt.Fprintf(w, "State:    %s\n", s.GetState())
			fmt.Fprintf(w, "Attempts: %d / %d\n", s.GetAttempts(), s.GetMaxAttempts())
			if s.GetHardwareFault() {
				fmt.Fprintf(w, "⚠ Hardware fault detected\n")
			}
			if s.GetLastIssue() != "" {
				fmt.Fprintf(w, "Issue:    %s\n", s.GetLastIssue())
			}
			for i, a := range resp.GetActionsTaken() {
				fmt.Fprintf(w, "Action %d: %s\n", i+1, a)
			}
			if resp.GetMessage() != "" && len(resp.GetActionsTaken()) == 0 {
				fmt.Fprintf(w, "Message:  %s\n", resp.GetMessage())
			}

			if s.GetState() == pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
				fmt.Fprintln(cmd.ErrOrStderr(), "\n⚠ Node is LATCHED_FAULT. Fix hardware then run 'heal' again.")
				return exitcode.Wrap(exitcode.StorageError, fmt.Errorf("node %s: LATCHED_FAULT", nodeID))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "diagnose only; do not execute mount or docker restart")
	return cmd
}
