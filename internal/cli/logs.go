package cli

import (
	"context"

	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
)

// logsFunc opens a log stream on wherever the node's data came from, like
// actFunc. The connection lives as long as ctx: the viewer cancels it on
// Esc, which also cancels the stream on the master and the worker.
func logsFunc(dir *directory) tui.LogsFunc {
	return func(ctx context.Context, req tui.LogRequest) (tui.LogStream, error) {
		t, err := dir.target(req.Endpoint)
		if err != nil {
			return nil, err
		}
		conn, c, err := client.Dial(t)
		if err != nil {
			return nil, err
		}
		go func() {
			<-ctx.Done()
			conn.Close()
		}()
		r := &pulsev1.StreamContainerLogsRequest{
			NodeId:        req.NodeID,
			ContainerId:   req.ContainerID,
			TailLines:     req.Tail,
			Follow:        req.Follow,
			IncludeStdout: req.IncludeStdout,
			IncludeStderr: req.IncludeStderr,
		}
		if !req.Since.IsZero() {
			r.Since = timestamppb.New(req.Since)
		}
		return c.StreamContainerLogs(ctx, r)
	}
}
