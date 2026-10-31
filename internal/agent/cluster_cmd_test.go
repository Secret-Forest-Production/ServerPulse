package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

const testTokenHash = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

type fakeEditEnv struct {
	sys       fakeSystem
	healthErr error
	healthAt  []string
}

func (f *fakeEditEnv) env() *editEnv {
	return &editEnv{
		requireRoot: func() error { return nil },
		run:         f.sys.run,
		health: func(_ context.Context, addr string) error {
			f.healthAt = append(f.healthAt, addr)
			return f.healthErr
		},
	}
}

// writeTestConfig writes an agent.yaml like `agent install` does.
func writeTestConfig(t *testing.T, mode string) string {
	t.Helper()
	raw, err := RenderConfig(ConfigParams{Generator: "install", NodeID: "stb-1", Mode: mode, Listen: "127.0.0.1:7443",
		Tokens: []config.Token{{Name: "admin", SHA256: testTokenHash, Scope: "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCmd(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	out := &strings.Builder{}
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func loadTestConfig(t *testing.T, path string) *config.Agent {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseAgent(raw)
	if err != nil {
		t.Fatalf("saved config invalid: %v\n%s", err, raw)
	}
	return cfg
}

var joinHashRe = regexp.MustCompile(`cluster join --cluster-token-hash ([0-9a-f]{64})`)

func TestWorkerAddGeneratesClusterTokenOnce(t *testing.T) {
	path := writeTestConfig(t, "master")
	f := &fakeEditEnv{}

	out, err := runCmd(t, newWorkerCmd(f.env()), "add", "stb-2=100.64.0.12", "--display-name", "STB 2", "--config", path)
	if err != nil {
		t.Fatalf("worker add: %v\n%s", err, out)
	}
	cfg := loadTestConfig(t, path)
	if cfg.ClusterClient.Token == "" || !strings.HasPrefix(cfg.ClusterClient.Token, auth.TokenPrefix) {
		t.Fatalf("cluster token not generated: %q", cfg.ClusterClient.Token)
	}
	if len(cfg.Workers) != 1 || cfg.Workers[0] != (config.Worker{NodeID: "stb-2", Address: "100.64.0.12:7443", DisplayName: "STB 2"}) {
		t.Fatalf("workers = %+v", cfg.Workers)
	}
	m := joinHashRe.FindStringSubmatch(out)
	if m == nil || m[1] != auth.Hash(cfg.ClusterClient.Token) {
		t.Fatalf("join command missing or hash mismatch:\n%s", out)
	}
	if !strings.Contains(out, "Generated a cluster token") || !strings.Contains(out, "--token-hash "+testTokenHash) {
		t.Errorf("unexpected output:\n%s", out)
	}
	if !f.sys.ran("systemctl restart serverpulse-agent") || len(f.healthAt) != 1 || f.healthAt[0] != "127.0.0.1:7443" {
		t.Errorf("expected restart + health check; ran %v, health %v", f.sys.cmds, f.healthAt)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "# Unique ID of this node") {
		t.Errorf("template comments lost:\n%s", raw)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 600", fi.Mode().Perm())
		}
	}

	// The second add reuses the token, so the first worker keeps working.
	first := cfg.ClusterClient.Token
	out, err = runCmd(t, newWorkerCmd(f.env()), "add", "stb-3=stb-3:7000", "--config", path, "--no-restart")
	if err != nil {
		t.Fatalf("second worker add: %v\n%s", err, out)
	}
	cfg = loadTestConfig(t, path)
	if cfg.ClusterClient.Token != first || len(cfg.Workers) != 2 {
		t.Fatalf("token changed or worker missing: %+v", cfg)
	}
	if strings.Contains(out, "Generated a cluster token") {
		t.Errorf("second add should not generate a token:\n%s", out)
	}
	if m := joinHashRe.FindStringSubmatch(out); m == nil || m[1] != auth.Hash(first) {
		t.Fatalf("second join hash mismatch:\n%s", out)
	}
	if len(f.healthAt) != 1 {
		t.Errorf("--no-restart should skip the restart")
	}

	// show-hash prints the same hash for later workers.
	out, err = runCmd(t, newClusterCmd(f.env()), "show-hash", "--config", path)
	if err != nil || strings.TrimSpace(out) != auth.Hash(first) {
		t.Fatalf("show-hash = %q, %v", out, err)
	}

	// list shows both.
	out, err = runCmd(t, newWorkerCmd(f.env()), "list", "--config", path)
	if err != nil || !strings.Contains(out, "NODE_ID") || !strings.Contains(out, "stb-2  ") || !strings.Contains(out, "stb-3:7000") {
		t.Fatalf("list = %q, %v", out, err)
	}

	// Duplicates are refused with a usage error.
	_, err = runCmd(t, newWorkerCmd(f.env()), "add", "stb-2=other", "--config", path, "--no-restart")
	if exitcode.Of(err) != exitcode.Usage || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate add: %v", err)
	}
}

func TestWorkerAddKeepsUnsetEnvTokenReference(t *testing.T) {
	path := writeTestConfig(t, "master")
	raw, _ := os.ReadFile(path)
	ref := "cluster_client:\n  token: \"${SP_TEST_UNSET_CLUSTER_TOKEN}\"\n"
	if err := os.WriteFile(path, append(raw, []byte(ref)...), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runCmd(t, newWorkerCmd((&fakeEditEnv{}).env()), "add", "stb-2=100.64.0.12", "--config", path, "--no-restart")
	if err == nil || !strings.Contains(err.Error(), "environment variable") {
		t.Fatalf("expected env-var error, got %v\n%s", err, out)
	}
	if after, _ := os.ReadFile(path); !strings.Contains(string(after), "${SP_TEST_UNSET_CLUSTER_TOKEN}") {
		t.Fatal("the env reference must not be overwritten")
	}
}

func TestWorkerAddOnWorkerFails(t *testing.T) {
	path := writeTestConfig(t, "worker")
	f := &fakeEditEnv{}
	_, err := runCmd(t, newWorkerCmd(f.env()), "add", "stb-3=stb-3", "--config", path)
	if exitcode.Of(err) != exitcode.Usage || !strings.Contains(err.Error(), "on the master") {
		t.Fatalf("expected master-only error, got %v", err)
	}
	if strings.Contains(string(mustRead(t, path)), "cluster_client") {
		t.Error("a failed add must not change the file")
	}
}

func TestWorkerAddHealthFailurePrintsJournalHint(t *testing.T) {
	path := writeTestConfig(t, "master")
	f := &fakeEditEnv{healthErr: errors.New("connection refused")}
	out, err := runCmd(t, newWorkerCmd(f.env()), "add", "stb-2=stb-2", "--config", path)
	if exitcode.Of(err) != exitcode.Unreachable || !strings.Contains(out, "journalctl -u serverpulse-agent") {
		t.Fatalf("expected unreachable + journalctl hint, got %v\n%s", err, out)
	}
}

func TestWorkerRemove(t *testing.T) {
	path := writeTestConfig(t, "master")
	f := &fakeEditEnv{}
	if out, err := runCmd(t, newWorkerCmd(f.env()), "add", "stb-2=stb-2", "--config", path, "--no-restart"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	_, err := runCmd(t, newWorkerCmd(f.env()), "remove", "stb-9", "--config", path, "--no-restart")
	if exitcode.Of(err) != exitcode.NotFound || !strings.Contains(err.Error(), `"stb-9" is not in workers (configured: stb-2)`) {
		t.Fatalf("unknown id: %v", err)
	}

	out, err := runCmd(t, newWorkerCmd(f.env()), "remove", "stb-2", "--config", path, "--no-restart")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if cfg := loadTestConfig(t, path); len(cfg.Workers) != 0 {
		t.Fatalf("workers = %+v", cfg.Workers)
	}
}

func TestClusterJoin(t *testing.T) {
	path := writeTestConfig(t, "worker")
	f := &fakeEditEnv{}
	hash := auth.Hash("spk_cluster")

	out, err := runCmd(t, newClusterCmd(f.env()), "join", "--cluster-token-hash", hash, "--config", path)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if cfg := loadTestConfig(t, path); cfg.Auth.ClusterTokenSHA256 != hash {
		t.Fatalf("hash = %q", cfg.Auth.ClusterTokenSHA256)
	}
	if !f.sys.ran("systemctl restart serverpulse-agent") {
		t.Error("join should restart the agent")
	}

	// Joining again with the same hash is a no-op without a restart.
	f.sys.cmds = nil
	out, err = runCmd(t, newClusterCmd(f.env()), "join", "--cluster-token-hash", hash, "--config", path)
	if err != nil || !strings.Contains(out, "nothing to change") || len(f.sys.cmds) != 0 {
		t.Fatalf("second join: %v %v\n%s", err, f.sys.cmds, out)
	}
}

func TestClusterJoinRejectsPlaintextToken(t *testing.T) {
	path := writeTestConfig(t, "worker")
	before := mustRead(t, path)
	f := &fakeEditEnv{}
	_, err := runCmd(t, newClusterCmd(f.env()), "join", "--cluster-token-hash", "spk_abcdef", "--config", path)
	if exitcode.Of(err) != exitcode.Usage || !strings.Contains(err.Error(), "not the token itself") {
		t.Fatalf("expected plaintext-token hint, got %v", err)
	}
	if string(mustRead(t, path)) != string(before) {
		t.Error("config must not change")
	}
}

func TestClusterShowHashWithoutToken(t *testing.T) {
	path := writeTestConfig(t, "master")
	_, err := runCmd(t, newClusterCmd((&fakeEditEnv{}).env()), "show-hash", "--config", path)
	if exitcode.Of(err) != exitcode.NotFound || !strings.Contains(err.Error(), "worker add") {
		t.Fatalf("got %v", err)
	}
}

func TestParseWorkerArg(t *testing.T) {
	cases := map[string]string{
		"stb-2=100.64.0.12":      "100.64.0.12:7443",
		"stb-2=stb-2:9000":       "stb-2:9000",
		"vps=[fd7a:115c::1]":     "[fd7a:115c::1]:7443",
		"vps=[fd7a:115c::1]:800": "[fd7a:115c::1]:800",
	}
	for in, want := range cases {
		w, err := parseWorkerArg(in)
		if err != nil || w.Address != want {
			t.Errorf("%s: got %q, %v; want %q", in, w.Address, err, want)
		}
	}
	for _, bad := range []string{"stb-2", "=host", "stb-2="} {
		if _, err := parseWorkerArg(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// TestReplaceConfigFileKeepsOwner checks the Linux-only owner preservation:
// as root it gives the original a foreign owner first, otherwise it checks
// that the (own) owner and the mode survive the rename.
func TestReplaceConfigFileKeepsOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("file ownership is only preserved on Linux")
	}
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 4242, 4243); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.Stat(path)
	if err := replaceConfigFile(path, []byte("a: 2\n")); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	bu, bg, _ := fileOwner(before)
	au, ag, ok := fileOwner(after)
	if !ok || au != bu || ag != bg {
		t.Errorf("owner %d:%d, want %d:%d", au, ag, bu, bg)
	}
	if after.Mode().Perm() != 0o640 {
		t.Errorf("mode = %o, want 640", after.Mode().Perm())
	}
	if string(mustRead(t, path)) != "a: 2\n" {
		t.Error("content not replaced")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
