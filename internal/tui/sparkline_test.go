package tui

import (
	"testing"
	"time"
	"unicode/utf8"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestRingBufferWrapAround(t *testing.T) {
	var rb ringBuffer
	if got := rb.values(); len(got) != 0 {
		t.Fatalf("empty ringBuffer = %v, want empty", got)
	}
	for i := 1; i <= 65; i++ {
		rb.push(float64(i))
	}
	vals := rb.values()
	if len(vals) != sparklineCap {
		t.Fatalf("len = %d, want %d", len(vals), sparklineCap)
	}
	if vals[0] != 6 || vals[len(vals)-1] != 65 {
		t.Fatalf("got first=%v last=%v, want first=6 last=65", vals[0], vals[len(vals)-1])
	}
}

func TestSparklineScaling(t *testing.T) {
	if got := sparkline(nil, 100, 10); got != "" {
		t.Fatalf("empty sparkline = %q, want empty", got)
	}
	if got := sparkline([]float64{0, 0, 0}, 100, 10); got != "▁▁▁" {
		t.Fatalf("all zero = %q, want ▁▁▁", got)
	}
	got := sparkline([]float64{0, 50, 100, 25, 75}, 100, 3)
	if utf8.RuneCountInString(got) != 3 {
		t.Fatalf("width truncation: rune len = %d, want 3 (%q)", utf8.RuneCountInString(got), got)
	}
}

func TestModelRecordsHistoryDeduplicated(t *testing.T) {
	m := New(Options{Endpoints: []string{"home"}})
	ts1 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	ts2 := ts1.Add(2 * time.Second)

	send := func(ts time.Time, cpu float64, rx, tx uint64) {
		m.Update(eventMsg{ev: client.SnapshotEvent{
			Endpoint: "home",
			Snapshot: &pulsev1.ClusterSnapshot{
				Nodes: []*pulsev1.NodeSnapshot{{
					NodeId:   "stb-1",
					LastSeen: timestamppb.New(ts),
					System: &pulsev1.SystemMetrics{
						CpuPercent: cpu,
						Net:        []*pulsev1.NetInterface{{Name: "eth0", RxBytesPerSec: rx, TxBytesPerSec: tx}},
					},
				}},
			},
		}})
	}

	send(ts1, 10, 100, 50)
	send(ts1, 20, 200, 100) // duplicate LastSeen: must be ignored
	send(ts2, 30, 300, 150)

	h := m.history["stb-1"]
	if h == nil {
		t.Fatal("expected history for stb-1")
	}
	cpus := h.cpu.values()
	if len(cpus) != 2 || cpus[0] != 10 || cpus[1] != 30 {
		t.Fatalf("cpu history = %v, want [10 30]", cpus)
	}
	nets := h.net.values()
	if len(nets) != 2 || nets[0] != 150 || nets[1] != 450 {
		t.Fatalf("net history = %v, want [150 450]", nets)
	}
}
