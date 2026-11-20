package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/termsafe"
)

// LogRequest is a log stream the user opened with `l` (CLI-13). Endpoint
// is where the node's data came from, as for ActionRequest.
type LogRequest struct {
	Endpoint      string
	NodeID        string
	NodeName      string
	ContainerID   string
	ContainerName string
	Tail          uint32
	Follow        bool
	Since         time.Time // zero = none; set when reopening after the end
	IncludeStdout bool
	IncludeStderr bool
}

// LogStream is an open log stream (the gRPC client stream).
type LogStream interface {
	Recv() (*pulsev1.StreamContainerLogsResponse, error)
}

// LogsFunc opens a log stream; cancelling ctx closes it. The dashboard
// supplies it.
type LogsFunc func(ctx context.Context, req LogRequest) (LogStream, error)

type logOpenedMsg struct {
	gen    int
	stream LogStream
	err    error
}

type logBatchMsg struct {
	gen    int
	stream LogStream
	resp   *pulsev1.StreamContainerLogsResponse
	err    error
}

type lineKind int

const (
	lineLog lineKind = iota
	lineDropped
	lineEnded
	lineError
)

type logLine struct {
	kind      lineKind
	ts        time.Time
	stderr    bool
	text      string // sanitized (SGR only)
	plain     string // lower-cased text without styling, for search
	truncated bool
}

type logState int

const (
	logConnecting logState = iota
	logStreaming
	logEnded
	logFailed
)

// logView is the full-screen log viewer. Scrolling is measured in log
// lines from the bottom of the (filtered) list: offset 0 is the newest.
type logView struct {
	req    LogRequest
	gen    int
	cancel context.CancelFunc
	state  logState
	tty    bool

	lines []logLine
	limit int

	follow   bool
	offset   int
	unseen   int // lines that arrived while paused
	wrap     bool
	stamps   bool
	errsOnly bool

	searching bool
	query     string
	match     int // index into lines of the current match, -1 = none
}

// openLogs starts the log viewer for the selected container.
func (m *Model) openLogs() tea.Cmd {
	list := m.containers()
	e := m.nodes[m.selected]
	if e == nil || len(list) == 0 || m.cursor >= len(list) {
		return nil
	}
	if m.opts.Logs == nil {
		m.showToast("Container logs are not available here")
		return nil
	}
	if info := m.states[e.endpoint].Info; info != nil && !info.GetLogsEnabled() {
		m.showToast("Logs are disabled on " + e.endpoint + " (logs.enabled)")
		return nil
	}
	c := list[m.cursor]
	limit := m.opts.LogBufferLines
	if limit <= 0 {
		limit = 5000
	}
	m.logs = &logView{
		req: LogRequest{
			Endpoint:      e.endpoint,
			NodeID:        e.snap.GetNodeId(),
			NodeName:      displayName(e.snap),
			ContainerID:   c.GetId(),
			ContainerName: c.GetName(),
			Tail:          m.opts.LogTail,
			Follow:        true,
		},
		limit:  limit,
		follow: true,
		match:  -1,
	}
	return m.startLogStream()
}

// startLogStream opens (or reopens) the stream for the current view. Each
// stream gets a new generation so messages from a closed one are ignored.
func (m *Model) startLogStream() tea.Cmd {
	lv := m.logs
	if lv.cancel != nil {
		lv.cancel()
	}
	m.logGen++
	gen := m.logGen
	ctx, cancel := context.WithCancel(context.Background())
	lv.gen, lv.cancel, lv.state = gen, cancel, logConnecting
	open, req := m.opts.Logs, lv.req
	return func() tea.Msg {
		stream, err := open(ctx, req)
		return logOpenedMsg{gen: gen, stream: stream, err: err}
	}
}

func recvLogs(gen int, stream LogStream) tea.Cmd {
	return func() tea.Msg {
		resp, err := stream.Recv()
		return logBatchMsg{gen: gen, stream: stream, resp: resp, err: err}
	}
}

func (m *Model) closeLogs() {
	if m.logs != nil && m.logs.cancel != nil {
		m.logs.cancel()
	}
	m.logs = nil
}

func (m *Model) handleLogOpened(msg logOpenedMsg) tea.Cmd {
	lv := m.logs
	if lv == nil || msg.gen != lv.gen {
		return nil
	}
	if msg.err != nil {
		m.endLogStream(msg.err)
		return nil
	}
	return recvLogs(msg.gen, msg.stream)
}

func (m *Model) handleLogBatch(msg logBatchMsg) tea.Cmd {
	lv := m.logs
	if lv == nil || msg.gen != lv.gen {
		return nil
	}
	if msg.err != nil {
		m.endLogStream(msg.err)
		return nil
	}
	lv.state = logStreaming
	lv.tty = msg.resp.GetTty()
	var add []logLine
	if n := msg.resp.GetDroppedLines(); n > 0 {
		add = append(add, logLine{kind: lineDropped, text: fmt.Sprintf("··· %d lines dropped ···", n)})
	}
	for _, e := range msg.resp.GetEntries() {
		add = append(add, toLogLine(e))
	}
	lv.append(add)
	return recvLogs(msg.gen, msg.stream)
}

func (m *Model) endLogStream(err error) {
	lv := m.logs
	switch {
	case errors.Is(err, io.EOF):
		lv.state = logEnded
		text := "— end of log —"
		if lv.req.Follow {
			text = "— container stopped, stream ended (f to reopen) —"
		}
		lv.append([]logLine{{kind: lineEnded, text: text}})
	case status.Code(err) == codes.Canceled:
		lv.state = logEnded
	default:
		lv.state = logFailed
		lv.append([]logLine{{kind: lineError, text: "✗ " + client.Describe(err) + " (f to retry)"}})
	}
}

func toLogLine(e *pulsev1.LogEntry) logLine {
	text := termsafe.Sanitize(e.GetLine())
	l := logLine{
		stderr:    e.GetStream() == pulsev1.LogStream_LOG_STREAM_STDERR,
		text:      text,
		plain:     strings.ToLower(ansi.Strip(text)),
		truncated: e.GetTruncated(),
	}
	if e.GetTimestamp() != nil {
		l.ts = e.GetTimestamp().AsTime()
	}
	return l
}

// append adds lines, drops the oldest beyond the buffer limit, and keeps a
// paused view on the same lines.
func (lv *logView) append(add []logLine) {
	if len(add) == 0 {
		return
	}
	lv.lines = append(lv.lines, add...)
	if over := len(lv.lines) - lv.limit; over > 0 {
		clear(lv.lines[:over])
		lv.lines = lv.lines[over:]
		if lv.match -= over; lv.match < 0 {
			lv.match = -1
		}
	}
	if !lv.follow {
		for _, l := range add {
			if lv.shows(l) {
				lv.offset++
				lv.unseen++
			}
		}
	}
	lv.clampOffset()
}

func (lv *logView) shows(l logLine) bool {
	return !lv.errsOnly || l.stderr || l.kind != lineLog
}

// visible returns the indexes of lines that pass the stderr filter.
func (lv *logView) visible() []int {
	out := make([]int, 0, len(lv.lines))
	for i, l := range lv.lines {
		if lv.shows(l) {
			out = append(out, i)
		}
	}
	return out
}

func (lv *logView) clampOffset() {
	n := 0
	for _, l := range lv.lines {
		if lv.shows(l) {
			n++
		}
	}
	lv.offset = max(0, min(lv.offset, n-1))
	if lv.offset == 0 {
		lv.unseen = 0
	}
}

func (lv *logView) scroll(delta int) {
	lv.offset += delta
	lv.clampOffset()
	// Scrolling up pauses follow; scrolling back to the bottom resumes it.
	lv.follow = lv.offset == 0
}

// lastTimestamp is where a reopened stream continues from.
func (lv *logView) lastTimestamp() time.Time {
	for i := len(lv.lines) - 1; i >= 0; i-- {
		if !lv.lines[i].ts.IsZero() {
			return lv.lines[i].ts
		}
	}
	return time.Time{}
}

// find moves to the next match of the query: older (up) when dir < 0,
// newer (down) when dir > 0, starting from the current match or, without
// one, from the bottom of the view.
func (lv *logView) find(dir int) bool {
	q := strings.ToLower(lv.query)
	if q == "" {
		return false
	}
	vis := lv.visible()
	if len(vis) == 0 {
		return false
	}
	pos := len(vis) - 1 - lv.offset // view bottom
	if lv.match >= 0 {
		for i, idx := range vis {
			if idx == lv.match {
				pos = i + dir
				break
			}
		}
	}
	for p := pos; p >= 0 && p < len(vis); p += dir {
		if strings.Contains(lv.lines[vis[p]].plain, q) {
			lv.match = vis[p]
			lv.offset = len(vis) - 1 - p
			lv.follow = lv.offset == 0
			lv.unseen = 0
			return true
		}
	}
	return false
}

func (m *Model) handleLogKey(k tea.KeyPressMsg) tea.Cmd {
	lv := m.logs
	key := k.String()

	if lv.searching {
		switch key {
		case "esc":
			lv.searching, lv.query = false, ""
		case "enter":
			lv.searching = false
			lv.match = -1
			if !lv.find(-1) {
				m.showToast("No match for " + lv.query)
			}
		case "backspace":
			if r := []rune(lv.query); len(r) > 0 {
				lv.query = string(r[:len(r)-1])
			}
		case "ctrl+c":
			return tea.Quit
		default:
			if k.Text != "" {
				lv.query += k.Text
			}
		}
		return nil
	}

	page := max(m.logRows()-1, 1)
	switch key {
	case "ctrl+c":
		return tea.Quit
	case "esc", "q":
		m.closeLogs()
	case "?":
		m.help = true
	case "f":
		if lv.state == logEnded || lv.state == logFailed {
			return m.reopenLogs()
		}
		lv.follow = !lv.follow
		if lv.follow {
			lv.offset, lv.unseen = 0, 0
		}
	case "up", "k":
		lv.scroll(1)
	case "down", "j":
		lv.scroll(-1)
	case "pgup":
		lv.scroll(page)
	case "pgdown":
		lv.scroll(-page)
	case "g", "home":
		lv.scroll(len(lv.lines))
	case "G", "end":
		lv.offset, lv.unseen, lv.follow = 0, 0, true
	case "/":
		lv.searching, lv.query = true, ""
	case "n":
		if !lv.find(-1) {
			m.showToast("No older match")
		}
	case "N":
		if !lv.find(1) {
			m.showToast("No newer match")
		}
	case "w":
		lv.wrap = !lv.wrap
	case "t":
		lv.stamps = !lv.stamps
	case "e":
		if lv.tty {
			m.showToast("TTY container: stdout and stderr are not separated")
			return nil
		}
		lv.errsOnly = !lv.errsOnly
		lv.offset, lv.unseen, lv.follow = 0, 0, true
	case "c":
		lv.lines, lv.offset, lv.unseen, lv.match = nil, 0, 0, -1
	}
	return nil
}

// reopenLogs starts a new stream after the old one ended, continuing just
// after the last line received so nothing is shown twice.
func (m *Model) reopenLogs() tea.Cmd {
	lv := m.logs
	lv.req.Follow = true
	if ts := lv.lastTimestamp(); !ts.IsZero() {
		lv.req.Since = ts.Add(time.Nanosecond)
		lv.req.Tail = 5000 // the agent clamps to logs.max_tail
	}
	lv.follow, lv.offset, lv.unseen = true, 0, 0
	return m.startLogStream()
}

// logRows is how many log rows fit in the body: box border and title.
func (m *Model) logRows() int {
	return max(max(m.height, 6)-2-3, 1)
}

func (m *Model) renderLogView(w, h int) string {
	lv := m.logs
	inner := max(w-2, 1)
	rows := max(h-3, 1)
	return box(m.logTitle(inner), lv.render(inner, rows), w, h, true)
}

func (m *Model) logTitle(w int) string {
	lv := m.logs
	parts := []string{styleTitle.Render(lv.req.ContainerName) + styleFaint.Render(" @ "+lv.req.NodeName)}
	switch lv.state {
	case logConnecting:
		parts = append(parts, fg(colCyan).Render("⟳ connecting"))
	case logEnded:
		parts = append(parts, styleFaint.Render("■ ended"))
	case logFailed:
		parts = append(parts, fg(colRed).Render("✗ failed"))
	default:
		if lv.follow {
			parts = append(parts, fg(colGreen).Render("● following"))
		} else {
			p := "⏸ paused"
			if lv.unseen > 0 {
				p += fmt.Sprintf(" · %d new", lv.unseen)
			}
			parts = append(parts, fg(colYellow).Render(p))
		}
	}
	var flags []string
	if lv.tty {
		flags = append(flags, "tty")
	}
	if lv.errsOnly {
		flags = append(flags, "stderr only")
	}
	if lv.wrap {
		flags = append(flags, "wrap")
	}
	if lv.stamps {
		flags = append(flags, "time")
	}
	if lv.query != "" && !lv.searching {
		flags = append(flags, "/"+lv.query)
	}
	if len(flags) > 0 {
		parts = append(parts, styleFaint.Render(strings.Join(flags, " · ")))
	}
	return fit(strings.Join(parts, "  "), w)
}

// render returns exactly the rows to show, newest at the bottom, ending
// offset lines above the newest visible line.
func (lv *logView) render(w, rows int) []string {
	vis := lv.visible()
	if len(vis) == 0 {
		msg := "waiting for log lines…"
		switch lv.state {
		case logConnecting:
			msg = "connecting…"
		case logEnded:
			msg = "no log lines"
		}
		return []string{styleFaint.Render(msg)}
	}
	var out []string // built bottom-up, reversed at the end
	for p := len(vis) - 1 - lv.offset; p >= 0 && len(out) < rows; p-- {
		segs := lv.renderLine(vis[p], w)
		for i := len(segs) - 1; i >= 0 && len(out) < rows; i-- {
			out = append(out, segs[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out // short logs start at the top, like a terminal
}

// renderLine turns one log line into one row, or several when wrapping.
func (lv *logView) renderLine(idx, w int) []string {
	l := lv.lines[idx]
	switch l.kind {
	case lineDropped:
		return []string{fg(colYellow).Render(fit(l.text, w))}
	case lineEnded:
		return []string{styleFaint.Render(fit(l.text, w))}
	case lineError:
		return []string{fg(colRed).Render(fit(l.text, w))}
	}

	gutter := " "
	if l.stderr {
		gutter = fg(colRed).Render("▍")
	}
	prefix := gutter
	if lv.stamps {
		stamp := "            "
		if !l.ts.IsZero() {
			stamp = l.ts.Local().Format("15:04:05.000")
		}
		prefix += styleFaint.Render(stamp) + " "
	}
	text := l.text
	if l.truncated {
		text += styleFaint.Render(" [truncated]")
	}
	if idx == lv.match {
		text = styleSel.Render(ansi.Strip(text))
	}
	width := max(w-ansi.StringWidth(prefix), 4)

	if !lv.wrap {
		return []string{prefix + endStyle(fit(text, width))}
	}
	segs := strings.Split(ansi.Wrap(text, width, ""), "\n")
	pad := strings.Repeat(" ", ansi.StringWidth(prefix))
	out := make([]string, len(segs))
	for i, s := range segs {
		p := pad
		if i == 0 {
			p = prefix
		}
		out[i] = p + endStyle(fit(s, width))
	}
	return out
}

// endStyle resets SGR at the end of a row so a log line's colors never
// spill into the panel border.
func endStyle(s string) string {
	if strings.IndexByte(s, 0x1b) >= 0 {
		return s + "\x1b[0m"
	}
	return s
}

func (m *Model) logFooter(w int) string {
	lv := m.logs
	if lv.searching {
		return fit(fg(colCyan).Render("Search: ")+lv.query+"█"+styleFaint.Render("   enter find · esc cancel"), w)
	}
	if m.toast != "" && m.now.Before(m.toastUntil) {
		return fit(fg(colYellow).Render(m.toast), w)
	}
	hints := "f follow · ↑↓ scroll · g/G top/end · / search · n/N older/newer · w wrap · t time · e stderr · c clear · esc back"
	if w < mediumWidth {
		hints = "f follow · / search · ? help · esc back"
	}
	return fit(styleFaint.Render(hints), w)
}

var logHelpRows = [][2]string{
	{"f", "follow on/off (reopens the stream after it ended)"},
	{"↑ ↓ / j k", "scroll one line (pauses follow; back at the bottom resumes it)"},
	{"pgup pgdown", "scroll one page"},
	{"g / G", "oldest line / newest line and follow"},
	{"/", "search (case-insensitive); n older match, N newer match"},
	{"w", "wrap long lines"},
	{"t", "show timestamps (local time)"},
	{"e", "stderr only / all (not for TTY containers)"},
	{"c", "clear the screen buffer"},
	{"esc / q", "back to the dashboard (closes the stream)"},
	{"?", "close this help"},
}
