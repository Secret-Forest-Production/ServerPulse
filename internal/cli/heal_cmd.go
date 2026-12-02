package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newRemoteHealCmd(configPath *string) *cobra.Command {
	var (
		dryRun  bool
		output  string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:               "heal <node>",
		Short:             "Trigger manual health check & remediation on a remote node",
		Example:           "  serverpulse heal stb-2\n  serverpulse heal stb-2 --dry-run",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeNodeIDs(configPath),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodeID := args[0]

			dir, results, err := buildDirectory(cmd, *configPath, timeout)
			if err != nil && len(results) == 0 {
				return err
			}

			ep, _, ok := findNode(results, nodeID)
			if !ok {
				return exitcode.Wrap(exitcode.NotFound, fmt.Errorf("node %q not found", nodeID))
			}
			epName := strings.TrimSuffix(ep, " (direct)")
			target, err := dir.target(epName)
			if err != nil {
				return exitcode.Wrap(exitcode.Unreachable, err)
			}

			conn, c, err := client.Dial(target)
			if err != nil {
				return exitcode.Wrap(exitcode.Unreachable, err)
			}
			defer conn.Close()

			reqID := newRequestID()
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()

			resp, err := c.TriggerHeal(ctx, &pulsev1.TriggerHealRequest{
				NodeId:    nodeID,
				DryRun:    dryRun,
				RequestId: reqID,
			})
			if err != nil {
				st, _ := status.FromError(err)
				switch st.Code() {
				case codes.PermissionDenied:
					return exitcode.Wrap(exitcode.Denied, err)
				case codes.NotFound:
					return exitcode.Wrap(exitcode.NotFound, err)
				case codes.Unavailable, codes.DeadlineExceeded:
					return exitcode.Wrap(exitcode.Unreachable, err)
				case codes.Unimplemented:
					return exitcode.Wrap(exitcode.General, fmt.Errorf("healthcheck not enabled on node %s", nodeID))
				}
				return err
			}

			if output == "json" {
				b, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(resp)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}

			s := resp.GetStatus()
			if s == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "heal completed (no status returned)")
				return nil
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
				return exitcode.Wrap(exitcode.Storage, fmt.Errorf("node %s: LATCHED_FAULT", nodeID))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "diagnose only; do not execute mount or docker restart")
	cmd.Flags().StringVarP(&output, "output", "o", "", "output format: json")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "command timeout")
	return cmd
}
