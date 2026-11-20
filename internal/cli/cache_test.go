package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)

func TestCacheClearCmd(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "cli.yaml")
	cachePath := filepath.Join(dir, "cache", "nodes.json")

	cfgYAML := `token: "spk_test1234567890123456789012345678"
endpoints:
  - name: home
    address: "stb-1:7443"
data_dir: "` + filepath.ToSlash(filepath.Dir(cachePath)) + `"
`

	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}


	cache := nodecache.New(cachePath)
	if err := cache.Put("home", nodecache.Entry{MasterNodeID: "stb-1"}); err != nil {
		t.Fatal(err)
	}

	cmd := newCacheCmd(&cfgPath)
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"clear"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	if !strings.Contains(out.String(), "Fallback node cache cleared.") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// Verify cache file is gone.
	if entries := cache.Load(); len(entries) != 0 {
		t.Fatalf("cache should be empty after clear, got %v", entries)
	}
}
