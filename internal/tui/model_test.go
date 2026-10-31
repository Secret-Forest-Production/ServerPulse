package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"google.golang.org/protobuf/proto"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

var t0 = time.Date(2026, 10, 31, 22, 30, 0, 0, time.UTC)

// stbSnapshot mirrors real data captured from STB 1 (Armbian, arm64).
func stbSnapshot() *pulsev1.NodeSnapshot {
	c := func(name, image string, st pulsev1.ContainerState, status, health string) *pulsev1.Container {
		return &pulsev1.Container{Id: name + "0123456789abcdef", Name: name, Image: image, State: st, StatusText: status, Health: health}
	}
	run, exit := pulsev1.ContainerState_CONTAINER_STATE_RUNNING, pulsev1.ContainerState_CONTAINER_STATE_EXITED
	return &pulsev1.NodeSnapshot{
		NodeId: "stb-1", DisplayName: "STB 1", Hostname: "armbian",
		Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE,
		Host:   &pulsev1.HostInfo{Os: "ubuntu 22.04", Arch: "arm64", CpuCores: 4},
		System: &pulsev1.SystemMetrics{
			CpuPercent: 1.4, CpuPerCorePercent: []float64{1, 2, 1.5, 1},
			Load1: 0.22, Load5: 0.21, Load15: 0.24,
			MemTotalBytes: 1888989184, MemUsedBytes: 1053204480, MemPercent: 55.75,
			SwapTotalBytes: 944492544, SwapUsedBytes: 287834112,
			Disks: []*pulsev1.DiskUsage{
				{Mountpoint: "/", TotalBytes: 6947639296, UsedBytes: 5317148672, UsedPercent: 76.7},
				{Mountpoint: "/boot", TotalBytes: 534757376, UsedBytes: 148119552, UsedPercent: 27.7},
				{Mountpoint: "/media/devmon/DAIYAN 02", TotalBytes: 2785708863488, UsedBytes: 1580251754496, UsedPercent: 56.7},
				{Mountpoint: "/mnt/docker_sys", TotalBytes: 210235006976, UsedBytes: 89846648832, UsedPercent: 45},
			},
			Net: []*pulsev1.NetInterface{
				{Name: "eth0", RxBytesPerSec: 266, TxBytesPerSec: 461},
				{Name: "tailscale0"},
			},
			UptimeSeconds:      116559,
			TemperatureCelsius: proto.Float64(50),
		},
		Containers: []*pulsev1.Container{
			c("immich-machine-learning", "altran1502/immich-machine-learning:v1.132.3", run, "Up 27 hours (healthy)", "healthy"),
			c("immich-postgres", "docker.io/tensorchord/pgvecto-rs:pg14-v0.2.0", run, "Up 27 hours (unhealthy)", "unhealthy"),
			c("immich-redis", "docker.io/redis:6.2-alpine", run, "Up 27 hours (healthy)", "healthy"),
			c("immich-server", "altran1502/immich-server:v1.132.3", run, "Up 27 hours (healthy)", "healthy"),
			c("jissho_app", "jissho-web-app", exit, "Exited (0) 4 months ago", ""),
			c("jissho_nginx", "nginx:alpine", exit, "Exited (0) 4 months ago", ""),
			c("node-exporter", "prom/node-exporter:latest", run, "Up 27 hours", ""),
			c("portainer_agent", "portainer/agent:latest", run, "Up 27 hours", ""),
			c("scrutiny", "ghcr.io/analogj/scrutiny:master-omnibus", exit, "Exited (0) 4 months ago", ""),
		},
	}
}

func newLoadedModel(t *testing.T) *Model {
	t.Helper()
	m := New(Options{Endpoints: []string{"home", "vps"}, NodeOrder: []string{"stb-1", "vps"}})
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected})
	m.apply(client.StateEvent{Endpoint: "vps", State: client.StateConnected})
	vps := &pulsev1.NodeSnapshot{NodeId: "vps", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE,
		System: &pulsev1.SystemMetrics{CpuPercent: 95, MemPercent: 20}}
	m.apply(client.SnapshotEvent{Endpoint: "vps", ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{vps}}})
	m.apply(client.SnapshotEvent{Endpoint: "home", ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{stbSnapshot()}}})
	return m
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		default:
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		m.Update(msg)
	}
}

func TestFirstNodeSelectedAndConfiguredOrder(t *testing.T) {
	m := newLoadedModel(t)
	if m.selected != "vps" {
		t.Fatalf("first snapshot's node should be selected, got %q", m.selected)
	}
	if got := m.nodeOrder(); len(got) != 2 || got[0] != "stb-1" || got[1] != "vps" {
		t.Fatalf("order = %v, want ui.node_order", got)
	}
	press(m, "1")
	if m.selected != "stb-1" {
		t.Fatalf("key 1 should select stb-1, got %q", m.selected)
	}
	press(m, "]")
	if m.selected != "vps" {
		t.Fatalf("] should move to vps, got %q", m.selected)
	}
	press(m, "]")
	if m.selected != "stb-1" {
		t.Fatalf("] should wrap around, got %q", m.selected)
	}
}

func TestFilterAndSort(t *testing.T) {
	m := newLoadedModel(t)
	press(m, "1", "/", "i", "m", "m", "enter")
	if m.filtering || m.filter != "imm" {
		t.Fatalf("filter = %q filtering=%v", m.filter, m.filtering)
	}
	if n := len(m.containers()); n != 4 {
		t.Fatalf("filter imm: %d containers, want 4", n)
	}
	press(m, "esc")
	if len(m.containers()) != 9 {
		t.Fatal("esc should clear the filter")
	}

	press(m, "o") // sort by state: running before exited
	list := m.containers()
	if list[0].GetState() != pulsev1.ContainerState_CONTAINER_STATE_RUNNING ||
		list[len(list)-1].GetState() != pulsev1.ContainerState_CONTAINER_STATE_EXITED {
		t.Fatal("state sort should put running first and exited last")
	}
}

func TestCursorMovesAndClamps(t *testing.T) {
	m := newLoadedModel(t)
	press(m, "1")
	for range 20 {
		press(m, "down")
	}
	if m.cursor != 8 {
		t.Fatalf("cursor = %d, want clamped to 8", m.cursor)
	}
	press(m, "1") // same node: cursor kept
	press(m, "2")
	if m.cursor != 0 {
		t.Fatal("switching node should reset the cursor")
	}
}

func TestStatusDegradesWithAge(t *testing.T) {
	m := newLoadedModel(t)
	e := m.nodes["stb-1"]
	m.now = t0.Add(3 * time.Second)
	if st := m.status(e); st != pulsev1.NodeStatus_NODE_STATUS_ONLINE {
		t.Fatalf("fresh: %v", st)
	}
	m.now = t0.Add(10 * time.Second)
	if st := m.status(e); st != pulsev1.NodeStatus_NODE_STATUS_STALE {
		t.Fatalf("10s old: %v", st)
	}
	m.now = t0.Add(time.Minute)
	if st := m.status(e); st != pulsev1.NodeStatus_NODE_STATUS_OFFLINE {
		t.Fatalf("1m old: %v", st)
	}
	m.now = t0
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateReconnecting, Attempt: 2})
	if st := m.status(e); st != pulsev1.NodeStatus_NODE_STATUS_OFFLINE {
		t.Fatalf("disconnected endpoint should show offline: %v", st)
	}
}

func TestActionKeysWithoutActFunc(t *testing.T) {
	m := newLoadedModel(t)
	press(m, "1", "x")
	if !strings.Contains(m.toast, "not available") {
		t.Fatalf("toast = %q", m.toast)
	}
}

// TestRenderFitsTerminal renders every layout and checks that the frame is
// exactly the terminal size: no line wider than the screen, no extra lines.
func TestRenderFitsTerminal(t *testing.T) {
	sizes := []struct{ w, h int }{{140, 40}, {100, 30}, {90, 30}, {80, 24}, {60, 20}, {45, 16}, {40, 15}}
	for _, sz := range sizes {
		for _, focus := range []panel{panelNodes, panelResources, panelContainers} {
			m := newLoadedModel(t)
			m.now = t0
			press(m, "1")
			m.focus = focus
			m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			out := m.render()
			lines := strings.Split(out, "\n")
			if len(lines) != sz.h {
				t.Errorf("%dx%d focus %d: %d lines", sz.w, sz.h, focus, len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > sz.w {
					t.Errorf("%dx%d focus %d: line %d is %d wide: %q", sz.w, sz.h, focus, i, w, ansi.Strip(l))
				}
			}
		}
	}
}

func TestRenderShowsKeyData(t *testing.T) {
	m := newLoadedModel(t)
	m.now = t0
	press(m, "1")
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	out := ansi.Strip(m.render())
	for _, want := range []string{"STB 1", "ubuntu 22.04 arm64", "50°C", "CPU", "RAM", "/mnt/docker_sys",
		"immich-postgres", "unhealthy", "6/9 running", "eth0"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q", want)
		}
	}
}

func TestEmptyStateExplainsAuthFailure(t *testing.T) {
	m := New(Options{Endpoints: []string{"home"}, ConfigPath: "/home/u/.config/serverpulse/config.yaml"})
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateAuthFailed})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	out := ansi.Strip(m.render())
	if !strings.Contains(out, "token rejected") || !strings.Contains(out, "config.yaml") {
		t.Fatalf("empty state should explain auth failure:\n%s", out)
	}
}

// newDirectModel is newLoadedModel after the master "home" went down and
// the CLI fell back to streaming stb-2 directly.
func newDirectModel(t *testing.T) *Model {
	t.Helper()
	m := newLoadedModel(t)
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateReconnecting, Attempt: 3})
	m.apply(client.FallbackEvent{Endpoint: "home", Active: true, Nodes: []string{"stb-2"}})
	name := client.DirectName("home", "stb-2")
	m.apply(client.StateEvent{Endpoint: name, State: client.StateConnected})
	stb2 := &pulsev1.NodeSnapshot{NodeId: "stb-2", DisplayName: "STB 2", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE,
		System: &pulsev1.SystemMetrics{CpuPercent: 3, MemPercent: 40}}
	m.apply(client.SnapshotEvent{Endpoint: name, ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{stb2}}})
	m.now = t0
	return m
}

func TestDirectModeBannerAndTag(t *testing.T) {
	m := newDirectModel(t)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	out := ansi.Strip(m.render())
	if !strings.Contains(out, "MASTER DOWN — direct mode (home)") {
		t.Fatalf("banner missing:\n%s", out)
	}
	if !strings.Contains(out, "STB 2 direct") {
		t.Fatalf("sidebar should tag the direct node:\n%s", out)
	}
	if strings.Contains(out, "STB 1 direct") || strings.Contains(out, "vps direct") {
		t.Fatal("only direct nodes are tagged")
	}

	// The direct watcher's own state drives the node's status; the
	// master's node goes offline with its endpoint.
	if st := m.status(m.nodes["stb-2"]); st != pulsev1.NodeStatus_NODE_STATUS_ONLINE {
		t.Fatalf("direct node status = %v", st)
	}
	if st := m.status(m.nodes["stb-1"]); st != pulsev1.NodeStatus_NODE_STATUS_OFFLINE {
		t.Fatalf("master node status = %v", st)
	}

	// Medium layout: the tab bar uses the short marker.
	m.Update(tea.WindowSizeMsg{Width: 85, Height: 24})
	if out := ansi.Strip(m.render()); !strings.Contains(out, "STB 2 ⇢") {
		t.Fatalf("tab bar should mark the direct node:\n%s", out)
	}

	// Back via master: banner gone, master data replaces the direct copy.
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected})
	stb2 := &pulsev1.NodeSnapshot{NodeId: "stb-2", DisplayName: "STB 2", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE}
	m.apply(client.SnapshotEvent{Endpoint: "home", ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{stbSnapshot(), stb2}}})
	m.apply(client.FallbackEvent{Endpoint: "home", Active: false})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	out = ansi.Strip(m.render())
	if strings.Contains(out, "MASTER DOWN") || strings.Contains(out, "direct") {
		t.Fatalf("banner and tag should be gone after recovery:\n%s", out)
	}
	if !strings.Contains(out, "R reconnect") {
		t.Fatal("key hints should come back")
	}
}

func TestDirectModeRenderFitsTerminal(t *testing.T) {
	sizes := []struct{ w, h int }{{140, 40}, {100, 30}, {90, 30}, {80, 24}, {60, 20}, {45, 16}, {40, 15}, {20, 6}}
	for _, sz := range sizes {
		for _, focus := range []panel{panelNodes, panelResources, panelContainers} {
			m := newDirectModel(t)
			press(m, "2") // select the direct node
			m.focus = focus
			m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			lines := strings.Split(m.render(), "\n")
			if len(lines) != sz.h {
				t.Errorf("%dx%d focus %d: %d lines", sz.w, sz.h, focus, len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > sz.w {
					t.Errorf("%dx%d focus %d: line %d is %d wide: %q", sz.w, sz.h, focus, i, w, ansi.Strip(l))
				}
			}
		}
	}
}
