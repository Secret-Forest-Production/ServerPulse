package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

func TestParseSince(t *testing.T) {
	// Duration
	t1, err := parseSince("5m")
	if err != nil {
		t.Fatalf("parseSince(5m) failed: %v", err)
	}
	if time.Since(t1) < 4*time.Minute || time.Since(t1) > 6*time.Minute {
		t.Errorf("parseSince(5m) unexpected delta: %v", time.Since(t1))
	}

	// RFC3339
	rfc := "2026-01-02T15:04:05Z"
	t2, err := parseSince(rfc)
	if err != nil {
		t.Fatalf("parseSince(rfc) failed: %v", err)
	}
	if t2.Format(time.RFC3339) != rfc {
		t.Errorf("parseSince(rfc) = %s, want %s", t2.Format(time.RFC3339), rfc)
	}

	// Invalid
	if _, err := parseSince("invalid-val"); err == nil {
		t.Fatal("expected error for invalid format, got nil")
	}
}

func TestPrintLogLine(t *testing.T) {
	var buf bytes.Buffer
	now := time.Now()
	entry := &pulsev1.LogEntry{
		Timestamp: timestamppb.New(now),
		Stream:    pulsev1.LogStream_LOG_STREAM_STDOUT,
		Line:      "hello \x1b[2Jworld\x1b[31m red\x1b[0m",
	}

	// Basic without timestamps
	buf.Reset()
	printLogLine(&buf, entry, false, false, false)
	out := buf.String()
	if strings.Contains(out, "\x1b[2J") {
		t.Errorf("printLogLine did not sanitize non-SGR escape: %q", out)
	}
	if !strings.Contains(out, "hello world") {
		t.Errorf("printLogLine missing text: %q", out)
	}

	// With timestamps
	buf.Reset()
	printLogLine(&buf, entry, true, false, false)
	out = buf.String()
	if !strings.Contains(out, now.Local().Format(time.RFC3339Nano)) {
		t.Errorf("printLogLine missing timestamp: %q", out)
	}

	// Stream filters
	stderrEntry := &pulsev1.LogEntry{
		Stream: pulsev1.LogStream_LOG_STREAM_STDERR,
		Line:   "error occurred",
	}

	buf.Reset()
	printLogLine(&buf, stderrEntry, false, true, false) // only stdout
	if buf.Len() != 0 {
		t.Errorf("expected stderr entry to be filtered out, got %q", buf.String())
	}

	buf.Reset()
	printLogLine(&buf, entry, false, false, true) // only stderr
	if buf.Len() != 0 {
		t.Errorf("expected stdout entry to be filtered out, got %q", buf.String())
	}
}
