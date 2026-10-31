package aggregator

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/server"
)

// client.Watcher dials by address and has no dialer hook, so the workers
// listen on loopback TCP instead of bufconn.

const clusterToken = "spk_cluster"

type testWorker struct {
	addr string
	stop func()
}

// startWorker runs a real worker agent (server + auth) that accepts
// acceptToken as its cluster token and reports itself as nodeID.
func startWorker(t *testing.T, nodeID, displayName, acceptToken string) testWorker {
	t.Helper()
	v, err := auth.NewVerifier([]auth.TokenConfig{{Name: "cli", SHA256: auth.Hash("spk_cli"), Scope: "read"}}, auth.Hash(acceptToken))
	if err != nil {
		t.Fatal(err)
	}
	guard := auth.NewGuard(v, nil)
	guard.AllowPeer = func(net.Addr) bool { return true }
	svc := server.New(server.Options{NodeID: nodeID, Mode: pulsev1.AgentMode_AGENT_MODE_WORKER}, server.LocalCluster{
		Ref: &pulsev1.NodeRef{NodeId: nodeID},
		Local: func() *pulsev1.NodeSnapshot {
			return &pulsev1.NodeSnapshot{NodeId: nodeID, DisplayName: displayName, Hostname: nodeID + "-host", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE}
		},
	})
	gs, _ := server.NewGRPCServer(svc, guard, nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go gs.Serve(lis) //nolint:errcheck
	t.Cleanup(gs.Stop)
	return testWorker{addr: lis.Addr().String(), stop: gs.Stop}
}

// fakeClock is the master's clock; tests move it to age snapshots.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var localSnap = func() *pulsev1.NodeSnapshot {
	return &pulsev1.NodeSnapshot{NodeId: "master", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE}
}

func newAgg(t *testing.T, workers []config.Worker, token string, mod func(*Options)) *Aggregator {
	t.Helper()
	opts := Options{
		Local:         &pulsev1.NodeRef{NodeId: "master", Mode: pulsev1.AgentMode_AGENT_MODE_MASTER, DirectAddress: "master:7443"},
		LocalSnapshot: localSnap,
		Workers:       workers,
		Token:         token,
		Interval:      time.Second,
		StaleAfter:    6 * time.Second,
		OfflineAfter:  30 * time.Second,
	}
	if mod != nil {
		mod(&opts)
	}
	a := New(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	return a
}

func node(t *testing.T, a *Aggregator, id string) *pulsev1.NodeSnapshot {
	t.Helper()
	for _, n := range a.Snapshot() {
		if n.GetNodeId() == id {
			return n
		}
	}
	t.Fatalf("node %q missing from snapshot", id)
	return nil
}

// waitFor polls cond until it holds or timeout passes.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWorkerOnline(t *testing.T) {
	w := startWorker(t, "w1", "Worker One", clusterToken)
	clk := newClock()
	a := newAgg(t, []config.Worker{{NodeID: "w1", Address: w.addr}}, clusterToken, func(o *Options) { o.Now = clk.Now })

	waitFor(t, 5*time.Second, "w1 online", func() bool {
		return node(t, a, "w1").GetHostname() == "w1-host"
	})
	snaps := a.Snapshot()
	if len(snaps) != 2 || snaps[0].GetNodeId() != "master" || snaps[1].GetNodeId() != "w1" {
		t.Fatalf("order = %v", snaps)
	}
	n := snaps[1]
	if n.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_ONLINE || n.GetError() != "" {
		t.Fatalf("status = %v, error = %q", n.GetStatus(), n.GetError())
	}
	if !n.GetLastSeen().AsTime().Equal(clk.Now()) {
		t.Fatalf("last_seen = %v, want master receive time %v", n.GetLastSeen().AsTime(), clk.Now())
	}
	if n.GetDisplayName() != "Worker One" {
		t.Fatalf("display_name = %q, want the worker's own", n.GetDisplayName())
	}
}

func TestConfiguredDisplayNameWins(t *testing.T) {
	w := startWorker(t, "w1", "Worker One", clusterToken)
	a := newAgg(t, []config.Worker{{NodeID: "w1", DisplayName: "Rack A", Address: w.addr}}, clusterToken, nil)
	waitFor(t, 5*time.Second, "w1 online", func() bool { return node(t, a, "w1").GetHostname() != "" })
	if got := node(t, a, "w1").GetDisplayName(); got != "Rack A" {
		t.Fatalf("display_name = %q", got)
	}
}

func TestWorkerStopsGoesStaleThenOffline(t *testing.T) {
	w := startWorker(t, "w1", "", clusterToken)
	clk := newClock()
	a := newAgg(t, []config.Worker{{NodeID: "w1", Address: w.addr}}, clusterToken, func(o *Options) { o.Now = clk.Now })
	waitFor(t, 5*time.Second, "w1 online", func() bool { return node(t, a, "w1").GetHostname() != "" })
	seen := clk.Now()

	w.stop()
	waitFor(t, 5*time.Second, "disconnect error", func() bool {
		return strings.HasPrefix(node(t, a, "w1").GetError(), "unreachable: ")
	})

	clk.Advance(7 * time.Second)
	n := node(t, a, "w1")
	if n.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_STALE {
		t.Fatalf("after 7s: status = %v, want STALE", n.GetStatus())
	}
	if n.GetHostname() != "w1-host" || !n.GetLastSeen().AsTime().Equal(seen) {
		t.Fatalf("last snapshot not kept: %v", n)
	}

	clk.Advance(24 * time.Second)
	if got := node(t, a, "w1").GetStatus(); got != pulsev1.NodeStatus_NODE_STATUS_OFFLINE {
		t.Fatalf("after 31s: status = %v, want OFFLINE", got)
	}
}

// countingWatcher counts Reconnect calls on a real client.Watcher.
type countingWatcher struct {
	Watcher
	n *atomic.Int32
}

func (c countingWatcher) Reconnect() { c.n.Add(1); c.Watcher.Reconnect() }

func TestWrongClusterTokenKeepsRetrying(t *testing.T) {
	w := startWorker(t, "w1", "", clusterToken)
	var reconnects atomic.Int32
	a := newAgg(t, []config.Worker{{NodeID: "w1", Address: w.addr}}, "spk_wrong", func(o *Options) {
		o.AuthRetry = 50 * time.Millisecond
		o.NewWatcher = func(tg client.Target, iv time.Duration, ev chan<- any) (Watcher, error) {
			cw, err := client.NewWatcher(tg, iv, ev)
			return countingWatcher{Watcher: cw, n: &reconnects}, err
		}
	})

	waitFor(t, 5*time.Second, "token error", func() bool {
		return node(t, a, "w1").GetError() == "cluster token rejected"
	})
	n := node(t, a, "w1")
	if n.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_OFFLINE || n.GetLastSeen() != nil {
		t.Fatalf("placeholder = %v", n)
	}
	waitFor(t, 5*time.Second, "repeated reconnects", func() bool { return reconnects.Load() >= 3 })
	if got := node(t, a, "w1").GetError(); got != "cluster token rejected" {
		t.Fatalf("error after retries = %q", got)
	}
}

func TestNodeIDMismatchKeepsConfiguredID(t *testing.T) {
	w := startWorker(t, "imposter", "Imposter", clusterToken)
	a := newAgg(t, []config.Worker{{NodeID: "w1", Address: w.addr}}, clusterToken, nil)

	waitFor(t, 5*time.Second, "w1 data", func() bool { return node(t, a, "w1").GetHostname() == "imposter-host" })
	n := node(t, a, "w1")
	if !strings.Contains(n.GetError(), `reports node_id "imposter"`) {
		t.Fatalf("error = %q", n.GetError())
	}
	if n.GetDisplayName() != "w1" {
		t.Fatalf("display_name = %q; another node's name must not be shown as w1", n.GetDisplayName())
	}
	for _, s := range a.Snapshot() {
		if s.GetNodeId() == "imposter" {
			t.Fatal("reported node_id leaked into the snapshot")
		}
	}
}

func TestNeverReachedWorkerIsPlaceholder(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close() // nothing listens here any more

	a := newAgg(t, []config.Worker{{NodeID: "w1", DisplayName: "One", Address: addr}}, clusterToken, nil)
	n := node(t, a, "w1")
	if n.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_OFFLINE || n.GetDisplayName() != "One" || n.GetError() == "" {
		t.Fatalf("placeholder = %v", n)
	}
	waitFor(t, 5*time.Second, "unreachable error", func() bool {
		return strings.HasPrefix(node(t, a, "w1").GetError(), "unreachable: ")
	})
}

func TestNodesListsDirectAddresses(t *testing.T) {
	a := New(Options{
		Local:         &pulsev1.NodeRef{NodeId: "master", DirectAddress: "master:7443"},
		LocalSnapshot: localSnap,
		Workers: []config.Worker{
			{NodeID: "w1", DisplayName: "One", Address: "100.64.0.2:7443"},
			{NodeID: "w2", Address: "stb-3:7443"},
		},
	})
	refs := a.Nodes()
	if len(refs) != 3 || refs[0].GetNodeId() != "master" {
		t.Fatalf("refs = %v", refs)
	}
	want := map[string]string{"w1": "100.64.0.2:7443", "w2": "stb-3:7443"}
	for _, r := range refs[1:] {
		if r.GetDirectAddress() != want[r.GetNodeId()] || r.GetMode() != pulsev1.AgentMode_AGENT_MODE_WORKER {
			t.Fatalf("ref = %v", r)
		}
	}
	if refs[1].GetDisplayName() != "One" || refs[2].GetDisplayName() != "w2" {
		t.Fatalf("display names = %q, %q", refs[1].GetDisplayName(), refs[2].GetDisplayName())
	}
}

// hungListener accepts TCP connections and never answers, like a worker
// whose process is frozen.
func hungListener(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		lis.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	return lis.Addr().String()
}

func TestHungWorkerDoesNotDelayOthers(t *testing.T) {
	hung := hungListener(t)
	good := startWorker(t, "w2", "", clusterToken)
	a := newAgg(t, []config.Worker{
		{NodeID: "w1", Address: hung},
		{NodeID: "w2", Address: good.addr},
	}, clusterToken, nil)

	// The good worker's first snapshot is immediate; it must not wait for
	// the hung worker's 5s GetAgentInfo timeout.
	start := time.Now()
	waitFor(t, 2*time.Second, "w2 online", func() bool { return node(t, a, "w2").GetLastSeen() != nil })
	first := node(t, a, "w2").GetLastSeen().AsTime()
	// And it keeps updating every stream interval (1s).
	waitFor(t, 2500*time.Millisecond, "second w2 update", func() bool {
		return node(t, a, "w2").GetLastSeen().AsTime().After(first)
	})
	t.Logf("two w2 updates in %v", time.Since(start))

	n := node(t, a, "w1")
	if n.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_OFFLINE || n.GetLastSeen() != nil {
		t.Fatalf("hung worker = %v", n)
	}
	if got := node(t, a, "w2").GetStatus(); got != pulsev1.NodeStatus_NODE_STATUS_ONLINE {
		t.Fatalf("w2 status = %v", got)
	}
}

func TestSnapshotDoesNotMutateReceivedMessages(t *testing.T) {
	recv := &pulsev1.NodeSnapshot{NodeId: "other", DisplayName: "Other", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE}
	a := New(Options{LocalSnapshot: localSnap, Workers: []config.Worker{{NodeID: "w1", DisplayName: "One", Address: "x:1"}}, StaleAfter: time.Second, OfflineAfter: 2 * time.Second})
	a.handle(a.log, a.nodes[0], client.SnapshotEvent{Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{recv}}})
	a.handle(a.log, a.nodes[0], struct{ unknown int }{}) // unknown events are ignored
	out := a.Snapshot()[1]
	if out.GetNodeId() != "w1" || out.GetDisplayName() != "One" {
		t.Fatalf("out = %v", out)
	}
	if recv.GetNodeId() != "other" || recv.GetDisplayName() != "Other" || recv.GetLastSeen() != nil {
		t.Fatalf("received message was mutated: %v", recv)
	}
}
