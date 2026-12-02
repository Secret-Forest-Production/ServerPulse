package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrate(t *testing.T) {
	from := t.TempDir()
	to := filepath.Join(t.TempDir(), "dest")

	if err := os.MkdirAll(filepath.Join(from, "audit"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(from, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, MarkerFile), []byte("marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, lockFile), []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	auditData := []byte(`{"event":"restart"}` + "\n")
	if err := os.WriteFile(filepath.Join(from, "audit", "audit.jsonl"), auditData, 0o600); err != nil {
		t.Fatal(err)
	}
	stateData := []byte("statebytes")
	if err := os.WriteFile(filepath.Join(from, "state", "workers.pb"), stateData, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Migrate(MigrateOptions{FromDir: from, ToDir: to})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.FilesCopied != 3 {
		t.Fatalf("FilesCopied = %d, want 3 (marker + audit + state)", res.FilesCopied)
	}
	if exists(filepath.Join(to, lockFile)) {
		t.Fatal(".lock must not be copied")
	}
	got, err := os.ReadFile(filepath.Join(to, "audit", "audit.jsonl"))
	if err != nil || string(got) != string(auditData) {
		t.Fatalf("copied audit mismatch: %q, err=%v", got, err)
	}
	if !exists(filepath.Join(from, "audit", "audit.jsonl")) {
		t.Fatal("source files must be kept as backup")
	}
}

func TestMigrateSameDirRejected(t *testing.T) {
	dir := t.TempDir()
	if _, err := Migrate(MigrateOptions{FromDir: dir, ToDir: dir}); err == nil {
		t.Fatal("expected error when FromDir == ToDir")
	}
}
