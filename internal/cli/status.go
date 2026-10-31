package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newStatusCmd(configPath *string) *cobra.Command {
	var (
		output  string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Print a one-shot summary of every node",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			type result struct {
				endpoint string
				snap     *pulsev1.ClusterSnapshot
			}
			var results []result
			var firstErr error
			for _, t := range targets(&l.Config) {
				snap, err := getCluster(cmd.Context(), t, timeout)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s (%s): %s\n", t.Name, t.Address, client.Describe(err))
					if firstErr == nil {
						firstErr = exitcode.Wrap(client.ExitCode(err), fmt.Errorf("endpoint %s failed", t.Name))
					}
					continue
				}
				results = append(results, result{t.Name, snap})
			}

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				var parts []string
				for _, r := range results {
					b, err := protojson.Marshal(r.snap)
					if err != nil {
						return err
					}
					parts = append(parts, string(b))
				}
				fmt.Fprintf(out, "[%s]\n", strings.Join(parts, ","))
			case "table", "":
				var snaps []*pulsev1.ClusterSnapshot
				var via []string
				for _, r := range results {
					snaps = append(snaps, r.snap)
					via = append(via, r.endpoint)
				}
				printStatusTable(out, snaps, via)
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", output))
			}
			return firstErr
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}

func getCluster(ctx context.Context, t client.Target, timeout time.Duration) (*pulsev1.ClusterSnapshot, error) {
	conn, c, err := client.Dial(t)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.GetCluster(ctx, &pulsev1.GetClusterRequest{})
	return resp.GetSnapshot(), err
}

func printStatusTable(w io.Writer, snaps []*pulsev1.ClusterSnapshot, via []string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tSTATUS\tCPU\tRAM\tDISK /\tTEMP\tCONTAINERS\tVIA")
	for i, s := range snaps {
		for _, n := range s.GetNodes() {
			sys := n.GetSystem()
			disk := "-"
			for _, d := range sys.GetDisks() {
				if d.GetMountpoint() == "/" {
					disk = fmt.Sprintf("%.1f%%", d.GetUsedPercent())
				}
			}
			temp := "-"
			if t := sys.TemperatureCelsius; t != nil {
				temp = fmt.Sprintf("%.0f°C", *t)
			}
			running := 0
			for _, c := range n.GetContainers() {
				if c.GetState() == pulsev1.ContainerState_CONTAINER_STATE_RUNNING {
					running++
				}
			}
			status := strings.ToLower(strings.TrimPrefix(n.GetStatus().String(), "NODE_STATUS_"))
			fmt.Fprintf(tw, "%s\t%s\t%.1f%%\t%.1f%%\t%s\t%s\t%d/%d\t%s\n",
				n.GetNodeId(), status, sys.GetCpuPercent(), sys.GetMemPercent(), disk, temp,
				running, len(n.GetContainers()), via[i])
		}
	}
	tw.Flush()
}
