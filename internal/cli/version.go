package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

// newVersionCmd prints the local build, then the agent version of every
// node reachable through the CLI config (PRD §4.D), using the same routing
// and fallback as `status`.
func newVersionCmd(configPath *string) *cobra.Command {
	var (
		local   bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print this binary's version and the agent version of every node",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			fmt.Fprintln(out, version.String())
			if local {
				return nil
			}
			l, err := loadConfig(cmd, *configPath)
			if errors.Is(err, cliconfig.ErrNotFound) {
				fmt.Fprintln(stderr, "\nNo CLI config, so no agents to ask. Create one with: serverpulse config init")
				return nil
			}
			if err != nil {
				return err
			}
			cfg := &l.Config
			var entries map[string]nodecache.Entry
			if cfg.Fallback.Enabled {
				if cache := openNodeCache(cfg); cache != nil {
					entries = cache.Load()
				}
			}
			apis := &apiVersions{m: map[string]string{}}
			results, firstErr := collectStatus(cmd.Context(), cfg, entries, timeout, versionGetter(apis), stderr)
			fmt.Fprintln(out)
			reportVersions(out, stderr, version.Version, version.APIVersion, results, apis.m)
			return firstErr
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "only print the local binary version")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}

// apiVersions collects each endpoint's API version; workers reached
// directly are queried in parallel, hence the mutex.
type apiVersions struct {
	mu sync.Mutex
	m  map[string]string // target name → api_version
}

// versionGetter asks GetAgentInfo for the endpoint's API version, then
// GetCluster for the nodes behind it (each carries its own agent version).
func versionGetter(apis *apiVersions) clusterGetter {
	return func(ctx context.Context, t client.Target, timeout time.Duration) (*pulsev1.ClusterSnapshot, error) {
		conn, c, err := client.Dial(t)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		info, err := c.GetAgentInfo(ctx, &pulsev1.GetAgentInfoRequest{})
		if err != nil {
			return nil, err
		}
		apis.mu.Lock()
		apis.m[t.Name] = info.GetInfo().GetApiVersion()
		apis.mu.Unlock()
		resp, err := c.GetCluster(ctx, &pulsev1.GetClusterRequest{})
		return resp.GetSnapshot(), err
	}
}

// reportVersions prints one row per node and flags agents older or newer
// than this CLI; API version mismatches (NFR-12) go to stderr.
func reportVersions(out, stderr io.Writer, cliVersion, cliAPI string, results []statusResult, apis map[string]string) {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tAGENT\tVIA\t")
	older := false
	for _, r := range results {
		for _, n := range r.snap.GetNodes() {
			v := n.GetHost().GetAgentVersion()
			note := ""
			if c, ok := version.Compare(v, cliVersion); ok && c < 0 {
				note, older = "⚠ older than this CLI", true
			} else if ok && c > 0 {
				note = "newer than this CLI"
			}
			if v == "" {
				v = "-" // no sample yet, or an agent too old to report it
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", n.GetNodeId(), v, r.via, note)
		}
	}
	tw.Flush()
	if older {
		fmt.Fprintln(stderr, "\nUpgrade the flagged nodes: workers first, then the master (see README, \"Rilis & upgrade\").")
	}

	names := make([]string, 0, len(apis))
	for name := range apis {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if api := apis[name]; api != "" && api != cliAPI {
			fmt.Fprintf(stderr, "warning: %s speaks API %s but this CLI speaks %s; some data or commands may not work\n", name, api, cliAPI)
		}
	}
}
