package logs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

type fakeSource struct {
	data []byte
	rc   io.ReadCloser // overrides data
	tty  bool
	err  error
}

func (f *fakeSource) ContainerLogs(context.Context, string, Options) (io.ReadCloser, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}
	if f.rc != nil {
		return f.rc, f.tty, nil
	}
	return io.NopCloser(bytes.NewReader(f.data)), f.tty, nil
}

// muxed builds a non-TTY Docker stream from (stream, text) pairs: each
// frame is an 8-byte header (stream type, 3 zero bytes, big-endian size).
func muxed(t *testing.T, parts ...any) []byte {
	t.Helper()
	var buf bytes.Buffer
	for i := 0; i < len(parts); i += 2 {
		typ := stdcopy.Stdout
		if parts[i].(pulsev1.LogStream) == pulsev1.LogStream_LOG_STREAM_STDERR {
			typ = stdcopy.Stderr
		}
		text := parts[i+1].(string)
		hdr := [8]byte{byte(typ)}
		binary.BigEndian.PutUint32(hdr[4:], uint32(len(text)))
		buf.Write(hdr[:])
		buf.WriteString(text)
	}
	return buf.Bytes()
}

type collector struct {
	mu      sync.Mutex
	batches []*pulsev1.StreamContainerLogsResponse
}

func (c *collector) send(r *pulsev1.StreamContainerLogsResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.batches = append(c.batches, r)
	return nil
}

func (c *collector) entries() []*pulsev1.LogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*pulsev1.LogEntry
	for _, b := range c.batches {
		out = append(out, b.GetEntries()...)
	}
	return out
}

const ts = "2026-11-01T10:00:00.123456789Z "

func TestStreamDemuxesStdoutAndStderr(t *testing.T) {
	src := &fakeSource{data: muxed(t,
		pulsev1.LogStream_LOG_STREAM_STDOUT, ts+"hello\n",
		pulsev1.LogStream_LOG_STREAM_STDERR, ts+"oops\n",
		pulsev1.LogStream_LOG_STREAM_STDOUT, ts+"split ",
		pulsev1.LogStream_LOG_STREAM_STDOUT, "across frames\n",
	)}
	var c collector
	st, err := Stream(context.Background(), src, "abc", Options{Tail: 10, Stdout: true, Stderr: true}, c.send)
	if err != nil {
		t.Fatal(err)
	}
	if first := c.batches[0]; len(first.GetEntries()) != 0 || first.GetTty() {
		t.Fatalf("first batch = %v, want empty non-tty opener", first)
	}
	got := c.entries()
	want := []struct {
		stream pulsev1.LogStream
		line   string
	}{
		{pulsev1.LogStream_LOG_STREAM_STDOUT, "hello"},
		{pulsev1.LogStream_LOG_STREAM_STDERR, "oops"},
		{pulsev1.LogStream_LOG_STREAM_STDOUT, "split across frames"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].GetStream() != w.stream || got[i].GetLine() != w.line {
			t.Errorf("entry %d = %v %q, want %v %q", i, got[i].GetStream(), got[i].GetLine(), w.stream, w.line)
		}
		if ts := got[i].GetTimestamp().AsTime(); ts.Nanosecond() != 123456789 {
			t.Errorf("entry %d timestamp = %v", i, ts)
		}
	}
	if st.Lines != 3 || st.Dropped != 0 {
		t.Errorf("stats = %+v", st)
	}
}

func TestStreamTTY(t *testing.T) {
	src := &fakeSource{tty: true, data: []byte(ts + "one\r\n" + ts + "two")}
	var c collector
	if _, err := Stream(context.Background(), src, "abc", Options{Stdout: true, Stderr: true}, c.send); err != nil {
		t.Fatal(err)
	}
	got := c.entries()
	if len(got) != 2 || got[0].GetLine() != "one" || got[1].GetLine() != "two" {
		t.Fatalf("entries = %v", got)
	}
	for _, b := range c.batches {
		if !b.GetTty() {
			t.Fatal("tty flag missing on a batch")
		}
	}
	if got[0].GetStream() != pulsev1.LogStream_LOG_STREAM_STDOUT {
		t.Errorf("tty stream = %v, want stdout", got[0].GetStream())
	}
}

func TestStreamTruncatesAndFixesUTF8(t *testing.T) {
	long := strings.Repeat("é", MaxLineBytes) // 2 bytes each, twice the limit
	src := &fakeSource{tty: true, data: []byte(ts + long + "\n" + ts + "bad \xff\xfe byte\n" + "no timestamp\n")}
	var c collector
	if _, err := Stream(context.Background(), src, "abc", Options{Stdout: true}, c.send); err != nil {
		t.Fatal(err)
	}
	got := c.entries()
	if len(got) != 3 {
		t.Fatalf("got %d entries", len(got))
	}
	if !got[0].GetTruncated() || len(got[0].GetLine()) > MaxLineBytes || !strings.HasPrefix(got[0].GetLine(), "éé") {
		t.Errorf("long line: truncated=%v len=%d", got[0].GetTruncated(), len(got[0].GetLine()))
	}
	if strings.ContainsRune(got[0].GetLine(), '�') {
		t.Error("long line was cut inside a rune")
	}
	if got[1].GetLine() != "bad � byte" {
		t.Errorf("invalid utf-8 line = %q", got[1].GetLine())
	}
	if got[2].GetLine() != "no timestamp" || got[2].GetTimestamp() != nil {
		t.Errorf("untimestamped line = %v", got[2])
	}
}

func lines(n int, at time.Time) []byte {
	var b bytes.Buffer
	stamp := at.UTC().Format(time.RFC3339Nano)
	for i := range n {
		fmt.Fprintf(&b, "%s line %d\n", stamp, i)
	}
	return b.Bytes()
}

func TestStreamBatchesAtMost100(t *testing.T) {
	src := &fakeSource{tty: true, data: lines(250, time.Now())}
	var c collector
	if _, err := Stream(context.Background(), src, "abc", Options{Stdout: true}, c.send); err != nil {
		t.Fatal(err)
	}
	for _, b := range c.batches {
		if len(b.GetEntries()) > BatchLines {
			t.Fatalf("batch of %d lines", len(b.GetEntries()))
		}
	}
	if n := len(c.entries()); n != 250 {
		t.Fatalf("got %d lines, want 250", n)
	}
}

// slowSender blocks every send after the opener until release is closed.
type slowSender struct {
	collector
	release chan struct{}
	calls   int
}

func (s *slowSender) send(r *pulsev1.StreamContainerLogsResponse) error {
	s.calls++
	if s.calls > 1 {
		<-s.release
	}
	return s.collector.send(r)
}

func TestStreamBacklogIsNeverDropped(t *testing.T) {
	src := &fakeSource{tty: true, data: lines(3*BufferLines, time.Now().Add(-time.Hour))}
	s := &slowSender{release: make(chan struct{})}
	go func() { time.Sleep(50 * time.Millisecond); close(s.release) }()
	st, err := Stream(context.Background(), src, "abc", Options{Stdout: true, Follow: true}, s.send)
	if err != nil {
		t.Fatal(err)
	}
	got := s.entries()
	if st.Dropped != 0 || len(got) != 3*BufferLines {
		t.Fatalf("dropped %d, got %d lines", st.Dropped, len(got))
	}
	for i, e := range got {
		if !strings.HasSuffix(e.GetLine(), fmt.Sprintf(" %d", i)) {
			t.Fatalf("line %d out of order: %q", i, e.GetLine())
		}
	}
}

func TestStreamDropsOldestLiveLinesForSlowClient(t *testing.T) {
	const total = 3 * BufferLines
	// Timestamps after the stream started: these are live lines.
	src := &fakeSource{tty: true, data: lines(total, time.Now().Add(time.Hour))}
	s := &slowSender{release: make(chan struct{})}
	go func() { time.Sleep(100 * time.Millisecond); close(s.release) }()
	st, err := Stream(context.Background(), src, "abc", Options{Stdout: true, Follow: true}, s.send)
	if err != nil {
		t.Fatal(err)
	}
	var reported uint64
	for _, b := range s.batches {
		reported += b.GetDroppedLines()
	}
	got := s.entries()
	if st.Dropped == 0 || reported != st.Dropped {
		t.Fatalf("dropped stat %d, reported %d", st.Dropped, reported)
	}
	if uint64(len(got))+st.Dropped != total {
		t.Fatalf("got %d + dropped %d != %d", len(got), st.Dropped, total)
	}
	if last := got[len(got)-1].GetLine(); !strings.HasSuffix(last, fmt.Sprintf(" %d", total-1)) {
		t.Fatalf("newest line lost: last = %q", last)
	}
}

type closeTracker struct {
	*io.PipeReader
	closed chan struct{}
	once   sync.Once
}

func (c *closeTracker) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.PipeReader.Close()
}

func TestStreamCancelClosesDockerReader(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	rc := &closeTracker{PipeReader: pr, closed: make(chan struct{})}
	src := &fakeSource{tty: true, rc: rc}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var c collector
	go func() {
		_, err := Stream(ctx, src, "abc", Options{Stdout: true, Follow: true}, c.send)
		done <- err
	}()
	go pw.Write([]byte(ts + "first\n"))
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stream did not return after cancel")
	}
	select {
	case <-rc.closed:
	default:
		t.Fatal("docker reader not closed")
	}
}

func TestStreamSendErrorStops(t *testing.T) {
	boom := errors.New("client gone")
	src := &fakeSource{tty: true, data: lines(10, time.Now())}
	calls := 0
	_, err := Stream(context.Background(), src, "abc", Options{Stdout: true}, func(*pulsev1.StreamContainerLogsResponse) error {
		calls++
		if calls == 2 {
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamSourceError(t *testing.T) {
	boom := errors.New("no such container")
	_, err := Stream(context.Background(), &fakeSource{err: boom}, "abc", Options{}, func(*pulsev1.StreamContainerLogsResponse) error {
		t.Fatal("send called")
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
