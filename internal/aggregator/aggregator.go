// Package aggregator is the master's view of the cluster (AGT-05, AGT-06):
// it keeps one WatchCluster stream open to every configured worker and
// merges their latest snapshots with the local node's.
package aggregator

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

// defaultAuthRetry is how often a worker that rejected the cluster token is
// retried. client.Watcher waits for an explicit Reconnect after
// UNAUTHENTICATED (right for an interactive CLI), but a daemon has nobody to
// press a key, and the worker's config may be fixed at any time.
const defaultAuthRetry = time.Minute

// Watcher is the part of client.Watcher the aggregator uses, so tests can
// wrap or replace it.
type Watcher interface {
	Run(ctx context.Context)
	Reconnect()
}

// NewWatcherFunc builds the stream to one worker. Events must be sent to
// events, using the client package's event types.
type NewWatcherFunc func(t client.Target, interval time.Duration, events chan<- any) (Watcher, error)

// Options configures an Aggregator.
type Options struct {
	// Local is the master's own node; LocalSnapshot is its collector.
	Local         *pulsev1.NodeRef
	LocalSnapshot func() *pulsev1.NodeSnapshot

	Workers []config.Worker
	// Token is the plaintext cluster token (cluster_client.token).
	Token string

	Interval     time.Duration
	StaleAfter   time.Duration
	OfflineAfter time.Duration

	Log *slog.Logger

	// State persists the latest worker snapshots (storage category
	// "state"); nil disables it.
	State StateStore

	// Test hooks; nil means the production default.
	NewWatcher NewWatcherFunc
	Now        func() time.Time
	AuthRetry  time.Duration
	Dial       DialFunc
	SaveEvery  time.Duration
}

// Aggregator implements server.Cluster for a master.
type Aggregator struct {
	opts Options
	log  *slog.Logger

	mu    sync.Mutex
	nodes []*worker // config order
}

// worker is the latest known state of one configured worker. Guarded by
// Aggregator.mu.
type worker struct {
	cfg config.Worker

	snap       *pulsev1.NodeSnapshot // as received; never mutated
	receivedAt time.Time             // master clock, not the worker's (§7)
	restored   bool                  // snap came from the state file, not the worker
	connected  bool
	lastErr    string // short reason while disconnected
	reportedID string // node_id the worker claims, when it differs from cfg

	rpc       pulsev1.PulseServiceClient // proxy client, opened by Route
	rpcCloser io.Closer
}

// New fills in defaults. Workers and addresses are assumed to have passed
// config.Validate already.
func New(opts Options) *Aggregator {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AuthRetry <= 0 {
		opts.AuthRetry = defaultAuthRetry
	}
	if opts.Dial == nil {
		opts.Dial = defaultDial
	}
	if opts.NewWatcher == nil {
		opts.NewWatcher = func(t client.Target, interval time.Duration, events chan<- any) (Watcher, error) {
			return client.NewWatcher(t, interval, events)
		}
	}
	if opts.SaveEvery <= 0 {
		opts.SaveEvery = defaultSaveEvery
	}
	a := &Aggregator{opts: opts, log: opts.Log}
	for _, w := range opts.Workers {
		a.nodes = append(a.nodes, &worker{cfg: w, lastErr: "not reached yet"})
	}
	a.restore()
	return a
}

// Run streams from every worker until ctx is cancelled. Each worker has its
// own watcher and event loop, so a hung worker cannot delay the others
// (NFR-09).
func (a *Aggregator) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, w := range a.nodes {
		wg.Go(func() { a.runWorker(ctx, w) })
	}
	if a.opts.State != nil {
		wg.Go(func() { a.saveLoop(ctx) })
	}
	wg.Wait()
	a.closeRoutes()
}

func (a *Aggregator) runWorker(ctx context.Context, w *worker) {
	log := a.log.With("worker", w.cfg.NodeID, "address", w.cfg.Address)
	// Unbuffered is fine: the loop below only takes a short lock per event.
	events := make(chan any)
	wt, err := a.opts.NewWatcher(client.Target{Name: w.cfg.NodeID, Address: w.cfg.Address, Token: a.opts.Token}, a.opts.Interval, events)
	if err != nil {
		// Only an unparsable address gets here, which config validation
		// already rejects; report it on the node instead of crashing.
		log.Error("cannot create worker client", "err", err)
		a.update(w, func() { w.lastErr = "client setup failed: " + err.Error() })
		return
	}
	go wt.Run(ctx)

	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry:
			retry = nil
			log.Info("retrying worker after cluster token rejection")
			wt.Reconnect()
		case ev := <-events:
			if a.handle(log, w, ev) {
				retry = time.After(a.opts.AuthRetry)
			}
		}
	}
}

// handle applies one watcher event and reports whether the worker just
// entered AuthFailed.
func (a *Aggregator) handle(log *slog.Logger, w *worker, ev any) (authFailed bool) {
	switch ev := ev.(type) {
	case client.SnapshotEvent:
		now := a.opts.Now()
		snap, reported := pick(ev.Snapshot, w.cfg.NodeID)
		if snap == nil {
			return false
		}
		a.update(w, func() {
			if reported != w.reportedID && reported != "" {
				log.Warn("worker reports a different node_id than configured; check workers[].node_id",
					"configured", w.cfg.NodeID, "reported", reported)
			}
			w.reportedID = reported
			w.snap = snap
			w.receivedAt = now
			w.restored = false
		})
	case client.StateEvent:
		switch ev.State {
		case client.StateConnected:
			a.update(w, func() {
				if !w.connected {
					log.Info("worker connected")
				}
				w.connected = true
				w.lastErr = ""
			})
		case client.StateReconnecting, client.StateAuthFailed:
			if ev.Err == nil {
				// The "attempt N starting" event; the error was already
				// recorded by the preceding failure event.
				return false
			}
			reason := describe(ev.Err)
			a.update(w, func() {
				if reason != w.lastErr {
					log.Warn("worker unreachable", "err", reason)
				}
				w.connected = false
				w.lastErr = reason
			})
			return ev.State == client.StateAuthFailed
		}
	default:
		// Unknown event types (e.g. ones added to the watcher later) are
		// ignored on purpose.
	}
	return false
}

func (a *Aggregator) update(w *worker, f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f()
}

// pick returns the node in a worker's cluster snapshot that belongs to the
// configured node_id. A worker normally reports exactly one node; if none
// matches, its first node is used and its own node_id returned so the
// mismatch can be surfaced.
func pick(cs *pulsev1.ClusterSnapshot, nodeID string) (snap *pulsev1.NodeSnapshot, reportedID string) {
	nodes := cs.GetNodes()
	for _, n := range nodes {
		if n.GetNodeId() == nodeID {
			return n, ""
		}
	}
	if len(nodes) == 0 {
		return nil, ""
	}
	return nodes[0], nodes[0].GetNodeId()
}

// describe shortens a watcher error for NodeSnapshot.error.
func describe(err error) string {
	switch status.Code(err) {
	case codes.Unauthenticated:
		return "cluster token rejected"
	case codes.PermissionDenied:
		return "rejected by worker: " + status.Convert(err).Message()
	}
	return "unreachable: " + strings.TrimPrefix(client.Describe(err), "unreachable: ")
}

// Nodes lists the master and every configured worker, with the worker
// addresses the CLI falls back to when the master is down (AGT-15).
func (a *Aggregator) Nodes() []*pulsev1.NodeRef {
	refs := []*pulsev1.NodeRef{a.opts.Local}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.nodes {
		refs = append(refs, &pulsev1.NodeRef{
			NodeId:        w.cfg.NodeID,
			DisplayName:   w.displayName(),
			Mode:          pulsev1.AgentMode_AGENT_MODE_WORKER,
			DirectAddress: w.cfg.Address,
		})
	}
	return refs
}

// Snapshot returns the local node first, then each worker in config order.
// Every returned worker message is a fresh copy: received snapshots may
// still be referenced by other goroutines.
func (a *Aggregator) Snapshot() []*pulsev1.NodeSnapshot {
	out := []*pulsev1.NodeSnapshot{a.opts.LocalSnapshot()}
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.nodes {
		out = append(out, a.workerSnapshot(w, now))
	}
	return out
}

func (a *Aggregator) workerSnapshot(w *worker, now time.Time) *pulsev1.NodeSnapshot {
	var errs []string
	if !w.connected && w.lastErr != "" {
		errs = append(errs, w.lastErr)
	}
	if w.reportedID != "" {
		errs = append(errs, fmt.Sprintf("worker at %s reports node_id %q, but %q is configured", w.cfg.Address, w.reportedID, w.cfg.NodeID))
	}

	if w.snap == nil {
		return &pulsev1.NodeSnapshot{
			NodeId:      w.cfg.NodeID,
			DisplayName: w.displayName(),
			Status:      pulsev1.NodeStatus_NODE_STATUS_OFFLINE,
			Error:       strings.Join(errs, "; "),
		}
	}

	s := proto.Clone(w.snap).(*pulsev1.NodeSnapshot)
	s.NodeId = w.cfg.NodeID
	s.DisplayName = w.displayName()
	s.Status = a.status(now.Sub(w.receivedAt))
	if w.restored {
		// Saved before the master restarted. The STBs have no RTC, so the
		// saved time cannot be trusted to compute an age after a reboot.
		s.Status = pulsev1.NodeStatus_NODE_STATUS_OFFLINE
	}
	s.LastSeen = timestamppb.New(w.receivedAt)
	s.Error = strings.Join(errs, "; ")
	return s
}

// status maps the age of the last update, measured on the master's clock,
// to a health state (PRD §7).
func (a *Aggregator) status(age time.Duration) pulsev1.NodeStatus {
	switch {
	case age <= a.opts.StaleAfter:
		return pulsev1.NodeStatus_NODE_STATUS_ONLINE
	case age <= a.opts.OfflineAfter:
		return pulsev1.NodeStatus_NODE_STATUS_STALE
	default:
		return pulsev1.NodeStatus_NODE_STATUS_OFFLINE
	}
}

// displayName prefers the configured name, then the worker's own.
func (w *worker) displayName() string {
	if w.cfg.DisplayName != "" {
		return w.cfg.DisplayName
	}
	if n := w.snap.GetDisplayName(); n != "" && w.reportedID == "" {
		return n
	}
	return w.cfg.NodeID
}
