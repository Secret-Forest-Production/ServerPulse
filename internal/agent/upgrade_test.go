package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Secret-Forest-Production/serverpulse/internal/upgrade"
)

func makeAgentReleaseServer(t *testing.T, tag, goos, goarch string, content []byte) *httptest.Server {
	t.Helper()
	asset := upgrade.AssetName(tag, goos, goarch)
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "serverpulse", Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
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

func TestAgentUpgradeInvokesNewBinaryInstaller(t *testing.T) {
	srv := makeAgentReleaseServer(t, "v0.4.0", "linux", "arm64", []byte("linux-arm64-bin"))
	defer srv.Close()

	var calledBin string
	var calledArgs []string
	env := agentUpgradeEnv{
		repoURL:        srv.URL,
		httpClient:     srv.Client(),
		currentVersion: "v0.3.0",
		goos:           "linux",
		goarch:         "arm64",
		requireRoot:    func() error { return nil },
		runInstall: func(binPath string, args []string, stdout, stderr io.Writer) error {
			calledBin = binPath
			calledArgs = slices.Clone(args)
			return nil
		},
	}

	// --dry-run does not execute installer
	var out bytes.Buffer
	cmd := newAgentUpgradeCmd(env)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("--dry-run failed: %v", err)
	}
	if calledBin != "" {
		t.Fatalf("--dry-run should not invoke installer")
	}
	if !strings.Contains(out.String(), "[dry-run] would download v0.4.0") {
		t.Fatalf("unexpected dry-run output: %s", out.String())
	}

	// Actual upgrade downloads and invokes downloaded binary's agent install --yes
	out.Reset()
	cmd = newAgentUpgradeCmd(env)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--config", "/etc/serverpulse/custom.yaml", "--bin", "/usr/local/bin/serverpulse", "--no-start"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("agent upgrade failed: %v", err)
	}
	if calledBin == "" {
		t.Fatal("expected downloaded installer to be invoked")
	}
	wantArgs := []string{"agent", "install", "--yes", "--config", "/etc/serverpulse/custom.yaml", "--bin", "/usr/local/bin/serverpulse", "--no-start"}
	if !slices.Equal(calledArgs, wantArgs) {
		t.Fatalf("installer args = %v, want %v", calledArgs, wantArgs)
	}
	if !strings.Contains(out.String(), "Agent upgraded: v0.3.0 -> v0.4.0") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
