package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

// ActionRequest is a container action the user asked for. Endpoint is the
// endpoint the node's data came from (e.g. "home", or "home→stb-2" in direct
// mode), so the dashboard knows where to send it.
type ActionRequest struct {
	Endpoint      string
	NodeID        string
	NodeName      string
	ContainerID   string
	ContainerName string
	Action        pulsev1.ContainerActionType
}

// ActFunc performs a container action (CLI-04). The dashboard supplies it.
type ActFunc func(ctx context.Context, req ActionRequest) (*pulsev1.ContainerActionResponse, error)

type actionDoneMsg struct {
	req  ActionRequest
	resp *pulsev1.ContainerActionResponse
	err  error
}

const actionTimeout = 25 * time.Second

func verb(a pulsev1.ContainerActionType) string {
	switch a {
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START:
		return "start"
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP:
		return "stop"
	default:
		return "restart"
	}
}

func progressive(a pulsev1.ContainerActionType) string {
	switch a {
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START:
		return "starting"
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP:
		return "stopping"
	default:
		return "restarting"
	}
}

// requestAction checks everything the CLI can know locally, then either asks
// for confirmation (stop/restart, CLI-04) or runs the action right away.
func (m *Model) requestAction(action pulsev1.ContainerActionType) tea.Cmd {
	list := m.containers()
	e := m.nodes[m.selected]
	if e == nil || len(list) == 0 || m.cursor >= len(list) {
		return nil
	}
	c := list[m.cursor]
	switch {
	case m.opts.Act == nil:
		m.showToast("Container actions are not available here")
		return nil
	case m.pending != nil:
		m.showToast("Wait for the current action to finish")
		return nil
	case c.GetProtected():
		m.showToast(c.GetName() + " is protected (actions.protected_containers)")
		return nil
	}
	if info := m.states[e.endpoint].Info; info != nil {
		if info.GetCallerScope() == pulsev1.TokenScope_TOKEN_SCOPE_READ {
			m.showToast("Your token is read-only; actions need an admin token")
			return nil
		}
		if !info.GetActionsEnabled() {
			m.showToast("Actions are disabled on " + e.endpoint + " (actions.read_only)")
			return nil
		}
	}
	running := c.GetState() == pulsev1.ContainerState_CONTAINER_STATE_RUNNING
	if action == pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START && running {
		m.showToast(c.GetName() + " is already running")
		return nil
	}
	if action == pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP && !running {
		m.showToast(c.GetName() + " is not running")
		return nil
	}

	req := ActionRequest{
		Endpoint:      e.endpoint,
		NodeID:        e.snap.GetNodeId(),
		NodeName:      displayName(e.snap),
		ContainerID:   c.GetId(),
		ContainerName: c.GetName(),
		Action:        action,
	}
	if action != pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START && m.opts.ConfirmActions {
		m.confirm = &req
		return nil
	}
	return m.runAction(req)
}

func (m *Model) runAction(req ActionRequest) tea.Cmd {
	m.pending = &req
	act := m.opts.Act
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		resp, err := act(ctx, req)
		return actionDoneMsg{req: req, resp: resp, err: err}
	}
}

// handleConfirm resolves a pending y/N question. Anything but y cancels, so
// a stray key can never stop a container.
func (m *Model) handleConfirm(key string) tea.Cmd {
	req := *m.confirm
	m.confirm = nil
	if key == "y" || key == "Y" {
		return m.runAction(req)
	}
	m.showToast("Cancelled")
	return nil
}

func (m *Model) finishAction(msg actionDoneMsg) {
	m.pending = nil
	if msg.err != nil {
		m.showToastFor(fmt.Sprintf("✗ %s %s failed: %s", verb(msg.req.Action), msg.req.ContainerName, client.Describe(msg.err)), 6*time.Second)
		return
	}
	text := msg.resp.GetMessage()
	if text == "" {
		text = fmt.Sprintf("%s %s", verb(msg.req.Action), msg.req.ContainerName)
	}
	m.showToastFor("✓ "+text, 4*time.Second)
}

// actionFooter is the footer while an action needs an answer or is running.
func (m *Model) actionFooter() (string, bool) {
	if m.confirm != nil {
		q := fmt.Sprintf("%s %s on %s? [y/N]", capitalize(verb(m.confirm.Action)), m.confirm.ContainerName, m.confirm.NodeName)
		return fg(colYellow).Bold(true).Render(q), true
	}
	if m.pending != nil {
		return fg(colCyan).Render(fmt.Sprintf("⟳ %s %s on %s…", progressive(m.pending.Action), m.pending.ContainerName, m.pending.NodeName)), true
	}
	return "", false
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
