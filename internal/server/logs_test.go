package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
	"github.com/Secret-Forest-Production/serverpulse/internal/logs"
)

const secretLine = "password=hunter2"

// fakeLogs sends lines, then either ends or (follow) waits for cancellation.
type fakeLogs struct {
	mu       sync.Mutex
	got      []logs.Options
	refs     []string
	lines    []string
	err      error
	started  chan struct{} // closed when a stream starts, if set
	canceled chan struct{} // closed when a following stream sees ctx done, if set
}

func (f *fakeLogs) StreamLogs(ctx context.Context, ref string, o logs.Options, send logs.Sender) (string, logs.Stats, error) {
	f.mu.Lock()
	f.got = append(f.got, o)
	f.refs = append(f.refs, ref)
	err := f.err
	lines := f.lines
	started := f.started
	canceled := f.canceled
	f.mu.Unlock()
	if err != nil {
		return "", logs.Stats{}, err
	}
	var st logs.Stats
	if err := send(&pulsev1.StreamContainerLogsResponse{}); err != nil {
		return ref, st, err
	}
	for _, l := range lines {
		if err := send(&pulsev1.StreamContainerLogsResponse{Entries: []*pulsev1.LogEntry{{Line: l}}}); err != nil {
			return ref, st, err
		}
		st.Lines++
	}
	if started != nil {
		close(started)
	}
	if o.Follow {
		<-ctx.Done()
		if canceled != nil {
			close(canceled)
		}
		return ref, st, ctx.Err()
	}
	return "app-" + ref, st, nil
}

// serve runs svc on an in-memory listener without auth (auth has its own
// tests) and returns a client for it.
func serve(t *testing.T, svc pulsev1.PulseServiceServer) pulsev1.PulseServiceClient {
	t.Helper()
	gs := grpc.NewServer()
	pulsev1.RegisterPulseServiceServer(gs, svc)
	lis := bufconn.Listen(1 << 20)
	go gs.Serve(lis) //nolint:errcheck
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return pulsev1.NewPulseServiceClient(conn)
}

func newLogServer(node string, l LogStreamer, router Router, enabled bool, maxStreams int) (*Server, *lockedBuffer) {
	audit := &lockedBuffer{}
	return New(Options{
		NodeID:        node,
		LogsEnabled:   enabled,
		Logs:          l,
		Router:        router,
		MaxLogStreams: maxStreams,
		DefaultTail:   200,
		MaxTail:       5000,
		Audit:         slog.New(slog.NewTextHandler(audit, nil)),
	}, LocalCluster{}), audit
}

// lockedBuffer guards the audit buffer: records are written from server
// goroutines while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// drain reads a stream to the end and returns its lines and final error.
func drain(stream grpc.ServerStreamingClient[pulsev1.StreamContainerLogsResponse]) ([]string, error) {
	var out []string
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		for _, e := range resp.GetEntries() {
			out = append(out, e.GetLine())
		}
	}
}

func TestStreamContainerLogsLocal(t *testing.T) {
	f := &fakeLogs{lines: []string{"a", secretLine}}
	s, audit := newLogServer("stb-2", f, nil, true, 4)
	c := serve(t, s)

	stream, err := c.StreamContainerLogs(ctxT(t), &pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "redis"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := drain(stream)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,"+secretLine {
		t.Fatalf("lines = %v", got)
	}
	o := f.got[0]
	if o.Tail != 200 || !o.Stdout || !o.Stderr || o.Follow || !o.Since.IsZero() {
		t.Fatalf("options = %+v, want default tail and both streams", o)
	}

	// The record is written after the handler returns, which can be just
	// after the client sees EOF.
	waitFor(t, func() bool { return strings.Contains(audit.String(), "container_logs") })
	rec := audit.String()
	for _, want := range []string{"container=app-redis", "lines=2", "result=ok", "proxied=false"} {
		if !strings.Contains(rec, want) {
			t.Errorf("record missing %q: %s", want, rec)
		}
	}
	if strings.Contains(rec, secretLine) {
		t.Fatal("log contents leaked into the agent log")
	}
}

func TestStreamContainerLogsOptions(t *testing.T) {
	f := &fakeLogs{}
	s, _ := newLogServer("stb-2", f, nil, true, 4)
	c := serve(t, s)
	since := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	stream, err := c.StreamContainerLogs(ctxT(t), &pulsev1.StreamContainerLogsRequest{
		NodeId: "stb-2", ContainerId: "redis", TailLines: 99999, IncludeStderr: true,
		Since: timestampOf(since),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drain(stream); err != nil {
		t.Fatal(err)
	}
	o := f.got[0]
	if o.Tail != 5000 || o.Stdout || !o.Stderr || !o.Since.Equal(since) {
		t.Fatalf("options = %+v", o)
	}
}

func TestStreamContainerLogsErrors(t *testing.T) {
	cases := []struct {
		name string
		srv  func() *Server
		req  *pulsev1.StreamContainerLogsRequest
		code codes.Code
	}{
		{"missing container", func() *Server { s, _ := newLogServer("stb-2", &fakeLogs{}, nil, true, 4); return s },
			&pulsev1.StreamContainerLogsRequest{NodeId: "stb-2"}, codes.InvalidArgument},
		{"disabled", func() *Server { s, _ := newLogServer("stb-2", &fakeLogs{}, nil, false, 4); return s },
			&pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "x"}, codes.PermissionDenied},
		{"no docker", func() *Server { s, _ := newLogServer("stb-2", nil, nil, true, 4); return s },
			&pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "x"}, codes.FailedPrecondition},
		{"not found", func() *Server {
			s, _ := newLogServer("stb-2", &fakeLogs{err: fmt.Errorf("%w: x", collector.ErrContainerNotFound)}, nil, true, 4)
			return s
		}, &pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "x"}, codes.NotFound},
		{"unknown node on worker", func() *Server { s, _ := newLogServer("stb-2", &fakeLogs{}, nil, true, 4); return s },
			&pulsev1.StreamContainerLogsRequest{NodeId: "stb-9", ContainerId: "x"}, codes.NotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, err := serve(t, tc.srv()).StreamContainerLogs(ctxT(t), tc.req)
			if err == nil {
				_, err = drain(stream)
			}
			wantCode(t, err, tc.code)
		})
	}
}

func TestStreamContainerLogsMaxStreams(t *testing.T) {
	f := &fakeLogs{started: make(chan struct{})}
	s, _ := newLogServer("stb-2", f, nil, true, 1)
	c := serve(t, s)

	ctx, cancel := context.WithCancel(ctxT(t))
	first, err := c.StreamContainerLogs(ctx, &pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "a", Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Recv(); err != nil {
		t.Fatal(err)
	}
	<-f.started

	second, err := c.StreamContainerLogs(ctxT(t), &pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "b"})
	if err == nil {
		_, err = drain(second)
	}
	wantCode(t, err, codes.ResourceExhausted)

	// Closing the first stream frees its slot.
	cancel()
	f.mu.Lock()
	f.started = nil
	f.mu.Unlock()
	waitFor(t, func() bool {
		third, err := c.StreamContainerLogs(ctxT(t), &pulsev1.StreamContainerLogsRequest{NodeId: "stb-2", ContainerId: "c"})
		if err != nil {
			return false
		}
		_, err = drain(third)
		return err == nil
	})
}

// routeTo is a Router whose only worker is client c.
type routeTo struct {
	node string
	c    pulsev1.PulseServiceClient
}

func (r routeTo) Route(id string) (pulsev1.PulseServiceClient, bool) { return r.c, id == r.node }

func TestStreamContainerLogsProxiesAndCancelsWorker(t *testing.T) {
	wl := &fakeLogs{lines: []string{"from worker"}, started: make(chan struct{}), canceled: make(chan struct{})}
	worker, workerAudit := newLogServer("stb-3", wl, nil, true, 4)
	master, masterAudit := newLogServer("stb-1", &fakeLogs{}, routeTo{"stb-3", serve(t, worker)}, true, 4)
	c := serve(t, master)

	ctx, cancel := context.WithCancel(ctxT(t))
	stream, err := c.StreamContainerLogs(ctx, &pulsev1.StreamContainerLogsRequest{NodeId: "stb-3", ContainerId: "redis", Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for len(got) == 0 {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range resp.GetEntries() {
			got = append(got, e.GetLine())
		}
	}
	if got[0] != "from worker" {
		t.Fatalf("got %v", got)
	}

	cancel() // Esc in the TUI
	select {
	case <-wl.canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not reach the worker")
	}
	waitFor(t, func() bool {
		return strings.Contains(masterAudit.String(), "proxied=true") && strings.Contains(workerAudit.String(), "container_logs")
	})
}

func TestStreamContainerLogsWorkerDown(t *testing.T) {
	down := &downWorker{}
	master, _ := newLogServer("stb-1", &fakeLogs{}, routeTo{"stb-3", down}, true, 4)
	stream, err := serve(t, master).StreamContainerLogs(ctxT(t), &pulsev1.StreamContainerLogsRequest{NodeId: "stb-3", ContainerId: "x"})
	if err == nil {
		_, err = drain(stream)
	}
	wantCode(t, err, codes.Unavailable)
}

type downWorker struct{ pulsev1.PulseServiceClient }

func (downWorker) StreamContainerLogs(context.Context, *pulsev1.StreamContainerLogsRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pulsev1.StreamContainerLogsResponse], error) {
	return nil, status.Error(codes.Unavailable, "connection refused")
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func timestampOf(t time.Time) *timestamppb.Timestamp { return timestamppb.New(t) }
