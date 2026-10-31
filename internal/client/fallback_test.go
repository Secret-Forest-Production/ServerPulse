package client

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// fakeRunner records whether it is running and how often it was asked to
// reconnect.
type fakeRunner struct {
	target     Target
	mu         sync.Mutex
	running    bool
	reconnects int
}

func (r *fakeRunner) Run(ctx context.Context) {
	r.mu.Lock()
	r.running = true
	r.mu.Unlock()
	<-ctx.Done()
	r.mu.Lock()
	r.running = false
	r.mu.Unlock()
}

func (r *fakeRunner) Reconnect() {
	r.mu.Lock()
	r.reconnects++
	r.mu.Unlock()
}

type fbHarness struct {
	*testing.T
	f       *Fallback
	now     time.Time
	out     chan any
	started []*fakeRunner
}

// newFallbackHarness drives the controller synchronously (handle/tick)
// with a fake clock and fake watchers, so no test sleeps for After.
func newFallbackHarness(t *testing.T, opts FallbackOptions) *fbHarness {
	t.Helper()
	h := &fbHarness{T: t, now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), out: make(chan any, 256)}
	opts.Now = func() time.Time { return h.now }
	opts.NewWatcher = func(tg Target, _ chan<- any) (Runner, error) {
		r := &fakeRunner{target: tg}
		h.started = append(h.started, r)
		return r, nil
	}
	if opts.After == 0 {
		opts.After = 10 * time.Second
	}
	h.f = NewFallback(opts)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.f.ctx, h.f.out = ctx, h.out
	return h
}

func (h *fbHarness) state(ep string, s State) { h.f.handle(StateEvent{Endpoint: ep, State: s}) }
func (h *fbHarness) snapshot(ep string) {
	h.f.handle(SnapshotEvent{Endpoint: ep, Snapshot: &pulsev1.ClusterSnapshot{}, ReceivedAt: h.now})
}
func (h *fbHarness) advance(d time.Duration) { h.now = h.now.Add(d); h.f.tick() }

func (h *fbHarness) direct(ep string) bool { return h.f.eps[ep].direct }

// fallbackEvents drains out and returns only the FallbackEvents.
func (h *fbHarness) fallbackEvents() []FallbackEvent {
	var got []FallbackEvent
	for {
		select {
		case ev := <-h.out:
			if fe, ok := ev.(FallbackEvent); ok {
				got = append(got, fe)
			}
		default:
			return got
		}
	}
}

var homeWithCache = FallbackEndpoint{
	Target:       Target{Name: "home", Address: "stb-1:7443", Token: "spk_x"},
	CachedMaster: "stb-1",
	Cached: []Worker{
		{NodeID: "stb-1", Address: "stb-1:7443"}, // the master itself: skipped
		{NodeID: "stb-2", Address: "stb-2:7443"},
		{NodeID: "stb-3", Address: "stb-3:7443"},
	},
}

func TestFallbackEntersDirectAfterDelay(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.state("home", StateConnected)
	h.snapshot("home")
	h.advance(time.Minute) // healthy for a long time: nothing happens
	h.state("home", StateReconnecting)

	h.advance(9 * time.Second)
	if h.direct("home") {
		t.Fatal("entered direct before After")
	}
	h.advance(2 * time.Second)
	if !h.direct("home") {
		t.Fatal("should be direct after After")
	}
	evs := h.fallbackEvents()
	if len(evs) != 1 || !evs[0].Active || !slices.Equal(evs[0].Nodes, []string{"stb-2", "stb-3"}) {
		t.Fatalf("fallback events = %+v", evs)
	}
	if len(h.started) != 2 {
		t.Fatalf("started %d watchers, want 2 (master excluded)", len(h.started))
	}
	tg := h.started[0].target
	if tg.Name != "home→stb-2" || tg.Address != "stb-2:7443" || tg.Token != "spk_x" {
		t.Fatalf("direct target = %+v", tg)
	}

	// Further ticks do not start more watchers.
	h.advance(time.Minute)
	if len(h.started) != 2 {
		t.Fatal("ticks while direct must not start more watchers")
	}
}

func TestFallbackNeverOnAuthFailure(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.state("home", StateConnecting)
	h.state("home", StateAuthFailed)
	h.advance(time.Hour)
	if h.direct("home") || len(h.started) != 0 {
		t.Fatal("UNAUTHENTICATED must never trigger fallback")
	}

	// After R the clock restarts: an unreachable master falls back only
	// After from the reconnect, not from the auth failure.
	h.state("home", StateConnecting)
	h.advance(5 * time.Second)
	if h.direct("home") {
		t.Fatal("clock should restart after the auth failure")
	}
	h.advance(6 * time.Second)
	if !h.direct("home") {
		t.Fatal("unreachable after reconnect should fall back")
	}
}

func TestFallbackOverrideBeatsCache(t *testing.T) {
	ep := homeWithCache
	ep.Override = []Worker{{NodeID: "stb-9", Address: "10.0.0.9:7443"}}
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{ep}})
	h.advance(11 * time.Second) // never connected since startup
	if len(h.started) != 1 || h.started[0].target.Address != "10.0.0.9:7443" || h.started[0].target.Name != "home→stb-9" {
		t.Fatalf("started = %+v, want only the config override", h.started)
	}
}

func TestFallbackNeedsWorkers(t *testing.T) {
	vps := FallbackEndpoint{Target: Target{Name: "vps"}}
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{vps}})
	h.advance(time.Minute)
	if h.direct("vps") || len(h.fallbackEvents()) != 0 {
		t.Fatal("an endpoint without workers has nothing to fall back to")
	}

	// A VPS's ListNodes lists only itself: still nothing.
	h.f.handle(NodesEvent{Endpoint: "vps", MasterNodeID: "vps", Nodes: []*pulsev1.NodeRef{{NodeId: "vps", DirectAddress: "vps:7443"}}})
	h.advance(time.Minute)
	if h.direct("vps") {
		t.Fatal("the master's own node is not a worker")
	}
}

func TestFallbackLearnsDirectoryFromNodesEvent(t *testing.T) {
	var persisted []NodesEvent
	h := newFallbackHarness(t, FallbackOptions{
		Enabled:   true,
		Endpoints: []FallbackEndpoint{{Target: Target{Name: "home"}}},
		OnNodes:   func(ev NodesEvent) { persisted = append(persisted, ev) },
	})
	h.f.handle(NodesEvent{Endpoint: "home", MasterNodeID: "stb-1", Nodes: []*pulsev1.NodeRef{
		{NodeId: "stb-1"}, {NodeId: "stb-2", DirectAddress: "stb-2:7443"},
	}})
	if len(persisted) != 1 {
		t.Fatal("NodesEvent should be handed to OnNodes")
	}
	h.state("home", StateConnected)
	h.state("home", StateReconnecting)
	h.advance(11 * time.Second)
	if len(h.started) != 1 || h.started[0].target.Name != "home→stb-2" {
		t.Fatalf("started = %+v", h.started)
	}
}

func TestFallbackRecoversAfterConsecutiveSnapshots(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, RecoverSnapshots: 2, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.advance(11 * time.Second)
	if !h.direct("home") {
		t.Fatal("should be direct")
	}
	h.fallbackEvents()

	// Flapping master: one snapshot then a disconnect does not count.
	h.state("home", StateConnecting)
	h.state("home", StateConnected)
	h.snapshot("home")
	h.state("home", StateReconnecting)
	h.state("home", StateConnected)
	h.snapshot("home")
	if !h.direct("home") {
		t.Fatal("a single snapshot before a disconnect must not end direct mode")
	}
	h.snapshot("home") // second consecutive one
	if h.direct("home") {
		t.Fatal("should be back via master after 2 consecutive snapshots")
	}
	evs := h.fallbackEvents()
	if len(evs) != 1 || evs[0].Active {
		t.Fatalf("fallback events = %+v", evs)
	}

	// Direct watchers are cancelled; their late events are dropped.
	waitFor(t, func() bool {
		for _, r := range h.started {
			r.mu.Lock()
			running := r.running
			r.mu.Unlock()
			if running {
				return false
			}
		}
		return true
	})
	for len(h.out) > 0 {
		<-h.out
	}
	h.f.handle(SnapshotEvent{Endpoint: "home→stb-2", Snapshot: &pulsev1.ClusterSnapshot{}})
	if len(h.out) != 0 {
		t.Fatal("event from a stopped direct watcher should be dropped")
	}
}

func TestFallbackForwardsEverything(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.state("home", StateConnected)
	h.state("vps", StateConnected) // not supervised: forwarded as-is
	h.state("home", StateReconnecting)
	h.advance(11 * time.Second) // adds a FallbackEvent for home
	h.f.handle(SnapshotEvent{Endpoint: "home→stb-2"})
	var names []string
	for len(h.out) > 0 {
		names = append(names, endpointOf(<-h.out))
	}
	if !slices.Equal(names, []string{"home", "vps", "home", "home", "home→stb-2"}) {
		t.Fatalf("forwarded = %v", names)
	}
}

func TestFallbackDisabled(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: false, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.state("home", StateReconnecting)
	h.advance(time.Hour)
	if h.direct("home") || len(h.started) != 0 {
		t.Fatal("fallback.enabled: false must disable direct mode")
	}
}

func TestFallbackReconnectReachesDirectWatchers(t *testing.T) {
	h := newFallbackHarness(t, FallbackOptions{Enabled: true, Endpoints: []FallbackEndpoint{homeWithCache}})
	h.advance(11 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.f.Run(ctx, h.out)
	h.f.Reconnect()
	waitFor(t, func() bool {
		for _, r := range h.started {
			r.mu.Lock()
			n := r.reconnects
			r.mu.Unlock()
			if n == 0 {
				return false
			}
		}
		return true
	})
}

func TestDirectName(t *testing.T) {
	ep, node, ok := ParseDirectName(DirectName("home", "stb-2"))
	if !ok || ep != "home" || node != "stb-2" {
		t.Fatalf("parse = %q %q %v", ep, node, ok)
	}
	if _, _, ok := ParseDirectName("home"); ok {
		t.Fatal("a plain endpoint is not a direct name")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
