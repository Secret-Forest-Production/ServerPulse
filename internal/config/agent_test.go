package config

import (
	"strings"
	"testing"
	"time"
)

const validHash = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

func TestParseAgentFullExample(t *testing.T) {
	t.Setenv("SP_CLUSTER", "spk_cluster")
	raw := `
node_id: stb-1
display_name: "STB 1 (Master)"
mode: master
listen: "100.64.0.11:7443"
advertise_address: "stb-1:7443"
auth:
  tokens:
    - name: laptop-admin
      sha256: "` + validHash + `"
      scope: admin
  cluster_token_sha256: "` + validHash + `"
collector:
  sample_interval: 3s
  net_interface_exclude: ["lo"]
actions:
  protected_containers: ["tailscale"]
storage:
  data_dir: /mnt/hdd/serverpulse
  require_mount: true
  max_size: 512MB
  min_free: 1GB
  categories:
    audit: { enabled: true, max_size: 128MB, rotate_size: 10MB, retention: 90d }
workers:
  - node_id: stb-2
    address: "stb-2:7443"
cluster_client:
  token: "${SP_CLUSTER}"
`
	cfg, err := ParseAgent([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClusterClient.Token != "spk_cluster" {
		t.Errorf("env not expanded: %q", cfg.ClusterClient.Token)
	}
	if cfg.Collector.SampleInterval.D() != 3*time.Second {
		t.Errorf("sample_interval = %v", cfg.Collector.SampleInterval.D())
	}
	if cfg.Collector.DockerListInterval.D() != 5*time.Second {
		t.Errorf("default docker_list_interval not applied: %v", cfg.Collector.DockerListInterval.D())
	}
	if cfg.Storage.MaxSize != 512<<20 || cfg.Storage.MinFree != 1<<30 {
		t.Errorf("sizes = %d / %d", cfg.Storage.MaxSize, cfg.Storage.MinFree)
	}
	if got := cfg.Storage.Categories["audit"].Retention.D(); got != 90*24*time.Hour {
		t.Errorf("retention = %v", got)
	}
}

func TestParseAgentRejectsUnknownKeys(t *testing.T) {
	raw := "node_id: stb-1\nlisten_addr: x\n"
	if _, err := ParseAgent([]byte(raw)); err == nil || !strings.Contains(err.Error(), "listen_addr") {
		t.Fatalf("expected unknown-field error, got %v", err)
	}
}

func TestParseAgentExplainsPastedTokenSnippet(t *testing.T) {
	raw := "    - name: laptop-admin\n      sha256: \"" + validHash + "\"\n      scope: admin\n"
	_, err := ParseAgent([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "belongs under auth:") {
		t.Fatalf("expected snippet hint, got %v", err)
	}
	if _, err := ParseAgent([]byte("  \n")); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected empty-file hint, got %v", err)
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	raw := `
node_id: "STB_1"
mode: boss
listen: "0.0.0.0:7443"
auth:
  tokens:
    - name: a
      sha256: nothex
      scope: root
workers:
  - node_id: stb-2
    address: stb-2:7443
`
	_, err := ParseAgent([]byte(raw))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"node_id", "mode", "not a Tailscale or loopback", "sha256", "scope", "only valid in master"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestAllowNonTailscaleBind(t *testing.T) {
	raw := `
node_id: vps
listen: "0.0.0.0:7443"
allow_non_tailscale_bind: true
auth:
  tokens: [{ name: a, sha256: "` + validHash + `", scope: read }]
`
	if _, err := ParseAgent([]byte(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestParseByteSizeAndDuration(t *testing.T) {
	sizes := map[string]uint64{"512MB": 512 << 20, "1GB": 1 << 30, "8MiB": 8 << 20, "100": 100, "1.5K": 1536}
	for in, want := range sizes {
		if got, err := ParseByteSize(in); err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ParseByteSize("lots"); err == nil {
		t.Error("expected error for invalid size")
	}
	if d, err := ParseDuration("7d"); err != nil || d != 7*24*time.Hour {
		t.Errorf("7d = %v, %v", d, err)
	}
}
