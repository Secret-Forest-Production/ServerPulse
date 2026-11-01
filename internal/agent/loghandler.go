package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

// fanout sends every record to all handlers (journald and a storage file).
type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (f fanout) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (f fanout) WithGroup(name string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(name)
	}
	return out
}

func levelOf(c config.Log) slog.Level {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level))
	return level
}

// consoleHandler writes to stderr, which systemd sends to journald.
func consoleHandler(w io.Writer, c config.Log) slog.Handler {
	opts := &slog.HandlerOptions{Level: levelOf(c)}
	if c.Format == "text" {
		return slog.NewTextHandler(w, opts)
	}
	return slog.NewJSONHandler(w, opts)
}

// agentLogger applies log.output: journald (stderr), file (the storage
// category "logs", always JSON Lines), or both.
func agentLogger(console slog.Handler, c config.Log, store *storage.Store) *slog.Logger {
	file := slog.NewJSONHandler(store.Writer(storage.Logs), &slog.HandlerOptions{Level: levelOf(c)})
	switch c.Output {
	case "file":
		return slog.New(file)
	case "both":
		return slog.New(fanout{console, file})
	default:
		return slog.New(console)
	}
}

// auditLogger writes audit records to the agent log (journald) and to the
// storage category "audit" (AGT-10, PRD §4.E.1). Audit is always recorded at
// info level, whatever log.level says.
func auditLogger(log *slog.Logger, store *storage.Store) *slog.Logger {
	file := slog.NewJSONHandler(store.Writer(storage.Audit), &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(fanout{log.Handler(), file}).With("component", "audit")
}
