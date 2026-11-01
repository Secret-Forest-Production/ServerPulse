package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

// versionModel has stb-1 on agentVersion and a CLI on v0.2.0.
func versionModel(t *testing.T, agentVersion string) *Model {
	t.Helper()
	m := newLoadedModel(t)
	m.opts.CLIVersion, m.opts.APIVersion = "v0.2.0", "v1"
	snap := stbSnapshot()
	snap.Host.AgentVersion = agentVersion
	m.apply(client.SnapshotEvent{Endpoint: "home", ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{snap}}})
	m.now = t0
	press(m, "1")
	return m
}

func TestAgentVersionShownAndOutdatedFlagged(t *testing.T) {
	cases := []struct {
		agent    string
		outdated bool
	}{
		{"v0.1.0", true},
		{"v0.1.0-16-gdaef461", true},
		{"v0.2.0", false},
		{"v0.3.0", false},
		{"dev", false}, // go run builds are never flagged
	}
	for _, c := range cases {
		m := versionModel(t, c.agent)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
		out := ansi.Strip(m.render())
		if !strings.Contains(out, c.agent) {
			t.Errorf("%s: version not shown", c.agent)
		}
		if got := strings.Contains(out, "outdated"); got != c.outdated {
			t.Errorf("%s: outdated shown = %v, want %v", c.agent, got, c.outdated)
		}
	}
}

func TestAPIMismatchWarnsInHeader(t *testing.T) {
	m := versionModel(t, "v0.2.0")
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected, Info: &pulsev1.AgentInfo{ApiVersion: "v2"}})
	m.apply(client.StateEvent{Endpoint: "vps", State: client.StateConnected, Info: &pulsev1.AgentInfo{ApiVersion: "v1"}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	header := ansi.Strip(strings.Split(m.render(), "\n")[0])
	if !strings.Contains(header, "home connected ⚠ api v2≠v1") {
		t.Fatalf("header = %q", header)
	}
	if strings.Count(header, "⚠ api") != 1 {
		t.Fatalf("matching endpoint should not warn: %q", header)
	}
}

func TestOutdatedRenderFitsTerminal(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{140, 40}, {100, 30}, {80, 24}, {60, 20}, {40, 15}} {
		m := versionModel(t, "v0.1.0-16-gdaef461-dirty")
		m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected, Info: &pulsev1.AgentInfo{ApiVersion: "v2"}})
		m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		lines := strings.Split(m.render(), "\n")
		if len(lines) != sz.h {
			t.Errorf("%dx%d: %d lines", sz.w, sz.h, len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > sz.w {
				t.Errorf("%dx%d: line %d is %d wide", sz.w, sz.h, i, w)
			}
		}
	}
}
