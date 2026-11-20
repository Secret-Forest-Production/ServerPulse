package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)


type nodeRow struct {
	NodeID      string `json:"node_id"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Via         string `json:"via"`
	Address     string `json:"address"`
}

func newNodesCmd(configPath *string) *cobra.Command {
	var (
		output  string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "nodes",
		Short: "List all nodes, their status, data source and address",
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
				// Re-load entries after learning
				entries = cache.Load()
			}

			rows := buildNodeRows(cfg, results, entries)

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				data, err := json.MarshalIndent(rows, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(data))
			case "table", "":
				printNodesTable(out, rows)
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

func buildNodeRows(cfg *cliconfig.Config, results []statusResult, entries map[string]nodecache.Entry) []nodeRow {
	var rows []nodeRow

	// Map to lookup direct address from cache and config
	addrs := make(map[string]string)
	for _, ep := range cfg.Endpoints {
		addrs[ep.Name] = ep.Address
		for _, fb := range ep.Fallback {
			if fb.Address != "" {
				addrs[fb.NodeID] = fb.Address
			}
		}
	}
	for _, entry := range entries {
		for _, n := range entry.Nodes {
			if n.DirectAddress != "" {
				addrs[n.NodeID] = n.DirectAddress
			}
		}
	}

	for _, r := range results {
		for _, n := range r.snap.GetNodes() {
			statusStr := strings.ToLower(strings.TrimPrefix(n.GetStatus().String(), "NODE_STATUS_"))
			disp := n.GetDisplayName()
			if disp == "" {
				disp = n.GetNodeId()
			}

			addr := addrs[n.GetNodeId()]
			if addr == "" {
				// Fallback to endpoint address if single-node / direct
				addr = addrs[r.via]
			}
			if addr == "" {
				addr = "-"
			}

			rows = append(rows, nodeRow{
				NodeID:      n.GetNodeId(),
				DisplayName: disp,
				Status:      statusStr,
				Via:         r.via,
				Address:     addr,
			})
		}
	}
	return rows
}

func printNodesTable(w io.Writer, rows []nodeRow) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tDISPLAY NAME\tSTATUS\tVIA\tADDRESS")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.NodeID, r.DisplayName, r.Status, r.Via, r.Address)
	}
	tw.Flush()
}
