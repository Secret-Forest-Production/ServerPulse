package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Secret-Forest-Production/serverpulse/internal/upgrade"
)

func makeReleaseServer(t *testing.T, tag string, files map[string][]byte) *httptest.Server {
	t.Helper()
	asset := upgrade.AssetName(tag, runtime.GOOS, runtime.GOARCH)
	var archive bytes.Buffer
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&archive)
		for name, content := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		for name, content := range files {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(archive.Bytes())
	checksums := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
		case "/releases/download/" + tag + "/checksums.txt":
			_, _ = w.Write(checksums)
		case "/releases/download/" + tag + "/" + asset:
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestCLIUpgradeCheckAndApply(t *testing.T) {
	binName := upgrade.BinaryName(runtime.GOOS)
	newBin := []byte("new-serverpulse-binary")
	srv := makeReleaseServer(t, "v0.4.0", map[string][]byte{binName: newBin})
	defer srv.Close()

	target := filepath.Join(t.TempDir(), binName)
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := cliUpgradeEnv{
		repoURL:        srv.URL,
		httpClient:     srv.Client(),
		currentVersion: "v0.3.0",
		executable:     func() (string, error) { return target, nil },
	}

	// --check should not touch target
	var out bytes.Buffer
	cmd := newUpgradeCmdWithEnv(env)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--check"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("--check failed: %v", err)
	}
	if !strings.Contains(out.String(), "Update available: v0.3.0 -> v0.4.0") {
		t.Fatalf("unexpected --check output: %s", out.String())
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old-binary" {
		t.Fatalf("--check modified binary")
	}

	// Actual upgrade
	out.Reset()
	cmd = newUpgradeCmdWithEnv(env)
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	if !strings.Contains(out.String(), "Upgraded serverpulse: v0.3.0 -> v0.4.0") {
		t.Fatalf("unexpected upgrade output: %s", out.String())
	}
	got, _ = os.ReadFile(target)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("upgraded binary content mismatch")
	}
}

func TestCLIUpgradeUpToDateAndDevGuard(t *testing.T) {
	srv := makeReleaseServer(t, "v0.4.0", map[string][]byte{"serverpulse": []byte("x")})
	defer srv.Close()

	// Already up to date
	var out bytes.Buffer
	cmd := newUpgradeCmdWithEnv(cliUpgradeEnv{
		repoURL:        srv.URL,
		httpClient:     srv.Client(),
		currentVersion: "v0.4.0",
	})
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already up to date") {
		t.Fatalf("expected up to date message, got: %s", out.String())
	}

	// Dev build blocked without --force
	cmd = newUpgradeCmdWithEnv(cliUpgradeEnv{
		repoURL:        srv.URL,
		httpClient:     srv.Client(),
		currentVersion: "dev",
	})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "dev") {
		t.Fatalf("expected dev guard error, got %v", err)
	}
}
