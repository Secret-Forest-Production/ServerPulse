package client

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/server"
)

const goodToken = "spk_good"

// startAgent runs a real PulseService (with auth) on an in-memory listener
// and returns a client using token, plus a function that stops the server.
func startAgent(t *testing.T, token string) (pulsev1.PulseServiceClient, func()) {
	t.Helper()
	v, err := auth.NewVerifier([]auth.TokenConfig{{Name: "t", SHA256: auth.Hash(goodToken), Scope: "read"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	guard := auth.NewGuard(v, nil)
	guard.AllowPeer = func(net.Addr) bool { return true }
	svc := server.New(server.Options{NodeID: "stb-1", StreamInterval: 50 * time.Millisecond}, server.LocalCluster{
		Ref:   &pulsev1.NodeRef{NodeId: "stb-1"},
		Local: func() *pulsev1.NodeSnapshot { return &pulsev1.NodeSnapshot{NodeId: "stb-1"} },
	})
	gs, _ := server.NewGRPCServer(svc, guard, nil)
	lis := bufconn.Listen(1 << 20)
	go gs.Serve(lis) //nolint:errcheck

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.BearerToken(token)),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); gs.Stop() })
	return pulsev1.NewPulseServiceClient(conn), gs.Stop
}

func newTestWatcher(c pulsev1.PulseServiceClient, events chan any) *Watcher {
	return &Watcher{
		target:    Target{Name: "home"},
		interval:  50 * time.Millisecond,
		events:    events,
		reconnect: make(chan struct{}, 1),
		client:    c,
		backoff:   func(int) time.Duration { return 20 * time.Millisecond },
		now:       time.Now,
	}
}

// next waits for the next event matching pred, failing after 3s.
func next(t *testing.T, events chan any, pred func(any) bool) any {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if pred(ev) {
				return ev
			}
		case <-timeout:
			t.Fatal("timed out waiting for event")
		}
	}
}

func isState(s State) func(any) bool {
	return func(ev any) bool {
		se, ok := ev.(StateEvent)
		return ok && se.State == s
	}
}

func TestWatcherStreamsSnapshots(t *testing.T) {
	c, _ := startAgent(t, goodToken)
	events := make(chan any, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go newTestWatcher(c, events).Run(ctx)

	ev := next(t, events, isState(StateConnected)).(StateEvent)
	if ev.Info.GetNodeId() != "stb-1" {
		t.Fatalf("info = %v", ev.Info)
	}
	for range 2 {
		snap := next(t, events, func(e any) bool { _, ok := e.(SnapshotEvent); return ok }).(SnapshotEvent)
		if snap.Endpoint != "home" || snap.Snapshot.GetNodes()[0].GetNodeId() != "stb-1" {
			t.Fatalf("snapshot = %+v", snap)
		}
	}
}

func TestWatcherEmitsNodeDirectory(t *testing.T) {
	c, _ := startAgent(t, goodToken)
	events := make(chan any, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go newTestWatcher(c, events).Run(ctx)

	ev := next(t, events, func(e any) bool { _, ok := e.(NodesEvent); return ok }).(NodesEvent)
	if ev.Endpoint != "home" || ev.MasterNodeID != "stb-1" || len(ev.Nodes) != 1 || ev.Nodes[0].GetNodeId() != "stb-1" {
		t.Fatalf("nodes event = %+v", ev)
	}
	// The directory arrives before data, and the session carries on.
	next(t, events, isState(StateConnected))
}

func TestWatcherStopsOnAuthFailureUntilReconnect(t *testing.T) {
	c, _ := startAgent(t, "spk_wrong")
	events := make(chan any, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newTestWatcher(c, events)
	go w.Run(ctx)

	next(t, events, isState(StateAuthFailed))
	select {
	case ev := <-events:
		t.Fatalf("watcher should wait after auth failure, got %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}

	w.Reconnect()
	next(t, events, isState(StateConnecting))
	next(t, events, isState(StateAuthFailed))
}

func TestWatcherReconnectsWhenAgentGoesAway(t *testing.T) {
	c, stop := startAgent(t, goodToken)
	events := make(chan any, 64)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go newTestWatcher(c, events).Run(ctx)

	next(t, events, isState(StateConnected))
	stop()
	ev := next(t, events, isState(StateReconnecting)).(StateEvent)
	if ev.Attempt < 1 {
		t.Fatalf("attempt = %d", ev.Attempt)
	}
	second := next(t, events, func(e any) bool {
		se, ok := e.(StateEvent)
		return ok && se.State == StateReconnecting && se.Attempt >= 2
	}).(StateEvent)
	if second.Err == nil {
		t.Fatal("reconnect event should carry the error")
	}
}

func TestBackoff(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 10: 30 * time.Second} {
		got := Backoff(attempt)
		if got < want*8/10 || got > want*12/10 {
			t.Errorf("Backoff(%d) = %v, want %v ±20%%", attempt, got, want)
		}
	}
}
