package aggregator

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// StateStore is the storage the aggregator keeps its worker snapshots in
// (storage.Store), so a restarted master shows every worker's last known
// state right away instead of an empty row (PRD §4.E.1, category "state").
type StateStore interface {
	ReadState(name string) ([]byte, error)
	WriteState(name string, data []byte)
}

const stateFile = "workers.pb"

// defaultSaveEvery keeps the state category within the write budget
// (NFR-13: <= 5 MB/day with audit): a few KB per save, 96 saves a day,
// plus one on shutdown. The data is only a starting point after a
// restart, so minutes of staleness do not matter.
const defaultSaveEvery = 15 * time.Minute

// restore seeds workers with their saved snapshots. They are reported
// OFFLINE until the worker answers.
func (a *Aggregator) restore() {
	if a.opts.State == nil {
		return
	}
	data, err := a.opts.State.ReadState(stateFile)
	if err != nil || len(data) == 0 {
		return
	}
	var saved pulsev1.ClusterSnapshot
	if err := proto.Unmarshal(data, &saved); err != nil {
		a.log.Warn("ignoring unreadable worker state", "file", stateFile, "err", err)
		return
	}
	restored := 0
	for _, n := range saved.GetNodes() {
		for _, w := range a.nodes {
			if w.cfg.NodeID == n.GetNodeId() {
				w.snap, w.restored = n, true
				w.receivedAt = n.GetLastSeen().AsTime()
				restored++
			}
		}
	}
	if restored > 0 {
		a.log.Info("restored last known worker state", "workers", restored)
	}
}

func (a *Aggregator) saveLoop(ctx context.Context) {
	t := time.NewTicker(a.opts.SaveEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			a.save()
			return
		case <-t.C:
			a.save()
		}
	}
}

// save writes the latest snapshot of every worker that has one, with
// LastSeen set to when the master received it.
func (a *Aggregator) save() {
	var cs pulsev1.ClusterSnapshot
	a.mu.Lock()
	for _, w := range a.nodes {
		if w.snap == nil {
			continue
		}
		s := proto.Clone(w.snap).(*pulsev1.NodeSnapshot)
		s.NodeId = w.cfg.NodeID
		s.LastSeen = timestamppb.New(w.receivedAt)
		cs.Nodes = append(cs.Nodes, s)
	}
	a.mu.Unlock()
	if len(cs.Nodes) == 0 {
		return
	}
	data, err := proto.Marshal(&cs)
	if err != nil {
		a.log.Warn("cannot encode worker state", "err", err)
		return
	}
	a.opts.State.WriteState(stateFile, data)
}
