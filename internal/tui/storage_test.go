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

func storageModel(t *testing.T, st *pulsev1.StorageStatus) *Model {
	t.Helper()
	m := newLoadedModel(t)
	snap := stbSnapshot()
	snap.Storage = st
	m.apply(client.SnapshotEvent{Endpoint: "home", ReceivedAt: t0, Snapshot: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{snap}}})
	m.now = t0
	press(m, "1")
	return m
}

func TestStorageRowOK(t *testing.T) {
	m := storageModel(t, &pulsev1.StorageStatus{
		DataDir: "/mnt/hdd/serverpulse", State: pulsev1.StorageState_STORAGE_STATE_OK,
		UsedBytes: 120 << 20, QuotaBytes: 512 << 20,
	})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	out := ansi.Strip(m.render())
	for _, want := range []string{"STORE", "● OK", "120M / 512M", "/mnt/hdd/serverpulse"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q", want)
		}
	}
	if strings.Contains(out, "STB 1 ⚠") {
		t.Error("healthy storage must not get a badge")
	}
}

func TestStorageUnavailableShowsReasonAndBadge(t *testing.T) {
	m := storageModel(t, &pulsev1.StorageStatus{
		DataDir: "/mnt/hdd/serverpulse", State: pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE,
		Message:    "/mnt/hdd/serverpulse has no .serverpulse-storage marker (drive not mounted?)",
		QuotaBytes: 512 << 20, BufferedBytes: 4096,
	})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	out := ansi.Strip(m.render())
	for _, want := range []string{"● UNAVAILABLE", "drive not mounted?", "4.0K in RAM", "1 STB 1 ⚠"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q:\n%s", want, out)
		}
	}
}

func TestStorageRenderFitsTerminal(t *testing.T) {
	st := &pulsev1.StorageStatus{
		DataDir: "/media/devmon/DAIYAN 02/a/very/long/path/serverpulse", State: pulsev1.StorageState_STORAGE_STATE_ERROR,
		Message: strings.Repeat("not writable: permission denied ", 5), QuotaBytes: 512 << 20, BufferedBytes: 1 << 20, DroppedEntries: 12,
	}
	for _, sz := range []struct{ w, h int }{{140, 40}, {100, 30}, {80, 24}, {60, 20}, {40, 15}} {
		m := storageModel(t, st)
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
