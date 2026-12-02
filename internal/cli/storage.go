package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)


type storageRow struct {
	NodeID    string `json:"node_id"`
	DataDir   string `json:"data_dir"`
	State     string `json:"state"`
	UsedBytes uint64 `json:"used_bytes"`
	Quota     uint64 `json:"quota_bytes"`
	FreeFS    uint64 `json:"fs_free_bytes"`
	TotalFS   uint64 `json:"fs_total_bytes"`
	Message   string `json:"message"`
}

func newStorageCmd(configPath *string) *cobra.Command {
	var (
		output  string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:               "storage [<node>]",
		Short:             "Show agent storage status (data dir, quota, free space, state)",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeNodeIDs(configPath),
		RunE: func(cmd *cobra.Command, args []string) error {
			var filterNode string
			if len(args) > 0 {
				filterNode = args[0]
			}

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

			var rows []storageRow
			found := false

			for _, r := range results {
				for _, n := range r.snap.GetNodes() {
					if filterNode != "" && n.GetNodeId() != filterNode {
						continue
					}
					if filterNode != "" {
						found = true
					}

					st := n.GetStorage()
					stateStr := "UNKNOWN"
					dataDir := "-"
					var used, quota, free, total uint64
					msg := "-"

					if st != nil {
						dataDir = st.GetDataDir()
						if dataDir == "" {
							dataDir = "-"
						}
						stateStr = strings.TrimPrefix(st.GetState().String(), "STORAGE_STATE_")
						used = st.GetUsedBytes()
						quota = st.GetQuotaBytes()
						free = st.GetFsFreeBytes()
						total = st.GetFsTotalBytes()
						if st.GetMessage() != "" {
							msg = st.GetMessage()
						}
					}

					rows = append(rows, storageRow{
						NodeID:    n.GetNodeId(),
						DataDir:   dataDir,
						State:     stateStr,
						UsedBytes: used,
						Quota:     quota,
						FreeFS:    free,
						TotalFS:   total,
						Message:   msg,
					})
				}
			}

			if filterNode != "" && !found {
				return exitcode.Wrap(exitcode.NotFound, fmt.Errorf("node %q not found", filterNode))
			}

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				data, err := json.MarshalIndent(rows, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(data))
			case "table", "":
				printStorageTable(out, rows)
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

func printStorageTable(w io.Writer, rows []storageRow) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tDATA DIR\tSTATE\tUSED / QUOTA\tFREE FS\tMESSAGE")
	for _, r := range rows {
		usedQuota := "-"
		if r.Quota > 0 {
			usedQuota = fmt.Sprintf("%s / %s", formatBytes(r.UsedBytes), formatBytes(r.Quota))
		} else if r.UsedBytes > 0 {
			usedQuota = formatBytes(r.UsedBytes)
		}

		freeFS := "-"
		if r.FreeFS > 0 || r.TotalFS > 0 {
			freeFS = formatBytes(r.FreeFS)
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			r.NodeID,
			r.DataDir,
			r.State,
			usedQuota,
			freeFS,
			r.Message,
		)
	}
	tw.Flush()
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	v := float64(b) / float64(div)
	suffix := "KMGTPE"[exp : exp+1]
	if v < 10 {
		return fmt.Sprintf("%.1f %sB", v, suffix)
	}
	return fmt.Sprintf("%.0f %sB", v, suffix)
}
