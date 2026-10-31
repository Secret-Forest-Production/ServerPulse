package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

type recordedAct struct {
	reqs []ActionRequest
	err  error
}

func (r *recordedAct) act(_ context.Context, req ActionRequest) (*pulsev1.ContainerActionResponse, error) {
	r.reqs = append(r.reqs, req)
	if r.err != nil {
		return nil, r.err
	}
	return &pulsev1.ContainerActionResponse{Message: verb(req.Action) + "ed " + req.ContainerName + " on " + req.NodeID}, nil
}

// actionModel selects stb-1 with immich-machine-learning (running) under
// the cursor and wires a recording Act.
func actionModel(t *testing.T) (*Model, *recordedAct) {
	t.Helper()
	m := newLoadedModel(t)
	rec := &recordedAct{}
	m.opts.Act = rec.act
	m.opts.ConfirmActions = true
	m.now = t0
	press(m, "1")
	return m, rec
}

// run executes a returned command and feeds its message back, like the
// Bubble Tea runtime would.
func run(m *Model, cmd tea.Cmd) {
	if cmd != nil {
		m.Update(cmd())
	}
}

func pressCmd(m *Model, key string) tea.Cmd {
	_, cmd := m.Update(tea.KeyPressMsg{Code: []rune(key)[0], Text: key})
	return cmd
}

func TestRestartAsksThenRuns(t *testing.T) {
	m, rec := actionModel(t)

	if cmd := pressCmd(m, "r"); cmd != nil || m.confirm == nil {
		t.Fatal("restart should ask for confirmation first")
	}
	footer := ansi.Strip(m.renderFooter(120))
	if !strings.Contains(footer, "Restart immich-machine-learning on STB 1? [y/N]") {
		t.Fatalf("footer = %q", footer)
	}

	cmd := pressCmd(m, "y")
	if m.pending == nil || !strings.Contains(ansi.Strip(m.renderFooter(120)), "restarting immich-machine-learning") {
		t.Fatal("should show progress while running")
	}
	run(m, cmd)
	if len(rec.reqs) != 1 {
		t.Fatalf("act called %d times", len(rec.reqs))
	}
	req := rec.reqs[0]
	if req.Endpoint != "home" || req.NodeID != "stb-1" || req.ContainerName != "immich-machine-learning" ||
		req.Action != pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART {
		t.Fatalf("req = %+v", req)
	}
	if m.pending != nil || !strings.HasPrefix(m.toast, "✓ ") {
		t.Fatalf("after success: pending=%v toast=%q", m.pending, m.toast)
	}
}

func TestAnyKeyButYCancels(t *testing.T) {
	m, rec := actionModel(t)
	pressCmd(m, "x")
	if cmd := pressCmd(m, "n"); cmd != nil {
		t.Fatal("cancel must not run anything")
	}
	if len(rec.reqs) != 0 || m.confirm != nil || m.toast != "Cancelled" {
		t.Fatalf("reqs=%d confirm=%v toast=%q", len(rec.reqs), m.confirm, m.toast)
	}
}

func TestStartRunsWithoutConfirmAndChecksState(t *testing.T) {
	m, rec := actionModel(t)
	pressCmd(m, "s") // cursor is on a running container
	if !strings.Contains(m.toast, "already running") || len(rec.reqs) != 0 {
		t.Fatalf("toast = %q", m.toast)
	}

	press(m, "/", "j", "i", "s", "s", "h", "o", "_", "a", "enter") // jissho_app: exited
	run(m, pressCmd(m, "s"))
	if len(rec.reqs) != 1 || rec.reqs[0].ContainerName != "jissho_app" || m.confirm != nil {
		t.Fatalf("start should run immediately: %+v", rec.reqs)
	}
}

func TestActionRefusedLocally(t *testing.T) {
	m, rec := actionModel(t)
	m.states["home"] = client.StateEvent{Endpoint: "home", State: client.StateConnected,
		Info: &pulsev1.AgentInfo{CallerScope: pulsev1.TokenScope_TOKEN_SCOPE_READ, ActionsEnabled: true}}
	pressCmd(m, "r")
	if !strings.Contains(m.toast, "read-only") || m.confirm != nil {
		t.Fatalf("read scope: toast=%q", m.toast)
	}

	m.states["home"] = client.StateEvent{Endpoint: "home", State: client.StateConnected,
		Info: &pulsev1.AgentInfo{CallerScope: pulsev1.TokenScope_TOKEN_SCOPE_ADMIN, ActionsEnabled: false}}
	pressCmd(m, "r")
	if !strings.Contains(m.toast, "read_only") {
		t.Fatalf("read_only agent: toast=%q", m.toast)
	}

	m.states["home"] = client.StateEvent{Endpoint: "home", State: client.StateConnected}
	m.nodes["stb-1"].snap.Containers[0].Protected = true
	pressCmd(m, "r")
	if !strings.Contains(m.toast, "protected") || len(rec.reqs) != 0 {
		t.Fatalf("protected: toast=%q", m.toast)
	}
}

func TestActionFailureShowsReason(t *testing.T) {
	m, rec := actionModel(t)
	rec.err = errors.New("boom")
	pressCmd(m, "r")
	run(m, pressCmd(m, "y"))
	if !strings.HasPrefix(m.toast, "✗ restart immich-machine-learning failed") {
		t.Fatalf("toast = %q", m.toast)
	}
}

func TestConfirmFooterFitsNarrowScreens(t *testing.T) {
	m, _ := actionModel(t)
	pressCmd(m, "r")
	for _, w := range []int{40, 60, 120} {
		if got := lipgloss.Width(m.renderFooter(w)); got > w {
			t.Errorf("footer is %d wide at %d", got, w)
		}
	}
}
