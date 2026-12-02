package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	auditDir := filepath.Join(dir, "audit")
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(auditDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)
	newTime := now.Add(-1 * time.Hour)

	writeWithTime := func(p string, ts time.Time) {
		t.Helper()
		if err := os.WriteFile(p, []byte("data\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	activeAudit := filepath.Join(auditDir, "audit.jsonl")
	oldAudit := filepath.Join(auditDir, "audit-20261120T000000Z.jsonl.gz")
	newAudit := filepath.Join(auditDir, "audit-20261130T110000Z.jsonl.gz")
	oldLogs := filepath.Join(logsDir, "logs-20261120T000000Z.jsonl.gz")

	writeWithTime(activeAudit, oldTime)
	writeWithTime(oldAudit, oldTime)
	writeWithTime(newAudit, newTime)
	writeWithTime(oldLogs, oldTime)

	cfg := Options{
		DataDir: dir,
		Categories: map[string]Category{
			"audit": {Path: auditDir, Enabled: true},
			"logs":  {Path: logsDir, Enabled: true},
		},
	}

	// Reject state category.
	if _, err := Prune(PruneOptions{Config: cfg, Category: "state"}); err == nil {
		t.Fatal("expected error for category=state")
	}

	// Dry-run older than 7d.
	dry, err := Prune(PruneOptions{
		Config:    cfg,
		OlderThan: 7 * 24 * time.Hour,
		DryRun:    true,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("dry-run prune: %v", err)
	}
	if len(dry.Files) != 2 {
		t.Fatalf("dry-run matched %d files, want 2", len(dry.Files))
	}
	if !exists(oldAudit) || !exists(oldLogs) {
		t.Fatal("dry-run must not delete files")
	}

	// Real prune for audit only, older than 7d.
	res, err := Prune(PruneOptions{
		Config:    cfg,
		Category:  "audit",
		OlderThan: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("prune audit: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Path != oldAudit {
		t.Fatalf("unexpected pruned files: %+v", res.Files)
	}
	if exists(oldAudit) {
		t.Fatal("oldAudit should have been removed")
	}
	if !exists(activeAudit) || !exists(newAudit) || !exists(oldLogs) {
		t.Fatal("activeAudit, newAudit, and oldLogs must remain")
	}
}
