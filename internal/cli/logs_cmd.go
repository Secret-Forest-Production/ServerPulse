package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/termsafe"
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
)

func parseSince(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return time.Time{}, fmt.Errorf("not a duration or RFC3339 timestamp")
	}
	return time.Now().Add(-d), nil
}

func printLogLine(w io.Writer, entry *pulsev1.LogEntry, showTimestamps, onlyStdout, onlyStderr bool) {
	if onlyStdout && entry.GetStream() == pulsev1.LogStream_LOG_STREAM_STDERR {
		return
	}
	if onlyStderr && entry.GetStream() == pulsev1.LogStream_LOG_STREAM_STDOUT {
		return
	}

	var parts []string
	if showTimestamps && entry.GetTimestamp() != nil {
		parts = append(parts, entry.GetTimestamp().AsTime().Local().Format(time.RFC3339Nano))
	}

	line := termsafe.Sanitize(entry.GetLine())
	parts = append(parts, line)

	fmt.Fprintln(w, strings.Join(parts, " "))
}

func newLogsCmd(configPath *string) *cobra.Command {
	var (
		follow     bool
		tail       uint32
		since      string
		showStdout bool
		showStderr bool
		timestamps bool
		output     string
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:               "logs <node>/<container>",
		Short:             "Print container logs",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeNodeContainer(configPath),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodeID, containerRef, err := parseNodeContainer(args[0])
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}

			var sinceTime time.Time
			if since != "" {
				sinceTime, err = parseSince(since)
				if err != nil {
					return exitcode.Wrap(exitcode.Usage, fmt.Errorf("invalid --since %q: %w", since, err))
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

			openLogs := logsFunc(dir)
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()

			incStdout := showStdout
			incStderr := showStderr
			if incStdout && incStderr {
				incStdout = false
				incStderr = false
			}

			stream, err := openLogs(ctx, tui.LogRequest{
				Endpoint:      epName,
				NodeID:        nodeID,
				ContainerID:   containerRef,
				Tail:          tail,
				Follow:        follow,
				Since:         sinceTime,
				IncludeStdout: incStdout,
				IncludeStderr: incStderr,
			})
			if err != nil {
				code := client.ExitCode(err)
				return exitcode.Wrap(code, fmt.Errorf("logs %s/%s: %s", nodeID, containerRef, client.Describe(err)))
			}

			out := cmd.OutOrStdout()
			stderr := cmd.ErrOrStderr()
			isJSON := output == "json"

			for {
				resp, err := stream.Recv()
				if err != nil {
					if errors.Is(err, io.EOF) {
						return nil
					}
					if status.Code(err) == codes.Canceled {
						return nil
					}
					code := client.ExitCode(err)
					return exitcode.Wrap(code, fmt.Errorf("log stream: %s", client.Describe(err)))
				}

				if n := resp.GetDroppedLines(); n > 0 {
					fmt.Fprintf(stderr, "··· %d lines dropped ···\n", n)
				}

				for _, entry := range resp.GetEntries() {
					if isJSON {
						b, err := protojson.Marshal(entry)
						if err != nil {
							return err
						}
						fmt.Fprintln(out, string(b))
					} else {
						printLogLine(out, entry, timestamps, showStdout, showStderr)
					}
				}

				if !follow {
					return nil
				}
			}
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow log output")
	cmd.Flags().Uint32VarP(&tail, "tail", "n", 200, "number of lines from the end")
	cmd.Flags().StringVar(&since, "since", "", "show logs since duration (5m, 1h) or RFC3339 timestamp")
	cmd.Flags().BoolVar(&showStdout, "stdout", false, "show only stdout")
	cmd.Flags().BoolVar(&showStderr, "stderr", false, "show only stderr")
	cmd.Flags().BoolVarP(&timestamps, "timestamps", "t", false, "show timestamps")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}
