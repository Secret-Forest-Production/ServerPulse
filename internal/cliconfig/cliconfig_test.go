package cliconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAndTokenResolution(t *testing.T) {
	raw := `
token: spk_global
endpoints:
  - name: home
    address: stb-1:7443
  - name: vps
    address: vps:7443
    token: spk_vps
    compression: gzip
ui:
  node_order: [stb-1, vps]
`
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.TokenFor(cfg.Endpoints[0]); got != "spk_global" {
		t.Errorf("home token = %q", got)
	}
	if got := cfg.TokenFor(cfg.Endpoints[1]); got != "spk_vps" {
		t.Errorf("vps token = %q", got)
	}
	if cfg.UI.RefreshInterval.D() != 2*time.Second || !cfg.Fallback.Enabled {
		t.Errorf("defaults not applied: %+v", cfg)
	}

	t.Setenv("SERVERPULSE_TOKEN", "spk_env")
	if got := cfg.TokenFor(cfg.Endpoints[1]); got != "spk_env" {
		t.Errorf("env should override, got %q", got)
	}
}

func TestValidateErrors(t *testing.T) {
	raw := `
endpoints:
  - name: home
    address: stb-1
  - name: home
    address: x:1
    compression: zstd
`
	_, err := Parse([]byte(raw))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"host:port", "duplicate name", "no token", "compression"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	cfg := Default()
	cfg.Token = "spk_x"
	cfg.Endpoints = []Endpoint{{Name: "home", Address: "stb-1:7443"}}
	raw, err := Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "refresh_interval: 2s") {
		t.Errorf("durations should be written readably:\n%s", raw)
	}
	back, err := Parse(raw)
	if err != nil {
		t.Fatalf("round trip: %v\n%s", err, raw)
	}
	if back.Endpoints[0].Address != "stb-1:7443" || back.UI.RefreshInterval != cfg.UI.RefreshInterval {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}

func TestLoadSearchOrder(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cli.yaml")
	os.WriteFile(p, []byte("token: spk_a\nendpoints: [{name: home, address: 'h:1'}]\n"), 0o600)

	t.Setenv("SERVERPULSE_CONFIG", p)
	l, err := Load("")
	if err != nil || l.Path != p {
		t.Fatalf("env path: %v %v", l, err)
	}

	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("an explicit --config that does not exist must be an error")
	}
}

func TestParseEndpointFlag(t *testing.T) {
	ep, err := ParseEndpointFlag("home=stb-1:7443")
	if err != nil || ep.Name != "home" || ep.Address != "stb-1:7443" {
		t.Fatalf("got %+v %v", ep, err)
	}
	if _, err := ParseEndpointFlag("stb-1:7443"); err == nil {
		t.Fatal("expected error without name=")
	}
}
