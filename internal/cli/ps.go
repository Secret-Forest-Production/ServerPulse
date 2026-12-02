package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)

type containerRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	Health string `json:"health"`
}

func newPsCmd(configPath *string) *cobra.Command {
	var (
		all     bool
		output  string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:               "ps <node>",
		Short:             "List containers on a node",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeNodeIDs(configPath),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodeID := args[0]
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

			var targetNode *pulsev1.NodeSnapshot
			for _, r := range results {
				for _, n := range r.snap.GetNodes() {
					if n.GetNodeId() == nodeID {
						targetNode = n
						break
					}
				}
				if targetNode != nil {
					break
				}
			}

			if targetNode == nil {
				return exitcode.Wrap(exitcode.NotFound, fmt.Errorf("node %q not found", nodeID))
			}

			if targetNode.GetDockerError() != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s docker: %s\n", nodeID, targetNode.GetDockerError())
			}

			var containers []*pulsev1.Container
			for _, c := range targetNode.GetContainers() {
				if all || c.GetState() == pulsev1.ContainerState_CONTAINER_STATE_RUNNING {
					containers = append(containers, c)
				}
			}

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				var parts []string
				for _, c := range containers {
					b, err := protojson.Marshal(c)
					if err != nil {
						return err
					}
					parts = append(parts, string(b))
				}
				fmt.Fprintf(out, "[%s]\n", strings.Join(parts, ","))
			case "table", "":
				printContainersTable(out, containers)
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", output))
			}

			return firstErr
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "show all containers (default shows just running)")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}

func printContainersTable(w io.Writer, containers []*pulsev1.Container) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CONTAINER ID\tNAME\tIMAGE\tSTATE\tSTATUS\tHEALTH")
	for _, c := range containers {
		id := c.GetId()
		if len(id) > 12 {
			id = id[:12]
		}
		state := strings.ToLower(strings.TrimPrefix(c.GetState().String(), "CONTAINER_STATE_"))
		health := c.GetHealth()
		if health == "" {
			health = "-"
		}
		statusText := c.GetStatusText()
		if statusText == "" {
			statusText = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			id,
			c.GetName(),
			c.GetImage(),
			state,
			statusText,
			health,
		)
	}
	tw.Flush()
}
