package client

import (
	"context"
	"slices"
	"strings"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// Master fallback (PRD §6.3, CLI-12), one state machine per endpoint:
//
//	VIA_MASTER ──(not Connected for > After, has workers, not auth failure)──▶ DIRECT
//	DIRECT ──(RecoverSnapshots consecutive snapshots from the master)──▶ VIA_MASTER
//
// In DIRECT the master watcher keeps retrying in the background while one
// direct watcher per worker streams straight to it.

// Worker is a node the CLI can reach directly when its master is down.
type Worker struct {
	NodeID  string
	Address string
}

// FallbackEvent reports that an endpoint entered (Active) or left direct
// mode. Nodes lists the worker node IDs streamed directly.
type FallbackEvent struct {
	Endpoint string
	Active   bool
	Nodes    []string
}

// directSep joins an endpoint and a worker into a direct watcher's name,
// e.g. "home→stb-2", so its events never collide with a real endpoint.
const directSep = "→"

// DirectName is the endpoint name used by the direct watcher for nodeID.
func DirectName(endpoint, nodeID string) string { return endpoint + directSep + nodeID }

// ParseDirectName splits a direct watcher name back into its parts.
func ParseDirectName(name string) (endpoint, nodeID string, ok bool) {
	endpoint, nodeID, ok = strings.Cut(name, directSep)
	return endpoint, nodeID, ok && endpoint != "" && nodeID != ""
}

// ResolveWorkers picks the workers to stream directly: the config's manual
// list wins over the cached directory (PRD §9.2). The master itself and
// nodes without an address are skipped.
func ResolveWorkers(override, cached []Worker, masterID string) []Worker {
	src := cached
	if len(override) > 0 {
		src = override
	}
	var out []Worker
	for _, w := range src {
		if w.Address == "" || w.NodeID == "" || (masterID != "" && w.NodeID == masterID) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// WorkersFromRefs converts a ListNodes answer into Workers.
func WorkersFromRefs(refs []*pulsev1.NodeRef) []Worker {
	out := make([]Worker, 0, len(refs))
	for _, r := range refs {
		out = append(out, Worker{NodeID: r.GetNodeId(), Address: r.GetDirectAddress()})
	}
	return out
}

// Runner is what the controller needs from a watcher; *Watcher satisfies it.
type Runner interface {
	Run(ctx context.Context)
	Reconnect()
}

// FallbackEndpoint is one configured endpoint the controller supervises.
type FallbackEndpoint struct {
	Target       Target
	Override     []Worker // config `fallback:` list; wins over the cache
	Cached       []Worker // directory seeded from the on-disk cache
	CachedMaster string   // master node_id from the cache
}

type FallbackOptions struct {
	Enabled          bool
	After            time.Duration // default 10s
	RecoverSnapshots int           // default 2
	Interval         time.Duration // stream interval for direct watchers
	Endpoints        []FallbackEndpoint

	// OnNodes is called (on the controller goroutine) for each NodesEvent
	// from a configured endpoint, so the caller can persist the directory.
	OnNodes func(NodesEvent)

	// Test hooks.
	Now        func() time.Time
	NewWatcher func(t Target, events chan<- any) (Runner, error)
}

type fbEndpoint struct {
	FallbackEndpoint
	connected  bool
	authFailed bool
	downSince  time.Time

	direct   bool
	recover  int // consecutive master snapshots seen while direct
	cancel   context.CancelFunc
	watchers []Runner
	names    []string // direct watcher endpoint names
	nodes    []string // worker node IDs
}

// Fallback sits between the watchers and the TUI: every watcher writes to
// In(), the controller forwards events to out unchanged and adds
// FallbackEvents. Events from direct watchers that were already stopped are
// dropped, so a late snapshot cannot re-mark a node as direct after the
// switch back to the master.
type Fallback struct {
	opts      FallbackOptions
	in        chan any
	reconnect chan struct{}
	eps       map[string]*fbEndpoint
	direct    map[string]*fbEndpoint // active direct watcher name → endpoint

	ctx context.Context
	out chan<- any
}

func NewFallback(opts FallbackOptions) *Fallback {
	if opts.After <= 0 {
		opts.After = 10 * time.Second
	}
	if opts.RecoverSnapshots <= 0 {
		opts.RecoverSnapshots = 2
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.NewWatcher == nil {
		interval := opts.Interval
		opts.NewWatcher = func(t Target, events chan<- any) (Runner, error) {
			return NewWatcher(t, interval, events)
		}
	}
	f := &Fallback{
		opts:      opts,
		in:        make(chan any, 64),
		reconnect: make(chan struct{}, 1),
		eps:       map[string]*fbEndpoint{},
		direct:    map[string]*fbEndpoint{},
	}
	now := opts.Now()
	for _, ep := range opts.Endpoints {
		// Not connected yet counts as down from the start, so a master that
		// is already dead when the dashboard opens still falls back.
		f.eps[ep.Target.Name] = &fbEndpoint{FallbackEndpoint: ep, downSince: now}
	}
	return f
}

// In is the channel every watcher (master or direct) should write to.
func (f *Fallback) In() chan<- any { return f.in }

// Reconnect asks every running direct watcher to retry now (the R key).
func (f *Fallback) Reconnect() {
	select {
	case f.reconnect <- struct{}{}:
	default:
	}
}

// tickEvery is how often the trigger is checked; small enough that DIRECT
// starts close to After without busy-looping.
func (f *Fallback) tickEvery() time.Duration {
	return max(min(f.opts.After/5, time.Second), 10*time.Millisecond)
}

// Run forwards events to out until ctx is cancelled.
func (f *Fallback) Run(ctx context.Context, out chan<- any) {
	f.ctx, f.out = ctx, out
	t := time.NewTicker(f.tickEvery())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, ep := range f.eps {
				f.stopDirect(ep)
			}
			return
		case ev := <-f.in:
			f.handle(ev)
		case <-t.C:
			f.tick()
		case <-f.reconnect:
			for _, ep := range f.eps {
				for _, w := range ep.watchers {
					w.Reconnect()
				}
			}
		}
	}
}

func (f *Fallback) emit(ev any) {
	select {
	case f.out <- ev:
	case <-f.ctx.Done():
	}
}

func endpointOf(ev any) string {
	switch ev := ev.(type) {
	case StateEvent:
		return ev.Endpoint
	case SnapshotEvent:
		return ev.Endpoint
	case NodesEvent:
		return ev.Endpoint
	case FallbackEvent:
		return ev.Endpoint
	}
	return ""
}

func (f *Fallback) handle(ev any) {
	name := endpointOf(ev)
	ep, isMaster := f.eps[name]
	if !isMaster {
		if _, _, isDirect := ParseDirectName(name); isDirect {
			if _, active := f.direct[name]; !active {
				return // late event from a stopped direct watcher
			}
		}
		f.emit(ev)
		return
	}

	switch ev := ev.(type) {
	case StateEvent:
		switch ev.State {
		case StateConnected:
			ep.connected, ep.authFailed = true, false
		case StateAuthFailed:
			// A config problem, not an outage: never a reason to go direct.
			ep.connected, ep.authFailed = false, true
			ep.recover = 0
		default:
			if ep.connected || ep.authFailed {
				ep.downSince = f.opts.Now()
			}
			ep.connected, ep.authFailed = false, false
			ep.recover = 0
		}
	case SnapshotEvent:
		if ep.direct {
			ep.recover++
		}
	case NodesEvent:
		ep.Cached = WorkersFromRefs(ev.Nodes)
		ep.CachedMaster = ev.MasterNodeID
		if f.opts.OnNodes != nil {
			f.opts.OnNodes(ev)
		}
	}
	f.emit(ev)

	// Leave direct mode only after the forwarded snapshot, so the master's
	// data is already on screen when the direct streams close.
	if ep.direct && ep.recover >= f.opts.RecoverSnapshots {
		f.stopDirect(ep)
		f.emit(FallbackEvent{Endpoint: name, Active: false})
	}
}

func (f *Fallback) tick() {
	if !f.opts.Enabled {
		return
	}
	now := f.opts.Now()
	for _, ep := range f.eps {
		if ep.direct || ep.connected || ep.authFailed || now.Sub(ep.downSince) <= f.opts.After {
			continue
		}
		f.startDirect(ep)
	}
}

func (f *Fallback) startDirect(ep *fbEndpoint) {
	workers := ResolveWorkers(ep.Override, ep.Cached, ep.CachedMaster)
	if len(workers) == 0 {
		return // a VPS or a master we have never seen: nothing to fall back to
	}
	ctx, cancel := context.WithCancel(f.ctx)
	ep.direct, ep.recover, ep.cancel = true, 0, cancel
	for _, wk := range workers {
		t := ep.Target
		t.Name = DirectName(ep.Target.Name, wk.NodeID)
		t.Address = wk.Address
		w, err := f.opts.NewWatcher(t, f.in)
		if err != nil {
			continue
		}
		ep.watchers = append(ep.watchers, w)
		ep.names = append(ep.names, t.Name)
		ep.nodes = append(ep.nodes, wk.NodeID)
		f.direct[t.Name] = ep
		go w.Run(ctx)
	}
	f.emit(FallbackEvent{Endpoint: ep.Target.Name, Active: true, Nodes: slices.Clone(ep.nodes)})
}

func (f *Fallback) stopDirect(ep *fbEndpoint) {
	if ep.cancel != nil {
		ep.cancel()
	}
	for _, n := range ep.names {
		delete(f.direct, n)
	}
	ep.direct, ep.recover, ep.cancel = false, 0, nil
	ep.watchers, ep.names, ep.nodes = nil, nil, nil
}
