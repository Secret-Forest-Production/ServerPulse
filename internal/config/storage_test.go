package config

import (
	"strings"
	"testing"
	"time"
)

func storageConfig(extra string) string {
	return `
node_id: stb-1
listen: "127.0.0.1:7443"
auth:
  tokens:
    - name: admin
      sha256: "` + validHash + `"
      scope: admin
` + extra
}

func TestStorageCategoryDefaults(t *testing.T) {
	cfg, err := ParseAgent([]byte(storageConfig(`
storage:
  categories:
    audit: { max_size: 64MB }
`)))
	if err != nil {
		t.Fatal(err)
	}
	cats := cfg.Storage.StorageCategories()
	a := cats["audit"]
	if !a.Enabled || a.MaxSize != 64<<20 || a.RotateSize != 10<<20 || a.Retention != 90*24*time.Hour {
		t.Fatalf("audit = %+v (unset fields should keep their defaults)", a)
	}
	if cats["logs"].Enabled || !cats["state"].Enabled || cats["history"].Enabled {
		t.Fatalf("default enabled flags wrong: %+v", cats)
	}
	if p := cfg.Storage.CategoryPath("audit"); p != "/var/lib/serverpulse/audit" {
		t.Fatalf("audit path = %q", p)
	}
}

func TestStoragePathsOverride(t *testing.T) {
	cfg, err := ParseAgent([]byte(storageConfig(`
storage:
  data_dir: /mnt/hdd/serverpulse/
  paths: { audit: /mnt/ssd/sp-audit }
`)))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Storage.CategoryPath("audit"); p != "/mnt/ssd/sp-audit" {
		t.Fatalf("audit path = %q", p)
	}
	if p := cfg.Storage.CategoryPath("state"); p != "/mnt/hdd/serverpulse/state" {
		t.Fatalf("state path = %q", p)
	}
}

func TestStorageValidation(t *testing.T) {
	cases := []struct{ yaml, want string }{
		{"storage:\n  categories: { trash: {} }", `unknown category "trash"`},
		{"storage:\n  paths: { audit: relative }", "storage.paths.audit must be an absolute path"},
		{"storage:\n  max_size: 100MB", "adds up to"}, // audit 128MB alone
		{"storage:\n  categories: { audit: { max_size: 1MB, rotate_size: 2MB } }", "rotate_size"},
		{"storage:\n  min_free_percent: 150", "min_free_percent"},
		{"log:\n  output: file", `set storage.categories.logs.enabled: true`},
	}
	for _, c := range cases {
		_, err := ParseAgent([]byte(storageConfig(c.yaml)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want it to mention %q", c.yaml, err, c.want)
		}
	}
	ok := "storage:\n  categories: { logs: { enabled: true } }\nlog:\n  output: both"
	if _, err := ParseAgent([]byte(storageConfig(ok))); err != nil {
		t.Errorf("logs file output with the category enabled should be valid: %v", err)
	}
}

func TestSetStorageDataDir(t *testing.T) {
	raw := []byte(storageConfig("logs:\n  enabled: true # keep me\n"))
	out, err := SetStorageDataDir(raw, "/mnt/hdd/serverpulse", true)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseAgent(out)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.DataDir != "/mnt/hdd/serverpulse" || !cfg.Storage.RequireMount {
		t.Fatalf("storage = %+v", cfg.Storage)
	}
	if !strings.Contains(string(out), "# keep me") {
		t.Fatalf("comment lost:\n%s", out)
	}
	// Again, on an existing storage mapping: values are replaced in place.
	out, err = SetStorageDataDir(out, "/var/lib/serverpulse", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "data_dir:") != 1 || strings.Count(string(out), "require_mount:") != 1 {
		t.Fatalf("duplicated keys:\n%s", out)
	}
	if cfg, _ := ParseAgent(out); cfg.Storage.RequireMount {
		t.Fatal("require_mount not turned off")
	}
}
