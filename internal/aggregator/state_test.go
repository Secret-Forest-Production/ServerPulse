package aggregator

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

type memState struct{ files map[string][]byte }

func (m *memState) ReadState(name string) ([]byte, error) {
	d, ok := m.files[name]
	if !ok {
		return nil, errors.New("no such file")
	}
	return d, nil
}

func (m *memState) WriteState(name string, data []byte) { m.files[name] = data }

func TestStateRestoresWorkersAsOfflineAndSaves(t *testing.T) {
	seen := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	saved, _ := proto.Marshal(&pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{
		{NodeId: "stb-2", Containers: []*pulsev1.Container{{Name: "redis"}}, LastSeen: timestamppb.New(seen)},
		{NodeId: "removed-worker"},
	}})
	st := &memState{files: map[string][]byte{stateFile: saved}}
	now := seen.Add(-time.Hour) // the clock went backwards after a reboot without RTC
	a := New(Options{
		Local:         &pulsev1.NodeRef{NodeId: "stb-1"},
		LocalSnapshot: func() *pulsev1.NodeSnapshot { return &pulsev1.NodeSnapshot{NodeId: "stb-1"} },
		Workers:       []config.Worker{{NodeID: "stb-2", Address: "stb-2:7443"}, {NodeID: "stb-3", Address: "stb-3:7443"}},
		StaleAfter:    6 * time.Second, OfflineAfter: 30 * time.Second,
		State: st,
		Now:   func() time.Time { return now },
	})

	snaps := a.Snapshot()
	if len(snaps) != 3 {
		t.Fatalf("got %d nodes", len(snaps))
	}
	w := snaps[1]
	if w.GetNodeId() != "stb-2" || len(w.GetContainers()) != 1 || w.GetStatus() != pulsev1.NodeStatus_NODE_STATUS_OFFLINE {
		t.Fatalf("restored worker = %v", w)
	}
	if !w.GetLastSeen().AsTime().Equal(seen) {
		t.Fatalf("last seen = %v", w.GetLastSeen().AsTime())
	}

	// A fresh snapshot replaces the restored one and is online again.
	a.handle(a.log, a.nodes[0], client.SnapshotEvent{Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{{NodeId: "stb-2"}}}})
	if got := a.Snapshot()[1].GetStatus(); got != pulsev1.NodeStatus_NODE_STATUS_ONLINE {
		t.Fatalf("after a live snapshot status = %v", got)
	}

	a.save()
	var out pulsev1.ClusterSnapshot
	if err := proto.Unmarshal(st.files[stateFile], &out); err != nil {
		t.Fatal(err)
	}
	if len(out.GetNodes()) != 1 || out.GetNodes()[0].GetNodeId() != "stb-2" || !out.GetNodes()[0].GetLastSeen().AsTime().Equal(now) {
		t.Fatalf("saved = %v", out.GetNodes())
	}
}
