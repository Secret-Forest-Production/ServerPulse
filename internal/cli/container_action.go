package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
)

// parseNodeContainer splits "node/container" into its parts.
func parseNodeContainer(arg string) (nodeID, containerRef string, err error) {
	i := strings.IndexByte(arg, '/')
	if i < 0 {
		return "", "", fmt.Errorf("expected <node>/<container>, got %q", arg)
	}
	nodeID = arg[:i]
	containerRef = arg[i+1:]
	if nodeID == "" {
		return "", "", fmt.Errorf("node ID is empty in %q", arg)
	}
	if containerRef == "" {
		return "", "", fmt.Errorf("container reference is empty in %q", arg)
	}
	return nodeID, containerRef, nil
}

func actionVerb(a pulsev1.ContainerActionType) string {
	switch a {
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START:
		return "start"
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP:
		return "stop"
	default:
		return "restart"
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

func isTTY(cmd *cobra.Command) bool {
	if f, ok := cmd.InOrStdin().(*os.File); ok {
		fi, err := f.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
	return false
}

func buildDirectory(cmd *cobra.Command, configPath string, timeout time.Duration) (*directory, []statusResult, error) {
	l, err := loadConfig(cmd, configPath)
	if err != nil {
		return nil, nil, err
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

	ts := targets(cfg)
	dir := newDirectory(ts)
	for i, t := range ts {
		override, cached, _ := fallbackSeed(cfg.Endpoints[i], entries)
		dir.seed(t.Name, override, cached)
	}

	if firstErr != nil && len(results) == 0 {
		return nil, nil, firstErr
	}
	return dir, results, firstErr
}

func findNode(results []statusResult, nodeID string) (endpoint string, node *pulsev1.NodeSnapshot, ok bool) {
	for _, r := range results {
		for _, n := range r.snap.GetNodes() {
			if n.GetNodeId() == nodeID {
				return r.via, n, true
			}
		}
	}
	return "", nil, false
}

func newActionCmd(configPath *string, action pulsev1.ContainerActionType) *cobra.Command {
	var (
		yes     bool
		output  string
		timeout time.Duration
	)

	name := actionVerb(action)

	cmd := &cobra.Command{
		Use:               name + " <node>/<container>",
		Short:             capitalize(name) + " a container",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeNodeContainer(configPath),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodeID, containerRef, err := parseNodeContainer(args[0])
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}

			if action != pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START {
				if !yes {
					if !isTTY(cmd) {
						return exitcode.Wrap(exitcode.Usage,
							fmt.Errorf("refusing %s without --yes (stdin is not a terminal)", name))
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "%s %s on %s? [y/N] ",
						capitalize(name), containerRef, nodeID)
					var answer string
					_, _ = fmt.Fscanln(cmd.InOrStdin(), &answer)
					if answer != "y" && answer != "Y" {
						return exitcode.Wrap(exitcode.Usage, fmt.Errorf("cancelled"))
					}
				}
			}

			dir, results, err := buildDirectory(cmd, *configPath, timeout)
			if dir == nil {
				return exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("all endpoints unreachable"))
			}

			endpoint, _, ok := findNode(results, nodeID)
			if !ok {
				return exitcode.Wrap(exitcode.NotFound, fmt.Errorf("node %q not found", nodeID))
			}
			epName := strings.TrimSuffix(endpoint, " (direct)")

			act := actFunc(dir)
			ctx, cancel := context.WithTimeout(cmd.Context(), 25*time.Second)
			defer cancel()
			resp, err := act(ctx, tui.ActionRequest{
				Endpoint:    epName,
				NodeID:      nodeID,
				ContainerID: containerRef,
				Action:      action,
			})
			if err != nil {
				code := client.ExitCode(err)
				return exitcode.Wrap(code, fmt.Errorf("%s %s/%s: %s", name, nodeID, containerRef, client.Describe(err)))
			}

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				b, err := protojson.Marshal(resp)
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(b))
			case "table", "":
				msg := resp.GetMessage()
				if msg == "" {
					msg = fmt.Sprintf("%s %s/%s", name, nodeID, containerRef)
				}
				fmt.Fprintln(out, "✓", msg)
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", output))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation prompt")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}
