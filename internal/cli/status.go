package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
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
			cfg := &l.Config
			var entries map[string]nodecache.Entry
			var cache *nodecache.Cache
			if cfg.Fallback.Enabled {
				if cache = openNodeCache(cfg); cache != nil {
					entries = cache.Load()
				}
			}
			results, firstErr := collectStatus(cmd.Context(), cfg, entries, timeout, getCluster, cmd.ErrOrStderr())
			if cache != nil {
				learnNodes(cmd.Context(), cfg, results, timeout, cache)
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
					via = append(via, r.via)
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

type statusResult struct {
	via  string // endpoint name, or "home (direct)" for a worker reached directly
	snap *pulsev1.ClusterSnapshot
}

type clusterGetter func(ctx context.Context, t client.Target, timeout time.Duration) (*pulsev1.ClusterSnapshot, error)

// collectStatus queries every endpoint once. When a master is unreachable
// and its workers are known (config override or cache; entries is nil when
// fallback is disabled), it queries those workers directly, the same
// fallback the dashboard uses (PRD §4.D.2). The master's error is still
// returned, so the exit code tells scripts the master is down even though
// the worker rows are printed.
func collectStatus(ctx context.Context, cfg *cliconfig.Config, entries map[string]nodecache.Entry,
	timeout time.Duration, get clusterGetter, stderr io.Writer) ([]statusResult, error) {
	var results []statusResult
	var firstErr error
	fail := func(t client.Target, err error) {
		fmt.Fprintf(stderr, "%s (%s): %s\n", t.Name, t.Address, client.Describe(err))
		if firstErr == nil {
			firstErr = exitcode.Wrap(client.ExitCode(err), fmt.Errorf("endpoint %s failed", t.Name))
		}
	}
	for i, t := range targets(cfg) {
		snap, err := get(ctx, t, timeout)
		if err == nil {
			results = append(results, statusResult{t.Name, snap})
			continue
		}
		fail(t, err)

		code := status.Code(err)
		if entries == nil || (code != codes.Unavailable && code != codes.DeadlineExceeded) {
			continue
		}
		override, cached, master := fallbackSeed(cfg.Endpoints[i], entries)
		workers := client.ResolveWorkers(override, cached, master)
		if len(workers) == 0 {
			continue
		}
		fmt.Fprintf(stderr, "warning: %s unreachable; showing its workers directly\n", t.Name)

		// Query the workers in parallel so a second dead node does not
		// double the wait; keep their order for stable output.
		snaps := make([]*pulsev1.ClusterSnapshot, len(workers))
		errs := make([]error, len(workers))
		dts := make([]client.Target, len(workers))
		var wg sync.WaitGroup
		for j, w := range workers {
			dt := t
			dt.Name, dt.Address = client.DirectName(t.Name, w.NodeID), w.Address
			dts[j] = dt
			wg.Go(func() { snaps[j], errs[j] = get(ctx, dt, timeout) })
		}
		wg.Wait()
		for j := range workers {
			if errs[j] != nil {
				fmt.Fprintf(stderr, "%s (%s): %s\n", dts[j].Name, dts[j].Address, client.Describe(errs[j]))
				continue
			}
			results = append(results, statusResult{t.Name + " (direct)", snaps[j]})
		}
	}
	return results, firstErr
}

// learnNodes refreshes the fallback cache from every endpoint that answered,
// so people who only ever run `serverpulse status` (e.g. from scripts) still
// get fallback when the master later goes down. Failures are ignored: the
// cache is an optimisation, not part of the command's result.
func learnNodes(ctx context.Context, cfg *cliconfig.Config, results []statusResult, timeout time.Duration, cache *nodecache.Cache) {
	answered := map[string]string{} // endpoint name → master node_id
	for _, r := range results {
		answered[r.via] = r.snap.GetSourceNodeId()
	}
	for _, t := range targets(cfg) {
		master, ok := answered[t.Name]
		if !ok {
			continue
		}
		conn, c, err := client.Dial(t)
		if err != nil {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, timeout)
		resp, err := c.ListNodes(lctx, &pulsev1.ListNodesRequest{})
		cancel()
		conn.Close()
		if err != nil {
			continue
		}
		ev := client.NodesEvent{Endpoint: t.Name, MasterNodeID: master, Nodes: resp.GetNodes()}
		_ = cache.Put(t.Name, cacheEntry(ev, time.Now()))
	}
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
			// sys may be nil before a node's first sample.
			if sys != nil && sys.TemperatureCelsius != nil {
				temp = fmt.Sprintf("%.0f°C", *sys.TemperatureCelsius)
			}
			running := 0
			for _, c := range n.GetContainers() {
				if c.GetState() == pulsev1.ContainerState_CONTAINER_STATE_RUNNING {
					running++
				}
			}
			status := strings.ToLower(strings.TrimPrefix(n.GetStatus().String(), "NODE_STATUS_"))
			// No sample yet (agent just started): show "-" rather than a misleading 0%.
			cpu, mem := "-", "-"
			if sys != nil {
				cpu, mem = fmt.Sprintf("%.1f%%", sys.GetCpuPercent()), fmt.Sprintf("%.1f%%", sys.GetMemPercent())
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d/%d\t%s\n",
				n.GetNodeId(), status, cpu, mem, disk, temp,
				running, len(n.GetContainers()), via[i])
		}
	}
	tw.Flush()
}
