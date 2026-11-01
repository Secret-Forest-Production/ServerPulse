package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

type recv struct {
	resp *pulsev1.StreamContainerLogsResponse
	err  error
}

// fakeStream returns queued responses, then io.EOF.
type fakeStream struct{ queue []recv }

func (f *fakeStream) Recv() (*pulsev1.StreamContainerLogsResponse, error) {
	if len(f.queue) == 0 {
		return nil, io.EOF
	}
	r := f.queue[0]
	f.queue = f.queue[1:]
	return r.resp, r.err
}

type fakeLogs struct {
	reqs    []LogRequest
	ctxs    []context.Context
	streams []*fakeStream
	err     error
}

func (f *fakeLogs) open(ctx context.Context, req LogRequest) (LogStream, error) {
	f.reqs = append(f.reqs, req)
	f.ctxs = append(f.ctxs, ctx)
	if f.err != nil {
		return nil, f.err
	}
	s := f.streams[0]
	f.streams = f.streams[1:]
	return s, nil
}

func entry(line string, stderr bool, at time.Time) *pulsev1.LogEntry {
	s := pulsev1.LogStream_LOG_STREAM_STDOUT
	if stderr {
		s = pulsev1.LogStream_LOG_STREAM_STDERR
	}
	return &pulsev1.LogEntry{Line: line, Stream: s, Timestamp: timestamppb.New(at)}
}

func batch(entries ...*pulsev1.LogEntry) recv {
	return recv{resp: &pulsev1.StreamContainerLogsResponse{Entries: entries}}
}

// numbered returns a batch of n stdout lines "line 0".."line n-1".
func numbered(from, n int) recv {
	var es []*pulsev1.LogEntry
	for i := from; i < from+n; i++ {
		es = append(es, entry(fmt.Sprintf("line %d", i), false, t0.Add(time.Duration(i)*time.Second)))
	}
	return batch(es...)
}

// logModel opens the log viewer on immich-machine-learning (stb-1).
func logModel(t *testing.T, streams ...*fakeStream) (*Model, *fakeLogs) {
	t.Helper()
	m := newLoadedModel(t)
	f := &fakeLogs{streams: streams}
	m.opts.Logs = f.open
	m.opts.LogTail = 200
	m.opts.LogBufferLines = 5000
	m.now = t0
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	press(m, "1")
	return m, f
}

// pump runs cmd and feeds results back until no command is left or n
// steps ran (each step is one Recv).
func pump(m *Model, cmd tea.Cmd, n int) {
	for i := 0; i < n && cmd != nil; i++ {
		_, cmd = m.Update(cmd())
	}
}

func screen(m *Model) string { return ansi.Strip(m.render()) }

func TestLogViewOpensAndSanitizes(t *testing.T) {
	m, f := logModel(t, &fakeStream{queue: []recv{
		{resp: &pulsev1.StreamContainerLogsResponse{}}, // opener
		batch(entry("hello \x1b]0;pwned\x07world", false, t0), entry("\x1b[31mred\x1b[0m \x1b[2Jcleared", true, t0)),
	}})
	pump(m, pressCmd(m, "l"), 3)

	if m.logs == nil {
		t.Fatal("log view not open")
	}
	req := f.reqs[0]
	if req.Endpoint != "home" || req.NodeID != "stb-1" || req.ContainerName != "immich-machine-learning" || req.Tail != 200 || !req.Follow {
		t.Fatalf("req = %+v", req)
	}
	raw := m.render()
	if strings.Contains(raw, "pwned") || strings.Contains(raw, "\x1b]") || strings.Contains(raw, "\x1b[2J") {
		t.Fatalf("unsafe escape reached the screen: %q", raw)
	}
	out := screen(m)
	for _, want := range []string{"immich-machine-learning @ STB 1", "hello world", "red cleared"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen missing %q:\n%s", want, out)
		}
	}
}

func TestLogViewEndDroppedAndReopen(t *testing.T) {
	first := &fakeStream{queue: []recv{
		numbered(0, 3),
		{resp: &pulsev1.StreamContainerLogsResponse{DroppedLines: 42, Entries: []*pulsev1.LogEntry{entry("after drop", false, t0.Add(time.Minute))}}},
	}}
	second := &fakeStream{queue: []recv{batch(entry("new life", false, t0.Add(2*time.Minute)))}}
	m, f := logModel(t, first, second)
	pump(m, pressCmd(m, "l"), 10)

	out := screen(m)
	for _, want := range []string{"line 2", "··· 42 lines dropped ···", "after drop", "container stopped, stream ended", "■ ended"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen missing %q:\n%s", want, out)
		}
	}

	pump(m, pressCmd(m, "f"), 10)
	if len(f.reqs) != 2 {
		t.Fatalf("f after the end should reopen; %d requests", len(f.reqs))
	}
	if want := t0.Add(time.Minute + time.Nanosecond); !f.reqs[1].Since.Equal(want) {
		t.Fatalf("reopen since = %v, want %v", f.reqs[1].Since, want)
	}
	if !strings.Contains(screen(m), "new life") {
		t.Fatal("reopened stream not shown")
	}
}

func TestLogViewPausedKeepsPosition(t *testing.T) {
	m, _ := logModel(t, &fakeStream{})
	pump(m, pressCmd(m, "l"), 1) // opened; the stream is fed by hand below
	gen := m.logs.gen
	feed := func(r recv) { m.Update(logBatchMsg{gen: gen, stream: &fakeStream{}, resp: r.resp}) }

	feed(numbered(0, 100))
	if !strings.Contains(screen(m), "line 99") {
		t.Fatal("newest line not visible while following")
	}
	press(m, "k", "k", "k")
	if m.logs.follow {
		t.Fatal("scrolling up should pause follow")
	}
	before := screen(m)
	feed(numbered(100, 5))
	after := screen(m)
	if strings.Contains(after, "line 104") {
		t.Fatal("paused view jumped to new lines")
	}
	if !strings.Contains(after, "5 new") {
		t.Fatalf("paused title should count new lines:\n%s", after)
	}
	// The log lines on screen are unchanged (only the title differs).
	if lastLog(before) != lastLog(after) {
		t.Fatalf("view moved: %q → %q", lastLog(before), lastLog(after))
	}
	press(m, "G")
	if !m.logs.follow || !strings.Contains(screen(m), "line 104") {
		t.Fatal("G should jump to the end and follow")
	}
}

func lastLog(s string) string {
	var last string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "line ") {
			last = l
		}
	}
	return last
}

func TestLogViewStderrFilterAndSearch(t *testing.T) {
	m, _ := logModel(t, &fakeStream{queue: []recv{batch(
		entry("starting up", false, t0),
		entry("WARN disk slow", true, t0),
		entry("serving", false, t0),
		entry("warn again", true, t0),
	)}})
	pump(m, pressCmd(m, "l"), 2)

	press(m, "e")
	out := screen(m)
	if strings.Contains(out, "serving") || !strings.Contains(out, "WARN disk slow") || !strings.Contains(out, "stderr only") {
		t.Fatalf("stderr filter:\n%s", out)
	}
	press(m, "e")

	press(m, "/", "w", "a", "r", "n", "enter")
	if m.logs.match < 0 || m.logs.lines[m.logs.match].text != "warn again" {
		t.Fatalf("first match should be the newest: %d", m.logs.match)
	}
	press(m, "n")
	if m.logs.lines[m.logs.match].text != "WARN disk slow" {
		t.Fatal("n should go to the older match (case-insensitive)")
	}
	press(m, "N")
	if m.logs.lines[m.logs.match].text != "warn again" {
		t.Fatal("N should go back to the newer match")
	}
}

func TestLogViewEscClosesAndIgnoresStaleMessages(t *testing.T) {
	m, f := logModel(t, &fakeStream{})
	pump(m, pressCmd(m, "l"), 1)
	gen := m.logs.gen

	press(m, "esc")
	if m.logs != nil {
		t.Fatal("esc should close the log view")
	}
	if f.ctxs[0].Err() == nil {
		t.Fatal("closing the view must cancel the stream")
	}
	// A batch still in flight from the closed stream changes nothing.
	m.Update(logBatchMsg{gen: gen, stream: &fakeStream{}, resp: numbered(0, 1).resp})
	if m.logs != nil {
		t.Fatal("stale batch reopened the view")
	}
	// Dashboard keys work again.
	press(m, "?")
	if !m.help {
		t.Fatal("dashboard keys not restored")
	}
}

func TestLogViewRefusalsAndErrors(t *testing.T) {
	m, f := logModel(t)
	m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected, Info: &pulsev1.AgentInfo{LogsEnabled: false}})
	if pressCmd(m, "l") != nil || m.logs != nil || !strings.Contains(m.toast, "logs.enabled") {
		t.Fatalf("disabled logs should be refused locally: toast %q", m.toast)
	}

	m.apply(client.StateEvent{Endpoint: "home", State: client.StateConnected, Info: &pulsev1.AgentInfo{LogsEnabled: true}})
	f.err = status.Error(codes.ResourceExhausted, "too many log streams on stb-1 (logs.max_streams = 4)")
	pump(m, pressCmd(m, "l"), 2)
	if out := screen(m); !strings.Contains(out, "too many log streams") || !strings.Contains(out, "✗ failed") {
		t.Fatalf("error not shown:\n%s", out)
	}

	m.closeLogs()
	m.opts.Logs = nil
	pressCmd(m, "l")
	if m.logs != nil {
		t.Fatal("no LogsFunc should not open the viewer")
	}
}

func TestLogViewRenderFitsTerminal(t *testing.T) {
	long := strings.Repeat("x", 300) + " \x1b[32mgreen\x1b[0m " + strings.Repeat("日本", 80)
	sizes := []struct{ w, h int }{{140, 40}, {100, 30}, {80, 24}, {60, 20}, {40, 15}, {24, 8}}
	for _, sz := range sizes {
		for _, mode := range []string{"", "w", "t", "wt"} {
			m, _ := logModel(t, &fakeStream{queue: []recv{
				batch(entry(long, true, t0), entry("short", false, t0), &pulsev1.LogEntry{Line: "cut", Truncated: true}),
				{resp: &pulsev1.StreamContainerLogsResponse{DroppedLines: 7}},
			}})
			m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			pump(m, pressCmd(m, "l"), 5)
			for _, k := range mode {
				press(m, string(k))
			}
			for _, extra := range []string{"", "/"} {
				if extra != "" {
					press(m, extra)
				}
				lines := strings.Split(m.render(), "\n")
				if len(lines) != sz.h {
					t.Errorf("%dx%d mode %q: %d lines", sz.w, sz.h, mode, len(lines))
				}
				for i, l := range lines {
					if w := lipgloss.Width(l); w > sz.w {
						t.Errorf("%dx%d mode %q: line %d is %d wide: %q", sz.w, sz.h, mode, i, w, ansi.Strip(l))
					}
				}
			}
		}
	}
}

func TestLogViewBufferLimit(t *testing.T) {
	m, _ := logModel(t, &fakeStream{})
	m.opts.LogBufferLines = 50
	pump(m, pressCmd(m, "l"), 1)
	gen := m.logs.gen
	m.Update(logBatchMsg{gen: gen, stream: &fakeStream{}, resp: numbered(0, 120).resp})
	if n := len(m.logs.lines); n != 50 {
		t.Fatalf("buffer holds %d lines, want 50", n)
	}
	if got := m.logs.lines[0].text; got != "line 70" {
		t.Fatalf("oldest kept line = %q, want line 70", got)
	}
}
