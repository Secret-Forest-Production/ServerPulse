// Package client connects the CLI to agents: one-shot calls for
// non-interactive commands and long-lived, self-reconnecting watch streams
// for the TUI.
package client

import (
	"context"
	"math/rand/v2"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	_ "google.golang.org/grpc/encoding/gzip" // registers the gzip compressor
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

// Target is one endpoint the CLI talks to.
type Target struct {
	Name        string
	Address     string
	Token       string
	Compression string // "" or "gzip"
}

// Dial creates a lazily-connecting client. No network I/O happens until
// the first RPC.
func Dial(t Target) (*grpc.ClientConn, pulsev1.PulseServiceClient, error) {
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.BearerToken(t.Token)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                20 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	}
	if t.Compression == "gzip" {
		opts = append(opts, grpc.WithDefaultCallOptions(grpc.UseCompressor("gzip")))
	}
	conn, err := grpc.NewClient(t.Address, opts...)
	if err != nil {
		return nil, nil, err
	}
	return conn, pulsev1.NewPulseServiceClient(conn), nil
}

// ExitCode maps a gRPC error to the CLI exit codes (PRD §4.D).
func ExitCode(err error) int {
	switch status.Code(err) {
	case codes.OK:
		return exitcode.OK
	case codes.Unauthenticated:
		return exitcode.Auth
	case codes.Unavailable, codes.DeadlineExceeded:
		return exitcode.Unreachable
	case codes.NotFound:
		return exitcode.NotFound
	case codes.PermissionDenied:
		return exitcode.Denied
	default:
		return exitcode.General
	}
}

// Describe turns a gRPC error into a short, user-facing explanation.
func Describe(err error) string {
	st, ok := status.FromError(err)
	if !ok {
		return err.Error()
	}
	switch st.Code() {
	case codes.Unauthenticated:
		return "token rejected (" + st.Message() + ")"
	case codes.PermissionDenied:
		return "not allowed: " + st.Message()
	case codes.Unavailable:
		msg := strings.ToLower(st.Message())
		switch {
		case strings.Contains(msg, "refused"):
			return "connection refused (is the agent running, and is the port right?)"
		case strings.Contains(msg, "no such host"), strings.Contains(msg, "zero addresses"):
			return "unknown host (check the name, or use the Tailscale IP if MagicDNS is off)"
		case strings.Contains(msg, "timeout"), strings.Contains(msg, "unreachable"), strings.Contains(msg, "no route"):
			return "no route to host (is Tailscale up on both machines?)"
		}
		return "unreachable: " + st.Message()
	case codes.DeadlineExceeded:
		return "timed out"
	case codes.Unimplemented:
		// An older agent (on the node itself, or a worker behind the
		// master) that predates this RPC.
		return "the agent is too old for this feature; upgrade serverpulse on that node (" + st.Message() + ")"
	default:
		return st.Message()
	}
}

// State is the connection state of one endpoint, shown in the status bar.
type State int

const (
	StateConnecting State = iota
	StateConnected
	StateReconnecting
	StateAuthFailed
)

func (s State) String() string {
	switch s {
	case StateConnecting:
		return "connecting"
	case StateConnected:
		return "connected"
	case StateReconnecting:
		return "reconnecting"
	case StateAuthFailed:
		return "auth failed"
	default:
		return "unknown"
	}
}

// StateEvent reports a connection state change for an endpoint.
type StateEvent struct {
	Endpoint string
	State    State
	Attempt  int // reconnect attempt number while Reconnecting
	Err      error
	Info     *pulsev1.AgentInfo // set once Connected
}

// SnapshotEvent carries one ClusterSnapshot from an endpoint.
type SnapshotEvent struct {
	Endpoint   string
	Snapshot   *pulsev1.ClusterSnapshot
	ReceivedAt time.Time
}

// NodesEvent carries an endpoint's node directory (ListNodes), sent once
// per session right after GetAgentInfo succeeds. MasterNodeID is the node
// that answered, so it can be told apart from the workers it reports.
type NodesEvent struct {
	Endpoint     string
	MasterNodeID string
	Nodes        []*pulsev1.NodeRef
}

// Watcher keeps a WatchCluster stream open to one endpoint, reconnecting
// with exponential backoff (1s→30s, ±20% jitter). It gives up only on
// UNAUTHENTICATED, and then waits for an explicit Reconnect.
type Watcher struct {
	target    Target
	interval  time.Duration
	events    chan<- any
	reconnect chan struct{}
	conn      *grpc.ClientConn // nil in tests

	// Overridable in tests.
	client  pulsev1.PulseServiceClient
	backoff func(attempt int) time.Duration
	now     func() time.Time
}

func NewWatcher(t Target, interval time.Duration, events chan<- any) (*Watcher, error) {
	conn, c, err := Dial(t)
	if err != nil {
		return nil, err
	}
	return &Watcher{
		conn:      conn,
		target:    t,
		interval:  interval,
		events:    events,
		reconnect: make(chan struct{}, 1),
		client:    c,
		backoff:   Backoff,
		now:       time.Now,
	}, nil
}

// Reconnect drops the current wait (backoff or auth failure) and retries now.
func (w *Watcher) Reconnect() {
	select {
	case w.reconnect <- struct{}{}:
	default:
	}
}

func (w *Watcher) emit(ctx context.Context, ev any) {
	select {
	case w.events <- ev:
	case <-ctx.Done():
	}
}

// Run blocks until ctx is cancelled, then closes the connection.
func (w *Watcher) Run(ctx context.Context) {
	if w.conn != nil {
		defer w.conn.Close()
	}
	attempt := 0
	for ctx.Err() == nil {
		st := StateConnecting
		if attempt > 0 {
			st = StateReconnecting
		}
		w.emit(ctx, StateEvent{Endpoint: w.target.Name, State: st, Attempt: attempt})

		started := w.now()
		connected, err := w.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected && w.now().Sub(started) > time.Minute {
			attempt = 0 // a long healthy session resets the backoff
		}

		if status.Code(err) == codes.Unauthenticated {
			w.emit(ctx, StateEvent{Endpoint: w.target.Name, State: StateAuthFailed, Err: err})
			select {
			case <-ctx.Done():
				return
			case <-w.reconnect:
				attempt = 0
				continue
			}
		}

		attempt++
		w.emit(ctx, StateEvent{Endpoint: w.target.Name, State: StateReconnecting, Attempt: attempt, Err: err})
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.backoff(attempt)):
		case <-w.reconnect:
		}
	}
}

// session runs one connection: GetAgentInfo, then the watch stream until it
// fails. It reports whether the connection got as far as Connected.
func (w *Watcher) session(ctx context.Context) (connected bool, err error) {
	ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
	info, err := w.client.GetAgentInfo(ictx, &pulsev1.GetAgentInfoRequest{})
	cancel()
	if err != nil {
		return false, err
	}

	// Learn the node directory so the CLI can fall back to the workers
	// when this endpoint (a master) goes down later (PRD §6.3). It is
	// best-effort: an agent without ListNodes must still be watchable.
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	nodes, lerr := w.client.ListNodes(lctx, &pulsev1.ListNodesRequest{})
	cancel()
	if lerr == nil {
		w.emit(ctx, NodesEvent{Endpoint: w.target.Name, MasterNodeID: info.GetInfo().GetNodeId(), Nodes: nodes.GetNodes()})
	}

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := w.client.WatchCluster(sctx, &pulsev1.WatchClusterRequest{IntervalMs: uint32(w.interval / time.Millisecond)})
	if err != nil {
		return false, err
	}
	first := true
	for {
		msg, err := stream.Recv()
		if err != nil {
			return !first, err
		}
		if first {
			// Report Connected only once data flows, so a stream that is
			// rejected right away never flashes "connected".
			w.emit(ctx, StateEvent{Endpoint: w.target.Name, State: StateConnected, Info: info.GetInfo()})
			first = false
		}
		w.emit(ctx, SnapshotEvent{Endpoint: w.target.Name, Snapshot: msg.GetSnapshot(), ReceivedAt: w.now()})
	}
}

// Backoff returns 1s, 2s, 4s … capped at 30s, with ±20% jitter.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := time.Second << min(attempt-1, 5)
	d = min(d, 30*time.Second)
	jitter := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * jitter)
}
