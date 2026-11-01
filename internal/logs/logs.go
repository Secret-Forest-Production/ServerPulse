// Package logs streams a container's Docker logs as batches of LogEntry
// (PRD §6.4): stdout/stderr demuxed for non-TTY containers, lines cut at
// 16 KiB and made valid UTF-8, batched by 100 lines or 100 ms, with a
// bounded per-stream buffer that drops the oldest lines when the client is
// too slow.
//
// Log contents never leave this package except through the send callback;
// nothing here writes them to the agent's own log (SEC-10).
package logs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

const (
	MaxLineBytes = 16 << 10 // longer lines are cut and marked truncated
	BatchLines   = 100
	BatchWait    = 100 * time.Millisecond
	BufferLines  = 1000 // per stream; the oldest lines are dropped beyond this

	// tsPrefixMax leaves room for Docker's "2006-01-02T15:04:05.999999999Z "
	// prefix in front of a line that is already MaxLineBytes long.
	tsPrefixMax = 40
)

// Options is a resolved log request: Tail is already defaulted and clamped,
// and at least one of Stdout/Stderr is set.
type Options struct {
	Tail   uint32
	Follow bool
	Since  time.Time // zero = no limit
	Stdout bool
	Stderr bool
}

// Source opens a container's raw Docker log stream (requested with
// timestamps) and reports whether the container runs with a TTY, in which
// case the stream is not multiplexed.
type Source interface {
	ContainerLogs(ctx context.Context, id string, o Options) (rc io.ReadCloser, tty bool, err error)
}

// Sender delivers one batch to the client (grpc stream.Send).
type Sender func(*pulsev1.StreamContainerLogsResponse) error

// Stats describes a finished stream, for the metadata-only log record.
type Stats struct {
	Lines   uint64
	Dropped uint64
}

var errAborted = errors.New("log stream aborted")

// Stream copies container id's logs to send until the log ends (the
// container stopped, or the tail is done without follow), ctx is cancelled,
// or send fails. A normal end returns nil.
//
// It first sends an empty batch so the client learns that the stream is
// open and whether the container uses a TTY before any line arrives.
func Stream(ctx context.Context, src Source, id string, o Options, send Sender) (Stats, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	rc, tty, err := src.ContainerLogs(ctx, id, o)
	if err != nil {
		return Stats{}, err
	}
	if err := send(&pulsev1.StreamContainerLogsResponse{Tty: tty}); err != nil {
		rc.Close()
		return Stats{}, err
	}

	buf := newBuffer(BufferLines)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf.finish(read(rc, tty, buf, o.Follow, time.Now()))
	}()

	st, err := pump(ctx, buf, tty, send)
	cancelled := ctx.Err() != nil

	// Unblock and stop the reader before returning: abort wakes a push
	// waiting for space, closing rc ends a read waiting on Docker.
	buf.abort()
	cancel()
	rc.Close()
	<-readDone
	if err == nil && !cancelled {
		err = buf.readErr()
	}
	return st, err
}

// pump sends batches of up to BatchLines entries, each as soon as it is full
// or its oldest entry has waited BatchWait.
func pump(ctx context.Context, b *buffer, tty bool, send Sender) (Stats, error) {
	var st Stats
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	for {
		n, first, done := b.peek()
		ready := n >= BatchLines || (n > 0 && done)
		if !ready && n > 0 {
			wait := BatchWait - time.Since(first)
			if wait <= 0 {
				ready = true
			} else {
				timer.Reset(wait)
			}
		}
		if ready {
			entries, dropped := b.take(BatchLines)
			st.Lines += uint64(len(entries))
			st.Dropped += dropped
			if err := send(&pulsev1.StreamContainerLogsResponse{Entries: entries, DroppedLines: dropped, Tty: tty}); err != nil {
				return st, err
			}
			continue
		}
		if done {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-b.notify:
		case <-timer.C:
		}
		timer.Stop() // since Go 1.23, Stop/Reset leave no stale tick behind
	}
}

// read splits the raw Docker stream into entries. Without a TTY, Docker
// multiplexes stdout and stderr into frames that stdcopy demuxes.
func read(rc io.Reader, tty bool, b *buffer, follow bool, start time.Time) error {
	out := &lineWriter{stream: pulsev1.LogStream_LOG_STREAM_STDOUT, buf: b, follow: follow, start: start}
	if tty {
		_, err := io.Copy(out, rc)
		out.flush()
		return err
	}
	errw := &lineWriter{stream: pulsev1.LogStream_LOG_STREAM_STDERR, buf: b, follow: follow, start: start}
	_, err := stdcopy.StdCopy(out, errw, rc)
	out.flush()
	errw.flush()
	return err
}

// lineWriter turns written bytes into one entry per line. A line longer
// than the limit keeps its first part and skips the rest up to the newline,
// so memory per stream stays bounded however long the line is.
type lineWriter struct {
	stream    pulsev1.LogStream
	buf       *buffer
	follow    bool
	start     time.Time
	line      []byte
	truncated bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if room := MaxLineBytes + tsPrefixMax - len(w.line); len(chunk) > room {
			chunk = chunk[:max(room, 0)]
			w.truncated = true
		}
		w.line = append(w.line, chunk...)
		if i < 0 {
			break
		}
		if !w.emit() {
			return 0, errAborted
		}
		p = p[i+1:]
	}
	return n, nil
}

// flush emits a last line that had no trailing newline.
func (w *lineWriter) flush() {
	if len(w.line) > 0 || w.truncated {
		w.emit()
	}
}

func (w *lineWriter) emit() bool {
	e := parseLine(w.line, w.truncated, w.stream)
	w.line, w.truncated = w.line[:0], false
	// Lines written before the stream opened (the tail, or everything when
	// not following) are the backlog the user asked for: wait for the
	// client instead of dropping them. Only live lines may be dropped.
	backlog := !w.follow || (e.GetTimestamp() != nil && e.GetTimestamp().AsTime().Before(w.start))
	return w.buf.push(e, backlog)
}

// parseLine splits Docker's RFC 3339 timestamp prefix from the text, cuts
// the text at MaxLineBytes on a rune boundary, and makes it valid UTF-8.
func parseLine(raw []byte, truncated bool, stream pulsev1.LogStream) *pulsev1.LogEntry {
	e := &pulsev1.LogEntry{Stream: stream}
	text := raw
	if sp := bytes.IndexByte(raw, ' '); sp > 0 && sp <= tsPrefixMax {
		if ts, err := time.Parse(time.RFC3339Nano, string(raw[:sp])); err == nil {
			e.Timestamp = timestamppb.New(ts)
			text = raw[sp+1:]
		}
	}
	text = bytes.TrimSuffix(text, []byte("\r"))
	if len(text) > MaxLineBytes {
		cut := MaxLineBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
		truncated = true
	}
	e.Line = strings.ToValidUTF8(string(text), "�")
	e.Truncated = truncated
	return e
}

// buffer holds entries between the reader and the sender.
type buffer struct {
	mu      sync.Mutex
	items   []*pulsev1.LogEntry
	limit   int
	first   time.Time // when the oldest pending entry arrived
	dropped uint64
	done    bool // reader finished
	aborted bool // sender gone
	err     error

	notify chan struct{} // entries or done, for the sender
	space  chan struct{} // room freed, for a backlog push
}

func newBuffer(limit int) *buffer {
	return &buffer{limit: limit, notify: make(chan struct{}, 1), space: make(chan struct{}, 1)}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// push adds an entry. A backlog entry waits for room; a live entry drops
// the oldest one instead. It returns false once the sender is gone.
func (b *buffer) push(e *pulsev1.LogEntry, backlog bool) bool {
	b.mu.Lock()
	for backlog && len(b.items) >= b.limit && !b.aborted {
		b.mu.Unlock()
		<-b.space
		b.mu.Lock()
	}
	if b.aborted {
		b.mu.Unlock()
		return false
	}
	if len(b.items) >= b.limit {
		b.items[0] = nil
		b.items = b.items[1:]
		b.dropped++
	}
	if len(b.items) == 0 {
		b.first = time.Now()
	}
	b.items = append(b.items, e)
	b.mu.Unlock()
	signal(b.notify)
	return true
}

func (b *buffer) peek() (n int, first time.Time, done bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.items), b.first, b.done
}

// take removes up to n entries and the drop count since the last take.
// What is left keeps its arrival time, so it goes out without more delay.
func (b *buffer) take(n int) ([]*pulsev1.LogEntry, uint64) {
	b.mu.Lock()
	n = min(n, len(b.items))
	out := make([]*pulsev1.LogEntry, n)
	copy(out, b.items[:n])
	clear(b.items[:n])
	b.items = b.items[n:]
	if len(b.items) == 0 {
		b.items = nil // let the old backing array go
	}
	dropped := b.dropped
	b.dropped = 0
	b.mu.Unlock()
	signal(b.space)
	return out, dropped
}

func (b *buffer) finish(err error) {
	b.mu.Lock()
	b.done = true
	if !errors.Is(err, errAborted) {
		b.err = err
	}
	b.mu.Unlock()
	signal(b.notify)
}

func (b *buffer) abort() {
	b.mu.Lock()
	b.aborted = true
	b.mu.Unlock()
	signal(b.space)
}

func (b *buffer) readErr() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}
