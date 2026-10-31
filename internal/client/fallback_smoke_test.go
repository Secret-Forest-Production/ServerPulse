package client

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/server"
)

// fakeMaster is a Cluster that reports itself plus workers with direct
// addresses, the way the aggregator will.
type fakeMaster struct{}

func (fakeMaster) Nodes() []*pulsev1.NodeRef {
	return []*pulsev1.NodeRef{
		{NodeId: "stb-1", Mode: pulsev1.AgentMode_AGENT_MODE_MASTER},
		{NodeId: "stb-2", Mode: pulsev1.AgentMode_AGENT_MODE_WORKER, DirectAddress: "stb-2:7443"},
		{NodeId: "stb-3", Mode: pulsev1.AgentMode_AGENT_MODE_WORKER, DirectAddress: "stb-3:7443"},
	}
}

func (fakeMaster) Snapshot() []*pulsev1.NodeSnapshot {
	return []*pulsev1.NodeSnapshot{{NodeId: "stb-1"}, {NodeId: "stb-2"}, {NodeId: "stb-3"}}
}

// bufNet maps addresses to in-memory agents that can be stopped and
// started again, so a watcher's dialer reaches whatever runs there now.
type bufNet struct {
	t     *testing.T
	mu    sync.Mutex
	lis   map[string]*bufconn.Listener
	srv   map[string]*grpc.Server
	conns []*grpc.ClientConn
}

func newBufNet(t *testing.T) *bufNet {
	n := &bufNet{t: t, lis: map[string]*bufconn.Listener{}, srv: map[string]*grpc.Server{}}
	t.Cleanup(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, c := range n.conns {
			c.Close()
		}
		for _, s := range n.srv {
			s.Stop()
		}
	})
	return n
}

func (n *bufNet) start(addr, nodeID string, cluster server.Cluster) {
	v, err := auth.NewVerifier([]auth.TokenConfig{{Name: "t", SHA256: auth.Hash(goodToken), Scope: "read"}}, "")
	if err != nil {
		n.t.Fatal(err)
	}
	guard := auth.NewGuard(v, nil)
	guard.AllowPeer = func(net.Addr) bool { return true }
	gs, _ := server.NewGRPCServer(server.New(server.Options{NodeID: nodeID, StreamInterval: 30 * time.Millisecond}, cluster), guard, nil)
	lis := bufconn.Listen(1 << 20)
	go gs.Serve(lis) //nolint:errcheck
	n.mu.Lock()
	n.lis[addr], n.srv[addr] = lis, gs
	n.mu.Unlock()
}

func (n *bufNet) stop(addr string) {
	n.mu.Lock()
	gs := n.srv[addr]
	delete(n.srv, addr)
	n.mu.Unlock()
	gs.Stop()
}

// watcher builds a real Watcher whose connection dials into the bufNet.
func (n *bufNet) watcher(t Target, events chan<- any) (Runner, error) {
	conn, err := grpc.NewClient("passthrough:///"+t.Address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.BearerToken(t.Token)),
		// gRPC's own redial backoff starts at 1s; keep it short so the
		// restarted master is picked up within the test timeout.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 10 * time.Millisecond, Multiplier: 1.2, MaxDelay: 50 * time.Millisecond},
			MinConnectTimeout: 200 * time.Millisecond,
		}),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			n.mu.Lock()
			lis := n.lis[t.Address]
			n.mu.Unlock()
			if lis == nil {
				return nil, net.ErrClosed
			}
			return lis.DialContext(ctx)
		}),
	)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.conns = append(n.conns, conn)
	n.mu.Unlock()
	return &Watcher{
		target:    t,
		events:    events,
		reconnect: make(chan struct{}, 1),
		client:    pulsev1.NewPulseServiceClient(conn),
		backoff:   func(int) time.Duration { return 20 * time.Millisecond },
		now:       time.Now,
	}, nil
}

// TestFallbackSmoke runs the whole flow against real servers: master up,
// master stopped → direct mode after After, master back → via master.
func TestFallbackSmoke(t *testing.T) {
	bn := newBufNet(t)
	bn.start("stb-1:7443", "stb-1", fakeMaster{})
	for _, id := range []string{"stb-2", "stb-3"} {
		bn.start(id+":7443", id, server.LocalCluster{
			Ref:   &pulsev1.NodeRef{NodeId: id},
			Local: func() *pulsev1.NodeSnapshot { return &pulsev1.NodeSnapshot{NodeId: id} },
		})
	}

	home := Target{Name: "home", Address: "stb-1:7443", Token: goodToken}
	var persisted []NodesEvent
	var mu sync.Mutex
	f := NewFallback(FallbackOptions{
		Enabled:          true,
		After:            300 * time.Millisecond,
		RecoverSnapshots: 2,
		Endpoints:        []FallbackEndpoint{{Target: home}}, // empty cache: learned from ListNodes
		OnNodes:          func(ev NodesEvent) { mu.Lock(); persisted = append(persisted, ev); mu.Unlock() },
		NewWatcher:       bn.watcher,
	})
	master, _ := bn.watcher(home, f.In())
	out := make(chan any, 256)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx, out)
	go master.Run(ctx)

	isSnapFrom := func(ep string) func(any) bool {
		return func(e any) bool { s, ok := e.(SnapshotEvent); return ok && s.Endpoint == ep }
	}
	isFallback := func(active bool) func(any) bool {
		return func(e any) bool { fe, ok := e.(FallbackEvent); return ok && fe.Active == active }
	}

	// 1. Master up: directory learned, data via master.
	next(t, out, isSnapFrom("home"))
	mu.Lock()
	if len(persisted) == 0 || len(persisted[0].Nodes) != 3 {
		t.Fatalf("directory not learned: %+v", persisted)
	}
	mu.Unlock()

	// 2. Master stops: direct mode after After.
	stopped := time.Now()
	bn.stop("stb-1:7443")
	fe := next(t, out, isFallback(true)).(FallbackEvent)
	if d := time.Since(stopped); d < 300*time.Millisecond {
		t.Fatalf("entered direct after %v, before After", d)
	}
	if len(fe.Nodes) != 2 {
		t.Fatalf("direct nodes = %v", fe.Nodes)
	}
	next(t, out, isSnapFrom("home→stb-2"))
	next(t, out, isSnapFrom("home→stb-3"))

	// 3. Master back: returns via master, direct streams stop.
	bn.start("stb-1:7443", "stb-1", fakeMaster{})
	next(t, out, isFallback(false))
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case ev := <-out:
			if s, ok := ev.(SnapshotEvent); ok && s.Endpoint != "home" {
				t.Fatalf("direct data after recovery from %s", s.Endpoint)
			}
			continue
		case <-deadline:
		}
		break
	}
}
