package tui

import (
	"fmt"
	"image/color"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

// Layout breakpoints (CLI-10).
const (
	fullWidth    = 100 // sidebar + panels
	mediumWidth  = 80  // node tab bar + panels
	sidebarWidth = 26
)

func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "ServerPulse"
	return v
}

func (m *Model) render() string {
	w, h := max(m.width, 20), max(m.height, 6)
	bodyH := h - 2

	var body string
	switch {
	case m.help:
		body = m.renderHelp(w, bodyH)
	case m.logs != nil:
		body = m.renderLogView(w, bodyH)
	case len(m.nodes) == 0:
		body = m.renderEmpty(w, bodyH)
	case w >= fullWidth:
		body = m.renderFull(w, bodyH)
	case w >= mediumWidth:
		body = m.renderMedium(w, bodyH)
	default:
		body = m.renderCompact(w, bodyH)
	}
	return m.renderHeader(w) + "\n" + fixHeight(body, bodyH) + "\n" + m.renderFooter(w)
}

// fixHeight pads or cuts a block to exactly h lines.
func fixHeight(s string, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// box draws a rounded box of exactly w×h cells with title as its first
// line. The focused panel gets a highlighted border.
func box(title string, lines []string, w, h int, focused bool) string {
	inner := max(w-2, 1)
	rows := max(h-2, 0)
	content := make([]string, 0, rows)
	if title != "" && rows > 0 {
		content = append(content, fit(title, inner))
	}
	for _, l := range lines {
		if len(content) >= rows {
			break
		}
		content = append(content, fit(l, inner))
	}
	for len(content) < rows {
		content = append(content, strings.Repeat(" ", inner))
	}
	border := colGray
	if focused {
		border = colCyan
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Render(strings.Join(content, "\n"))
}

func (m *Model) renderHeader(w int) string {
	parts := []string{styleBold.Render("ServerPulse")}
	for _, name := range m.opts.Endpoints {
		st, ok := m.states[name]
		label := "connecting"
		col := colGray
		if ok {
			label = st.State.String()
			switch st.State {
			case client.StateConnected:
				col = colGreen
			case client.StateReconnecting:
				col = colYellow
				label = fmt.Sprintf("reconnecting (%d)", st.Attempt)
			case client.StateAuthFailed:
				col = colRed
			}
		}
		part := fg(col).Render("● ") + name + " " + styleFaint.Render(label)
		if api := m.apiMismatch(name); api != "" {
			part += fg(colYellow).Bold(true).Render(" ⚠ api " + api + "≠" + m.opts.APIVersion)
		}
		parts = append(parts, part)
	}
	left := strings.Join(parts, "  ")
	clock := styleFaint.Render(m.now.Format("15:04:05"))
	gap := w - lipgloss.Width(left) - lipgloss.Width(clock)
	if gap < 1 {
		return fit(left, w)
	}
	return left + strings.Repeat(" ", gap) + clock
}

func (m *Model) renderFooter(w int) string {
	if m.logs != nil {
		return m.logFooter(w)
	}
	if m.filtering {
		return fit(fg(colCyan).Render("Filter: ")+m.filter+"█"+styleFaint.Render("   enter apply · esc clear"), w)
	}
	if line, ok := m.actionFooter(); ok {
		return fit(line, w)
	}
	if m.toast != "" && m.now.Before(m.toastUntil) {
		return fit(fg(colYellow).Render(m.toast), w)
	}
	// Direct mode replaces the key hints: it is the one thing the user must
	// not miss (CLI-12), and the footer is the only line every layout has.
	if eps := m.directEndpoints(); len(eps) > 0 {
		banner := fg(colYellow).Bold(true).Render("MASTER DOWN — direct mode (" + strings.Join(eps, ", ") + ")")
		return fit(banner+styleFaint.Render("  R reconnect · ? help · q quit"), w)
	}
	hints := "1-9/[ ] node · tab panel · ↑↓ move · / filter · o sort · l logs · R reconnect · ? help · q quit"
	if w < mediumWidth {
		hints = "[ ] node · tab panel · ? help · q quit"
	}
	return fit(styleFaint.Render(hints), w)
}

func (m *Model) renderFull(w, h int) string {
	nodes := box(styleTitle.Render("Nodes"), m.nodeListLines(sidebarWidth-2), sidebarWidth, h, m.focus == panelNodes)
	return lipgloss.JoinHorizontal(lipgloss.Top, nodes, m.renderRight(w-sidebarWidth, h))
}

func (m *Model) renderMedium(w, h int) string {
	return m.nodeTabs(w) + "\n" + m.renderRight(w, h-1)
}

// renderRight stacks the resource panel above the container table.
func (m *Model) renderRight(w, h int) string {
	n := m.nodes[m.selected]
	resLines := m.resourceLines(n, w-2)
	resH := max(min(len(resLines)+3, h-6), 3) // +1 title, +2 border; keep ≥ 6 rows for containers
	res := box(m.resourceTitle(n), resLines, w, resH, m.focus == panelResources)
	cont := box(m.containerTitle(n), m.containerLines(w-2, max(h-resH-3, 1)), w, max(h-resH, 3), m.focus == panelContainers)
	return res + "\n" + cont
}

// renderCompact shows one panel at a time for phone-sized terminals; tab
// switches between nodes, resources and containers.
func (m *Model) renderCompact(w, h int) string {
	n := m.nodes[m.selected]
	var body string
	switch m.focus {
	case panelNodes:
		body = box(styleTitle.Render("Nodes"), m.nodeListLines(w-2), w, h-1, true)
	case panelResources:
		body = box(m.resourceTitle(n), m.resourceLines(n, w-2), w, h-1, true)
	default:
		body = box(m.containerTitle(n), m.containerLines(w-2, h-4), w, h-1, true)
	}
	return m.nodeTabs(w) + "\n" + body
}

func (m *Model) nodeTabs(w int) string {
	order := m.nodeOrder()
	var parts []string
	for i, id := range order {
		e := m.nodes[id]
		label := fmt.Sprintf("%d %s", i+1, displayName(e.snap))
		if isDirect(e) {
			label += " ⇢" // short form of the sidebar's "direct" tag
		}
		if m.outdated(e.snap) || storageTrouble(e.snap) {
			label += " ⚠"
		}
		s := statusGlyph(m.status(e)) + " " + label
		if id == m.selected {
			s = styleSel.Render(" " + statusGlyph(m.status(e)) + " " + label + " ")
		}
		parts = append(parts, s)
	}
	return fit(strings.Join(parts, "  "), w)
}

func (m *Model) nodeListLines(w int) []string {
	var lines []string
	for i, id := range m.nodeOrder() {
		e := m.nodes[id]
		marker := " "
		name := fmt.Sprintf("%d %s", i+1, displayName(e.snap))
		if id == m.selected {
			marker = fg(colCyan).Render("▶")
			name = styleBold.Render(name)
		}
		if isDirect(e) {
			name += styleFaint.Render(" direct")
		}
		if m.outdated(e.snap) {
			name += fg(colYellow).Render(" ⚠")
		}
		if storageTrouble(e.snap) {
			name += fg(colRed).Render(" ⚠")
		}
		lines = append(lines, marker+statusGlyph(m.status(e))+" "+name)

		sys := e.snap.GetSystem()
		stats := fmt.Sprintf("   cpu %3.0f%%  mem %3.0f%%", sys.GetCpuPercent(), sys.GetMemPercent())
		// sys is nil before the first sample; the field access is not nil-safe.
		if sys != nil && sys.TemperatureCelsius != nil {
			stats += fmt.Sprintf("  %.0f°", *sys.TemperatureCelsius)
		}
		lines = append(lines, styleFaint.Render(fit(stats, w)))
	}
	return lines
}

func displayName(n *pulsev1.NodeSnapshot) string {
	if n.GetDisplayName() != "" {
		return n.GetDisplayName()
	}
	return n.GetNodeId()
}

func (m *Model) resourceTitle(e *nodeEntry) string {
	if e == nil {
		return ""
	}
	n := e.snap
	parts := []string{styleTitle.Render(displayName(n))}
	if h := n.GetHost(); h != nil {
		parts = append(parts, strings.TrimSpace(h.GetOs()+" "+h.GetArch()))
	}
	if v := n.GetHost().GetAgentVersion(); v != "" {
		if m.outdated(n) {
			parts = append(parts, fg(colYellow).Render(v+" ⚠ outdated"))
		} else {
			parts = append(parts, styleFaint.Render(v))
		}
	}
	if up := n.GetSystem().GetUptimeSeconds(); up > 0 {
		parts = append(parts, "up "+humanDuration(secs(up)))
	}
	if sys := n.GetSystem(); sys != nil && sys.TemperatureCelsius != nil {
		t := sys.TemperatureCelsius
		parts = append(parts, fg(tempColor(*t)).Render(fmt.Sprintf("%.0f°C", *t)))
	}
	return strings.Join(parts, styleFaint.Render(" · "))
}

func (m *Model) resourceLines(e *nodeEntry, w int) []string {
	if e == nil {
		return nil
	}
	var lines []string
	switch st := m.status(e); st {
	case pulsev1.NodeStatus_NODE_STATUS_STALE:
		lines = append(lines, fg(colYellow).Render("◐ stale — last update "+humanDuration(m.now.Sub(e.received))+" ago"))
	case pulsev1.NodeStatus_NODE_STATUS_OFFLINE:
		lines = append(lines, fg(colRed).Render("○ offline — last seen "+humanDuration(m.now.Sub(e.received))+" ago"))
	}
	if msg := e.snap.GetError(); msg != "" {
		lines = append(lines, fg(colRed).Render("! "+msg))
	}

	sys := e.snap.GetSystem()
	if sys == nil {
		return append(lines, styleFaint.Render("waiting for first sample…"))
	}

	// Narrow terminals drop the right-hand details and keep bar + percent.
	wide := w >= 60
	labelW := 6
	for _, d := range sys.GetDisks() {
		labelW = max(labelW, len([]rune(d.GetMountpoint()))+1)
	}
	labelW = min(labelW, 18, max(w/4, 6))
	row := func(label string, pct float64, detail string) string {
		label = fitLeft(label, labelW-1)
		suffix := fmt.Sprintf(" %5.1f%%", pct)
		if wide && detail != "" {
			suffix += "  " + styleFaint.Render(detail)
		}
		barW := max(w-labelW-lipgloss.Width(suffix)-1, 4)
		if wide {
			barW = max(min(barW, w/2), 4)
		}
		return fit(label, labelW) + gauge(barW, pct) + suffix
	}

	hist := m.history[e.snap.GetNodeId()]
	cpuDetail := fmt.Sprintf("load %.2f %.2f %.2f", sys.GetLoad1(), sys.GetLoad5(), sys.GetLoad15())
	if wide && hist != nil && hist.cpu.len > 1 {
		cpuDetail += "  " + sparkline(hist.cpu.values(), 100, 12)
	}
	lines = append(lines, row("CPU", sys.GetCpuPercent(), cpuDetail))
	lines = append(lines, row("RAM", sys.GetMemPercent(),
		humanBytes(sys.GetMemUsedBytes())+" / "+humanBytes(sys.GetMemTotalBytes())))
	if total := sys.GetSwapTotalBytes(); total > 0 {
		lines = append(lines, row("SWAP", float64(sys.GetSwapUsedBytes())/float64(total)*100,
			humanBytes(sys.GetSwapUsedBytes())+" / "+humanBytes(total)))
	}
	for _, d := range sys.GetDisks() {
		lines = append(lines, row(d.GetMountpoint(), d.GetUsedPercent(),
			humanBytes(d.GetUsedBytes())+" / "+humanBytes(d.GetTotalBytes())))
	}
	for i, n := range sys.GetNet() {
		netLine := fit("NET", labelW) + fit(n.GetName(), 12) +
			fg(colGreen).Render("↓ ") + fit(humanRate(n.GetRxBytesPerSec()), 10) +
			fg(colBlue).Render("↑ ") + humanRate(n.GetTxBytesPerSec())
		if i == 0 && wide && hist != nil && hist.net.len > 1 {
			netLine += "  " + styleFaint.Render(sparkline(hist.net.values(), 0, 12))
		}
		lines = append(lines, fit(netLine, w))
	}
	return append(lines, storageLines(e.snap.GetStorage(), labelW, wide)...)
}

// storageLines is the agent's own storage (STOR-09):
// "STORE /mnt/hdd/serverpulse  120M / 512M  ● OK", plus the reason when it
// is not OK.
func storageLines(st *pulsev1.StorageStatus, labelW int, wide bool) []string {
	if st == nil || st.GetState() == pulsev1.StorageState_STORAGE_STATE_UNSPECIFIED {
		return nil // an agent from before the storage layer
	}
	label, col := storageLabel(st.GetState())
	line := fit("STORE", labelW) + fg(col).Render("● "+label)
	usage := humanBytes(st.GetUsedBytes()) + " / " + humanBytes(st.GetQuotaBytes())
	if wide {
		line += "  " + usage + "  " + styleFaint.Render(st.GetDataDir())
	} else {
		line += "  " + usage
	}
	if b := st.GetBufferedBytes(); b > 0 {
		line += fg(colYellow).Render("  " + humanBytes(b) + " in RAM")
	}
	if d := st.GetDroppedEntries(); d > 0 {
		line += styleFaint.Render(fmt.Sprintf("  %d dropped", d))
	}
	lines := []string{line}
	if msg := st.GetMessage(); msg != "" && st.GetState() != pulsev1.StorageState_STORAGE_STATE_OK {
		lines = append(lines, fit("", labelW)+fg(col).Render(msg))
	}
	return lines
}

func storageLabel(s pulsev1.StorageState) (string, color.Color) {
	switch s {
	case pulsev1.StorageState_STORAGE_STATE_OK:
		return "OK", colGreen
	case pulsev1.StorageState_STORAGE_STATE_LOW_SPACE:
		return "LOW SPACE", colYellow
	case pulsev1.StorageState_STORAGE_STATE_QUOTA_REACHED:
		return "QUOTA", colYellow
	case pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE:
		return "UNAVAILABLE", colRed
	default:
		return "ERROR", colRed
	}
}

// storageTrouble is the sidebar badge condition (STOR-09).
func storageTrouble(n *pulsev1.NodeSnapshot) bool {
	switch n.GetStorage().GetState() {
	case pulsev1.StorageState_STORAGE_STATE_LOW_SPACE, pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE, pulsev1.StorageState_STORAGE_STATE_ERROR:
		return true
	}
	return false
}

func (m *Model) containerTitle(e *nodeEntry) string {
	if e == nil {
		return ""
	}
	all := e.snap.GetContainers()
	running := 0
	for _, c := range all {
		if c.GetState() == pulsev1.ContainerState_CONTAINER_STATE_RUNNING {
			running++
		}
	}
	title := styleTitle.Render("Containers") + styleFaint.Render(fmt.Sprintf("  %d/%d running · sort: %s", running, len(all), m.sortBy))
	if m.filter != "" {
		title += fg(colYellow).Render("  filter: " + m.filter)
	}
	return title
}

type column struct {
	title string
	width int // 0 = take the remaining space
	cell  func(c *pulsev1.Container) string
}

func (m *Model) columns(w int) []column {
	name := column{"NAME", 0, func(c *pulsev1.Container) string { return c.GetName() }}
	state := column{"STATE", 11, func(c *pulsev1.Container) string {
		label, col := stateLabel(c.GetState())
		return fg(col).Render(label)
	}}
	health := column{"HEALTH", 10, func(c *pulsev1.Container) string { return healthStyle(c.GetHealth()).Render(c.GetHealth()) }}
	image := column{"IMAGE", 0, func(c *pulsev1.Container) string { return styleFaint.Render(c.GetImage()) }}
	// HEALTH has its own column, so drop Docker's "(healthy)" suffix here.
	status := column{"STATUS", 22, func(c *pulsev1.Container) string {
		s := c.GetStatusText()
		for _, suffix := range []string{" (healthy)", " (unhealthy)", " (health: starting)"} {
			s = strings.TrimSuffix(s, suffix)
		}
		return s
	}}

	switch {
	case w >= 90:
		name.width = 26
		return []column{name, state, health, status, image}
	case w >= 60:
		name.width = 24
		return []column{name, state, health, image}
	default:
		return []column{name, state}
	}
}

func (m *Model) containerLines(w, rows int) []string {
	e := m.nodes[m.selected]
	if e == nil {
		return nil
	}
	if msg := e.snap.GetDockerError(); msg != "" {
		return []string{fg(colRed).Render("Docker: " + msg)}
	}
	list := m.containers()
	if len(list) == 0 {
		if m.filter != "" {
			return []string{styleFaint.Render("no containers match the filter")}
		}
		return []string{styleFaint.Render("no containers")}
	}

	cols := m.columns(w - 2)
	fixed := 0
	for _, c := range cols {
		fixed += c.width + 1
	}
	flex := 0
	for _, c := range cols {
		if c.width == 0 {
			flex++
		}
	}
	flexW := max((w-2-fixed)/max(flex, 1), 6)
	widthOf := func(c column) int {
		if c.width == 0 {
			return flexW
		}
		return c.width
	}

	var header []string
	for _, c := range cols {
		header = append(header, fit(c.title, widthOf(c)))
	}
	lines := []string{"  " + styleFaint.Bold(true).Render(strings.Join(header, " "))}

	// Keep the cursor inside the visible window.
	visible := max(rows-1, 1)
	m.cursor = max(0, min(m.cursor, len(list)-1))
	if m.cursor < m.scroll {
		m.scroll = m.cursor
	}
	if m.cursor >= m.scroll+visible {
		m.scroll = m.cursor - visible + 1
	}
	m.scroll = max(0, min(m.scroll, max(len(list)-visible, 0)))

	for i, c := range list[m.scroll:min(len(list), m.scroll+visible)] {
		idx := m.scroll + i
		var cells []string
		for _, col := range cols {
			cells = append(cells, fit(col.cell(c), widthOf(col)))
		}
		row := strings.Join(cells, " ")
		marker := "  "
		if idx == m.cursor {
			marker = fg(colCyan).Render("▶ ")
			if m.focus == panelContainers {
				row = styleBold.Render(row)
			}
		}
		lines = append(lines, marker+row)
	}
	if more := len(list) - (m.scroll + visible); more > 0 {
		lines[len(lines)-1] = styleFaint.Render(fmt.Sprintf("  … %d more", more+1))
	}
	return lines
}

func (m *Model) renderEmpty(w, h int) string {
	lines := []string{styleBold.Render("Waiting for data…"), ""}
	for _, name := range m.opts.Endpoints {
		st, ok := m.states[name]
		switch {
		case !ok:
			lines = append(lines, name+": connecting")
		case st.State == client.StateAuthFailed:
			lines = append(lines, fg(colRed).Render(name+": token rejected")+
				styleFaint.Render(" (check the token in "+m.opts.ConfigPath+", then press R)"))
		case st.Err != nil:
			lines = append(lines, fg(colYellow).Render(name+": "+st.State.String())+styleFaint.Render(" — "+client.Describe(st.Err)))
		default:
			lines = append(lines, name+": "+st.State.String())
		}
	}
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, strings.Join(lines, "\n"))
}

var helpRows = [][2]string{
	{"1-9", "select node"},
	{"[  ]", "previous / next node"},
	{"tab / shift+tab", "switch panel (one panel at a time on narrow screens)"},
	{"↑ ↓ / j k", "move in the focused panel"},
	{"pgup pgdown g G", "page / jump in the container list"},
	{"/", "filter containers by name or image (esc clears)"},
	{"o", "change container sort"},
	{"s x r", "start / stop / restart the selected container (stop & restart ask y/N)"},
	{"l / enter", "open the selected container's logs"},
	{"R", "reconnect all endpoints (and direct workers) now"},
	{"?", "close this help"},
	{"q / ctrl+c", "quit"},
}

func (m *Model) renderHelp(w, h int) string {
	rows, title := helpRows, "Keys"
	if m.logs != nil {
		rows, title = logHelpRows, "Log view keys"
	}
	keyW := 0
	for _, r := range rows {
		keyW = max(keyW, len(r[0]))
	}
	lines := []string{""}
	for _, r := range rows {
		lines = append(lines, "  "+fg(colCyan).Render(fit(r[0], keyW))+"   "+r[1])
	}
	return box(styleTitle.Render(title), lines, w, min(h, len(lines)+3), true)
}
