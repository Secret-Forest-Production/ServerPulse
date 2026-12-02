// Package tui is the Bubble Tea dashboard opened by `serverpulse`.
//
// Data arrives as client events (connection states and cluster snapshots)
// on a channel; the model keeps the latest snapshot per node and renders it.
package tui

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

type Options struct {
	Endpoints    []string // endpoint names, in config order
	NodeOrder    []string // preferred node order (ui.node_order)
	StaleAfter   time.Duration
	OfflineAfter time.Duration
	ConfigPath   string
	Events       <-chan any
	Reconnect    func()
	// Act performs container actions; nil hides them.
	Act ActFunc
	// ConfirmActions asks y/N before stop and restart (ui.confirm_actions).
	ConfirmActions bool
	// Logs opens container log streams; nil hides the log viewer.
	Logs LogsFunc
	// LogBufferLines is the viewer's ring buffer size (ui.log_buffer_lines).
	LogBufferLines int
	// LogTail is how many lines the viewer asks for (ui.log_default_tail).
	LogTail uint32
	// CLIVersion and APIVersion describe this binary; agents older than
	// CLIVersion are flagged, and an endpoint speaking another API version
	// gets a warning (NFR-12). Empty disables the check.
	CLIVersion string
	APIVersion string
}

type panel int

const (
	panelNodes panel = iota
	panelResources
	panelContainers
	panelCount
)

type sortKey int

const (
	sortName sortKey = iota
	sortState
	sortImage
	sortCount
)

func (s sortKey) String() string {
	return [...]string{"name", "state", "image"}[s]
}

type nodeEntry struct {
	snap     *pulsev1.NodeSnapshot
	endpoint string
	received time.Time
}

type Model struct {
	opts   Options
	states  map[string]client.StateEvent // keyed by endpoint, including direct watchers ("home→stb-2")
	nodes   map[string]*nodeEntry
	direct  map[string]bool // endpoints currently in direct mode (master down)
	history map[string]*nodeHistory

	selected  string // node_id
	focus     panel
	cursor    int // selected container row
	scroll    int // first visible container row
	sortBy    sortKey
	filter    string
	filtering bool
	help      bool

	toast      string
	toastUntil time.Time

	confirm *ActionRequest // waiting for y/N
	pending *ActionRequest // running

	logs   *logView // non-nil while the log viewer is open
	logGen int      // generation of the newest log stream

	width, height int
	now           time.Time
}

type eventMsg struct{ ev any }
type tickMsg time.Time

func New(opts Options) *Model {
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = 6 * time.Second
	}
	if opts.OfflineAfter <= 0 {
		opts.OfflineAfter = 30 * time.Second
	}
	return &Model{
		opts:   opts,
		states:  map[string]client.StateEvent{},
		nodes:   map[string]*nodeEntry{},
		direct:  map[string]bool{},
		history: map[string]*nodeHistory{},
		focus:  panelContainers,
		width:  100,
		height: 30,
		now:    time.Now(),
	}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.waitEvent(), tick())
}

func (m *Model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.opts.Events
		if !ok {
			return nil
		}
		return eventMsg{ev}
	}
}

// tick refreshes ages ("last seen 12s ago") and stale/offline detection
// even when no data arrives.
func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.now = time.Time(msg)
		return m, tick()
	case eventMsg:
		m.apply(msg.ev)
		return m, m.waitEvent()
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	case actionDoneMsg:
		m.finishAction(msg)
	case logOpenedMsg:
		return m, m.handleLogOpened(msg)
	case logBatchMsg:
		return m, m.handleLogBatch(msg)
	}
	return m, nil
}

func (m *Model) recordHistory(n *pulsev1.NodeSnapshot) {
	sys := n.GetSystem()
	if sys == nil {
		return
	}
	var sampledAt time.Time
	if ls := n.GetLastSeen(); ls != nil {
		sampledAt = ls.AsTime()
	}
	h := m.history[n.GetNodeId()]
	if h == nil {
		h = &nodeHistory{}
		m.history[n.GetNodeId()] = h
	}
	if !sampledAt.IsZero() && sampledAt.Equal(h.lastSampled) {
		return
	}
	h.lastSampled = sampledAt
	h.cpu.push(sys.GetCpuPercent())
	var totalNet uint64
	for _, netIf := range sys.GetNet() {
		totalNet += netIf.GetRxBytesPerSec() + netIf.GetTxBytesPerSec()
	}
	h.net.push(float64(totalNet))
}

func (m *Model) apply(ev any) {
	switch ev := ev.(type) {
	case client.StateEvent:
		m.states[ev.Endpoint] = ev
	case client.FallbackEvent:
		m.direct[ev.Endpoint] = ev.Active
	case client.SnapshotEvent:
		m.now = ev.ReceivedAt
		// Keyed by node_id, so a direct snapshot replaces the stale copy the
		// master relayed last, and the master's replaces it again on return.
		for _, n := range ev.Snapshot.GetNodes() {
			m.nodes[n.GetNodeId()] = &nodeEntry{snap: n, endpoint: ev.Endpoint, received: ev.ReceivedAt}
			m.recordHistory(n)
		}
		if m.selected == "" {
			if order := m.nodeOrder(); len(order) > 0 {
				m.selected = order[0]
			}
		}
	}
}

func (m *Model) handleKey(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()

	if m.confirm != nil {
		if key == "ctrl+c" {
			return tea.Quit
		}
		return m.handleConfirm(key)
	}

	if m.filtering {
		switch key {
		case "esc":
			m.filtering, m.filter = false, ""
		case "enter":
			m.filtering = false
		case "backspace":
			if r := []rune(m.filter); len(r) > 0 {
				m.filter = string(r[:len(r)-1])
			}
		case "ctrl+c":
			return tea.Quit
		default:
			if k.Text != "" {
				m.filter += k.Text
			}
		}
		m.cursor, m.scroll = 0, 0
		return nil
	}

	if m.help {
		if key == "ctrl+c" {
			return tea.Quit
		}
		m.help = false
		return nil
	}

	if m.logs != nil {
		return m.handleLogKey(k)
	}

	switch key {
	case "q", "ctrl+c":
		return tea.Quit
	case "?":
		m.help = true
	case "[":
		m.moveNode(-1)
	case "]":
		m.moveNode(1)
	case "tab":
		m.focus = (m.focus + 1) % panelCount
	case "shift+tab":
		m.focus = (m.focus + panelCount - 1) % panelCount
	case "up", "k":
		m.moveInFocus(-1)
	case "down", "j":
		m.moveInFocus(1)
	case "pgup":
		m.moveCursor(-10)
	case "pgdown":
		m.moveCursor(10)
	case "g", "home":
		m.cursor = 0
	case "G", "end":
		m.cursor = len(m.containers()) - 1
	case "/":
		m.filtering = true
		m.focus = panelContainers
	case "esc":
		m.filter = ""
	case "o":
		m.sortBy = (m.sortBy + 1) % sortCount
	case "R":
		if m.opts.Reconnect != nil {
			m.opts.Reconnect()
		}
		m.showToast("Reconnecting…")
	case "s":
		return m.requestAction(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START)
	case "x":
		return m.requestAction(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP)
	case "r":
		return m.requestAction(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART)
	case "l", "enter":
		return m.openLogs()
	default:
		if n, err := strconv.Atoi(key); err == nil && n >= 1 && n <= 9 {
			if order := m.nodeOrder(); n <= len(order) {
				m.selectNode(order[n-1])
			}
		}
	}
	m.clampCursor()
	return nil
}

func (m *Model) showToast(s string) { m.showToastFor(s, 3*time.Second) }

func (m *Model) showToastFor(s string, d time.Duration) {
	m.toast = s
	m.toastUntil = m.now.Add(d)
}

func (m *Model) moveInFocus(delta int) {
	if m.focus == panelNodes {
		m.moveNode(delta)
		return
	}
	m.moveCursor(delta)
}

func (m *Model) moveCursor(delta int) {
	m.cursor += delta
	m.clampCursor()
}

func (m *Model) clampCursor() {
	n := len(m.containers())
	m.cursor = max(0, min(m.cursor, n-1))
}

func (m *Model) moveNode(delta int) {
	order := m.nodeOrder()
	if len(order) == 0 {
		return
	}
	i := slices.Index(order, m.selected)
	i = (i + delta + len(order)) % len(order)
	m.selectNode(order[i])
}

func (m *Model) selectNode(id string) {
	if id != m.selected {
		m.selected = id
		m.cursor, m.scroll = 0, 0
	}
}

// nodeOrder lists node IDs: configured order first, then the rest sorted.
func (m *Model) nodeOrder() []string {
	var out []string
	for _, id := range m.opts.NodeOrder {
		if _, ok := m.nodes[id]; ok {
			out = append(out, id)
		}
	}
	var rest []string
	for id := range m.nodes {
		if !slices.Contains(out, id) {
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// isDirect reports whether a node's latest data came straight from the
// worker rather than relayed by its master (CLI-01).
func isDirect(n *nodeEntry) bool {
	_, _, ok := client.ParseDirectName(n.endpoint)
	return ok
}

// outdated reports whether a node's agent is older than this CLI, which
// usually means it lacks newer RPCs (e.g. logs on an old worker).
func (m *Model) outdated(n *pulsev1.NodeSnapshot) bool {
	return m.opts.CLIVersion != "" && version.Older(n.GetHost().GetAgentVersion(), m.opts.CLIVersion)
}

// apiMismatch returns the API version an endpoint speaks when it differs
// from this CLI's (NFR-12), or "".
func (m *Model) apiMismatch(endpoint string) string {
	info := m.states[endpoint].Info
	if m.opts.APIVersion == "" || info == nil || info.GetApiVersion() == "" || info.GetApiVersion() == m.opts.APIVersion {
		return ""
	}
	return info.GetApiVersion()
}

// directEndpoints lists endpoints in direct mode, in config order.
func (m *Model) directEndpoints() []string {
	var out []string
	for _, name := range m.opts.Endpoints {
		if m.direct[name] {
			out = append(out, name)
		}
	}
	return out
}

// status combines the agent-reported status with how long ago this CLI last
// heard about the node, so a dead endpoint does not look ONLINE forever.
func (m *Model) status(n *nodeEntry) pulsev1.NodeStatus {
	st := n.snap.GetStatus()
	if s, ok := m.states[n.endpoint]; ok && s.State != client.StateConnected {
		return pulsev1.NodeStatus_NODE_STATUS_OFFLINE
	}
	age := m.now.Sub(n.received)
	switch {
	case age > m.opts.OfflineAfter:
		return pulsev1.NodeStatus_NODE_STATUS_OFFLINE
	case age > m.opts.StaleAfter && st == pulsev1.NodeStatus_NODE_STATUS_ONLINE:
		return pulsev1.NodeStatus_NODE_STATUS_STALE
	}
	return st
}

// containers returns the selected node's containers, filtered and sorted.
func (m *Model) containers() []*pulsev1.Container {
	n, ok := m.nodes[m.selected]
	if !ok {
		return nil
	}
	f := strings.ToLower(m.filter)
	var out []*pulsev1.Container
	for _, c := range n.snap.GetContainers() {
		if f == "" || strings.Contains(strings.ToLower(c.GetName()), f) || strings.Contains(strings.ToLower(c.GetImage()), f) {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b *pulsev1.Container) int {
		switch m.sortBy {
		case sortState:
			if c := cmp.Compare(stateRank(a.GetState()), stateRank(b.GetState())); c != 0 {
				return c
			}
		case sortImage:
			if c := strings.Compare(a.GetImage(), b.GetImage()); c != 0 {
				return c
			}
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	return out
}

// stateRank puts containers that need attention first.
func stateRank(s pulsev1.ContainerState) int {
	switch s {
	case pulsev1.ContainerState_CONTAINER_STATE_DEAD, pulsev1.ContainerState_CONTAINER_STATE_RESTARTING:
		return 0
	case pulsev1.ContainerState_CONTAINER_STATE_RUNNING:
		return 1
	case pulsev1.ContainerState_CONTAINER_STATE_PAUSED, pulsev1.ContainerState_CONTAINER_STATE_CREATED:
		return 2
	default:
		return 3
	}
}
