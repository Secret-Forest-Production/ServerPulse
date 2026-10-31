package agent

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

type fakeSystem struct {
	cmds        []string
	userExists  bool
	dockerGroup bool
}

func (f *fakeSystem) run(name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.cmds = append(f.cmds, line)
	switch {
	case name == "id" && !f.userExists:
		return "", errors.New("no such user")
	case name == "getent" && !f.dockerGroup:
		return "", errors.New("no such group")
	}
	return "", nil
}

func (f *fakeSystem) ran(prefix string) bool {
	for _, c := range f.cmds {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func newTestInstaller(t *testing.T, sys *fakeSystem, stdin string, interactive bool) (*installer, *strings.Builder, string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(t.TempDir(), "serverpulse")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := &strings.Builder{}
	return &installer{
		root:        root,
		out:         out,
		in:          bufio.NewReader(strings.NewReader(stdin)),
		interactive: interactive,
		run:         sys.run,
		executable:  func() (string, error) { return bin, nil },
		health:      func(context.Context, string) error { return nil },
	}, out, root
}

func baseOptions() installOptions {
	return installOptions{
		NodeID: "stb-1", Mode: "master", Listen: "127.0.0.1:7443",
		TokenName: "admin", TokenScope: "admin",
		ConfigPath: config.DefaultAgentPath, BinPath: defaultBinPath, Yes: true,
	}
}

func TestInstallFreshNode(t *testing.T) {
	sys := &fakeSystem{dockerGroup: true}
	inst, out, root := newTestInstaller(t, sys, "", false)

	if err := inst.install(context.Background(), baseOptions()); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}

	if b, _ := os.ReadFile(filepath.Join(root, defaultBinPath)); string(b) != "binary" {
		t.Error("binary not installed")
	}
	raw, err := os.ReadFile(filepath.Join(root, config.DefaultAgentPath))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseAgent(raw)
	if err != nil {
		t.Fatalf("written config invalid: %v\n%s", err, raw)
	}
	if cfg.NodeID != "stb-1" || cfg.Mode != "master" || len(cfg.Auth.Tokens) != 1 {
		t.Fatalf("config = %+v", cfg)
	}

	// The printed token must match the hash written to the config.
	tok := regexpToken(out.String())
	if tok == "" || auth.Hash(tok) != cfg.Auth.Tokens[0].SHA256 {
		t.Fatalf("printed token does not match config hash\n%s", out)
	}

	unit, _ := os.ReadFile(filepath.Join(root, unitPath))
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/serverpulse agent run --config /etc/serverpulse/agent.yaml") ||
		!strings.Contains(string(unit), "Group=docker") {
		t.Fatalf("unexpected unit:\n%s", unit)
	}

	for _, want := range []string{"useradd --system", "usermod -aG docker serverpulse", "chown serverpulse:serverpulse",
		"systemctl daemon-reload", "systemctl enable serverpulse-agent", "systemctl restart serverpulse-agent"} {
		if !sys.ran(want) {
			t.Errorf("expected command %q; ran:\n%s", want, strings.Join(sys.cmds, "\n"))
		}
	}
	if !strings.Contains(out.String(), "--token-hash "+cfg.Auth.Tokens[0].SHA256) {
		t.Errorf("summary should print the next-node command with the token hash:\n%s", out)
	}
}

func TestInstallKeepsExistingConfigOnUpgrade(t *testing.T) {
	sys := &fakeSystem{userExists: true, dockerGroup: true}
	inst, out, root := newTestInstaller(t, sys, "", false)

	existing, err := RenderConfig(ConfigParams{NodeID: "stb-2", Mode: "worker", Listen: "127.0.0.1:7443",
		Tokens: []config.Token{{Name: "laptop", SHA256: auth.Hash("x"), Scope: "read"}}})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, config.DefaultAgentPath)
	os.MkdirAll(filepath.Dir(cfgPath), 0o755)
	os.WriteFile(cfgPath, existing, 0o600)

	if err := inst.install(context.Background(), baseOptions()); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != string(existing) {
		t.Fatal("existing config was overwritten without --force")
	}
	if sys.ran("useradd") {
		t.Error("should not recreate an existing user")
	}
	if strings.Contains(out.String(), "Shown only once") {
		t.Error("no new token should be printed when the config is kept")
	}
	if !strings.Contains(out.String(), "--token-name laptop --token-scope read --token-hash "+auth.Hash("x")) {
		t.Errorf("next-node command should reuse the existing token:\n%s", out)
	}
}

func TestInstallInteractivePrompts(t *testing.T) {
	sys := &fakeSystem{dockerGroup: true}
	hash := auth.Hash("existing")
	inst, out, root := newTestInstaller(t, sys, "stb-3\n\n"+hash+"\n", true)

	o := baseOptions()
	o.Yes, o.NodeID, o.Mode = false, "armbian", "worker"
	if err := inst.install(context.Background(), o); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	raw, _ := os.ReadFile(filepath.Join(root, config.DefaultAgentPath))
	cfg, err := config.ParseAgent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID != "stb-3" || cfg.Mode != "worker" || cfg.Auth.Tokens[0].SHA256 != hash {
		t.Fatalf("answers not applied: %+v", cfg)
	}
}

func TestInstallWithoutDockerGroup(t *testing.T) {
	sys := &fakeSystem{}
	inst, out, root := newTestInstaller(t, sys, "", false)
	if err := inst.install(context.Background(), baseOptions()); err != nil {
		t.Fatal(err)
	}
	unit, _ := os.ReadFile(filepath.Join(root, unitPath))
	if !strings.Contains(string(unit), "Group=serverpulse") || !strings.Contains(out.String(), "no \"docker\" group") {
		t.Fatalf("expected fallback group and warning\n%s\n%s", unit, out)
	}
}

func TestInstallRejectsPlaintextTokenAsHash(t *testing.T) {
	inst, _, _ := newTestInstaller(t, &fakeSystem{}, "", false)
	o := baseOptions()
	o.TokenHash = "spk_abc"
	err := inst.install(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "not the token itself") {
		t.Fatalf("got %v", err)
	}
}

func TestRenderConfigMasterWithWorkers(t *testing.T) {
	p, _, clusterToken, err := buildParams(installOptions{
		NodeID: "stb-1", Mode: "master", Listen: "127.0.0.1:7443",
		TokenName: "admin", TokenScope: "admin",
		Workers: []string{"stb-2=stb-2:7443", "stb-3=stb-3:7443"},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := RenderConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.ParseAgent(raw)
	if len(cfg.Workers) != 2 || cfg.ClusterClient.Token != clusterToken || clusterToken == "" {
		t.Fatalf("master config = %+v", cfg)
	}

	if _, _, _, err := buildParams(installOptions{Mode: "master", TokenScope: "admin", Workers: []string{"stb-2"}}); err == nil {
		t.Error("expected error for worker without address")
	}
}

func TestDefaultNodeID(t *testing.T) {
	if id := DefaultNodeID(); !strings.ContainsAny(id, "abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Fatalf("bad default node id %q", id)
	}
}

func regexpToken(s string) string {
	for _, f := range strings.Fields(s) {
		if strings.HasPrefix(f, auth.TokenPrefix) {
			return f
		}
	}
	return ""
}
