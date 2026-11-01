package server

import (
	"context"
	"errors"
	"io"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
	"github.com/Secret-Forest-Production/serverpulse/internal/logs"
)

// LogStreamer streams a local container's logs (collector.Docker).
type LogStreamer interface {
	StreamLogs(ctx context.Context, ref string, o logs.Options, send logs.Sender) (name string, st logs.Stats, err error)
}

// StreamContainerLogs tails (and optionally follows) a container's logs,
// locally or proxied to the worker that owns the node (PRD §6.4). Proxied
// streams count against this agent's logs.max_streams too.
func (s *Server) StreamContainerLogs(req *pulsev1.StreamContainerLogsRequest, stream grpc.ServerStreamingServer[pulsev1.StreamContainerLogsResponse]) error {
	if req.GetNodeId() == "" || req.GetContainerId() == "" {
		return status.Error(codes.InvalidArgument, "node_id and container_id are required")
	}
	if !s.opts.LogsEnabled {
		return status.Errorf(codes.PermissionDenied, "container logs are disabled on %s (logs.enabled)", s.opts.NodeID)
	}
	select {
	case s.logSlots <- struct{}{}:
		defer func() { <-s.logSlots }()
	default:
		return status.Errorf(codes.ResourceExhausted, "too many log streams on %s (logs.max_streams = %d)", s.opts.NodeID, cap(s.logSlots))
	}

	ctx := stream.Context()
	start := time.Now()
	var (
		name string
		st   logs.Stats
		err  error
	)
	if req.GetNodeId() != s.opts.NodeID {
		st, err = s.proxyLogs(ctx, req, stream)
	} else {
		name, st, err = s.localLogs(ctx, req, stream)
	}
	err = logStatus(ctx, err)
	s.logRecord(ctx, req, name, start, st, err)
	return err
}

func (s *Server) localLogs(ctx context.Context, req *pulsev1.StreamContainerLogsRequest, stream grpc.ServerStreamingServer[pulsev1.StreamContainerLogsResponse]) (string, logs.Stats, error) {
	if s.opts.Logs == nil {
		return "", logs.Stats{}, collector.ErrNoLogs
	}
	o := logs.Options{
		Tail:   s.tail(req.GetTailLines()),
		Follow: req.GetFollow(),
		Stdout: req.GetIncludeStdout(),
		Stderr: req.GetIncludeStderr(),
	}
	if !o.Stdout && !o.Stderr {
		o.Stdout, o.Stderr = true, true
	}
	if req.GetSince() != nil {
		o.Since = req.GetSince().AsTime()
	}
	return s.opts.Logs.StreamLogs(ctx, req.GetContainerId(), o, stream.Send)
}

// tail applies logs.default_tail for 0 and clamps to logs.max_tail.
func (s *Server) tail(n uint32) uint32 {
	if n == 0 {
		n = s.opts.DefaultTail
	}
	return min(n, s.opts.MaxTail)
}

// proxyLogs relays a worker's log stream unchanged. The master keeps
// nothing; when the client goes away, ctx cancels the worker's stream and
// with it the worker's Docker request.
func (s *Server) proxyLogs(ctx context.Context, req *pulsev1.StreamContainerLogsRequest, stream grpc.ServerStreamingServer[pulsev1.StreamContainerLogsResponse]) (logs.Stats, error) {
	var st logs.Stats
	if s.opts.Router == nil {
		return st, status.Errorf(codes.NotFound, "unknown node %q", req.GetNodeId())
	}
	c, ok := s.opts.Router.Route(req.GetNodeId())
	if !ok {
		return st, status.Errorf(codes.NotFound, "unknown node %q", req.GetNodeId())
	}
	ws, err := c.StreamContainerLogs(ctx, req)
	if err != nil {
		return st, workerErr(req.GetNodeId(), err)
	}
	for {
		resp, err := ws.Recv()
		if errors.Is(err, io.EOF) {
			return st, nil
		}
		if err != nil {
			return st, workerErr(req.GetNodeId(), err)
		}
		st.Lines += uint64(len(resp.GetEntries()))
		st.Dropped += resp.GetDroppedLines()
		if err := stream.Send(resp); err != nil {
			return st, err
		}
	}
}

// workerErr keeps a worker's gRPC status (NotFound, PermissionDenied, …)
// and reports anything else as the worker being unreachable.
func workerErr(node string, err error) error {
	if _, isStatus := status.FromError(err); isStatus {
		return err
	}
	return status.Errorf(codes.Unavailable, "worker %s: %v", node, err)
}

// logStatus maps a stream result to a gRPC status (PRD §5.3). A stream the
// client cancelled ends as Canceled whatever the inner error was.
func logStatus(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	if _, isStatus := status.FromError(err); isStatus {
		return err
	}
	if errors.Is(err, collector.ErrNoLogs) {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return actionStatus(err)
}

// logRecord writes metadata only (who, which container, how long, how many
// lines), never log contents (SEC-10).
func (s *Server) logRecord(ctx context.Context, req *pulsev1.StreamContainerLogsRequest, name string, start time.Time, st logs.Stats, err error) {
	id, _ := auth.FromContext(ctx)
	if name == "" {
		name = req.GetContainerId()
	}
	attrs := []any{
		"event", "container_logs",
		"token", id.Name,
		"node", req.GetNodeId(),
		"container", name,
		"follow", req.GetFollow(),
		"proxied", req.GetNodeId() != s.opts.NodeID,
		"duration", time.Since(start).Round(time.Millisecond).String(),
		"lines", st.Lines,
		"dropped", st.Dropped,
	}
	switch code := status.Code(err); code {
	case codes.OK, codes.Canceled:
		s.opts.Audit.Info("log stream", append(attrs, "result", "ok")...)
	default:
		s.opts.Audit.Warn("log stream", append(attrs, "result", "error", "code", code.String(), "error", status.Convert(err).Message())...)
	}
}
