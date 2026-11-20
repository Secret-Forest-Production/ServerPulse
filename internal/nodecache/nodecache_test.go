package nodecache

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "nodes.json")
	c := New(path)
	if got := c.Load(); len(got) != 0 {
		t.Fatalf("missing file should load empty, got %v", got)
	}

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	home := Entry{MasterNodeID: "stb-1", UpdatedAt: at, Nodes: []Node{
		{NodeID: "stb-1", DisplayName: "STB 1"},
		{NodeID: "stb-2", DirectAddress: "stb-2:7443"},
	}}
	if err := c.Put("home", home); err != nil {
		t.Fatal(err)
	}
	if err := c.Put("vps", Entry{MasterNodeID: "vps", Nodes: []Node{{NodeID: "vps"}}}); err != nil {
		t.Fatal(err)
	}

	// A fresh Cache on the same path sees both entries.
	got, ok := New(path).Get("home")
	if !ok || got.MasterNodeID != "stb-1" || len(got.Nodes) != 2 ||
		got.Nodes[1].DirectAddress != "stb-2:7443" || !got.UpdatedAt.Equal(at) {
		t.Fatalf("home = %+v", got)
	}
	if _, ok := c.Get("vps"); !ok {
		t.Fatal("second Put dropped the first endpoint's sibling")
	}

	// No temp files are left behind.
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("dir has %d files, want only nodes.json", len(entries))
	}
}

func TestCorruptFileIsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(path)
	if got := c.Load(); len(got) != 0 {
		t.Fatalf("corrupt file should load empty, got %v", got)
	}
	// Writing replaces the corrupt file with a valid one.
	if err := c.Put("home", Entry{MasterNodeID: "stb-1"}); err != nil {
		t.Fatal(err)
	}
	if e, ok := c.Get("home"); !ok || e.MasterNodeID != "stb-1" {
		t.Fatalf("after Put: %+v %v", e, ok)
	}

	// "null" decodes to a nil map; still empty, not a panic on Put.
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Put("home", Entry{}); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultPath(t *testing.T) {
	p, err := DefaultPath("/data/sp")
	if err != nil || p != filepath.Join("/data/sp", FileName) {
		t.Fatalf("data_dir path = %q %v", p, err)
	}
	if p, err := DefaultPath(""); err == nil && filepath.Base(filepath.Dir(p)) != "serverpulse" {
		t.Fatalf("default path = %q", p)
	}
}

func TestClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.json")
	c := New(path)
	// Clearing non-existent file is a no-op (no error).
	if err := c.Clear(); err != nil {
		t.Fatalf("clear non-existent: %v", err)
	}

	if err := c.Put("home", Entry{MasterNodeID: "stb-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file should exist: %v", err)
	}

	if err := c.Clear(); err != nil {
		t.Fatalf("clear existing: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file should be removed: %v", err)
	}
}

