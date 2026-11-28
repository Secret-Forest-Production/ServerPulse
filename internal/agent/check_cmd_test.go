package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

const validTestHash = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

func validTestAgentConfig(mode string) *config.Agent {
	raw := `
node_id: test-node
mode: ` + mode + `
listen: "100.64.0.1:7443"
auth:
  tokens:
    - name: admin
      sha256: "` + validTestHash + `"
      scope: admin
`
	if mode == "master" {
		raw += `
workers:
  - node_id: stb-2
    address: "stb-2:7443"
cluster_client:
  token: "cluster-secret"
`
	}
	cfg, err := config.ParseAgent([]byte(raw))
	if err != nil {
		panic(err)
	}
	return cfg
}

func TestAgentCheckAllOK(t *testing.T) {
	cfg := validTestAgentConfig("master")

	env := &checkEnv{
		loadConfig: func(path string) (*config.Agent, error) {
			return cfg, nil
		},
		statFile: func(path string) (os.FileMode, error) {
			return 0o600, nil
		},
		tailscaleIP: func() (netip.Addr, error) {
			return netip.MustParseAddr("100.64.0.1"), nil
		},
		checkDocker: func(ctx context.Context, socket string) (int, error) {
			return 5, nil
		},
		checkTemps: func(ctx context.Context) (float64, bool, error) {
			return 45.5, true, nil
		},
		inspectStorage: func(opts storage.Options) *pulsev1.StorageStatus {
			return &pulsev1.StorageStatus{
				DataDir:     "/var/lib/serverpulse",
				State:       pulsev1.StorageState_STORAGE_STATE_OK,
				FsFreeBytes: 10 * 1024 * 1024 * 1024,
			}
		},
		probeWorker: func(ctx context.Context, addr, token string) (string, error) {
			return "0.3.1", nil
		},
	}

	cmd := newCheckCmd(env)
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected check to pass, got err: %v\noutput:\n%s", err, out.String())
	}

	outStr := out.String()
	for _, want := range []string{"✓  config", "✓  tailscale", "✓  docker", "✓  temperature", "✓  storage", "✓  worker:stb-2"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("output missing %q:\n%s", want, outStr)
		}
	}
}

func TestAgentCheckNoTempIsWarningNotFailure(t *testing.T) {
	cfg := validTestAgentConfig("worker")

	env := &checkEnv{
		loadConfig: func(path string) (*config.Agent, error) {
			return cfg, nil
		},
		statFile: func(path string) (os.FileMode, error) {
			return 0o600, nil
		},
		tailscaleIP: func() (netip.Addr, error) {
			return netip.MustParseAddr("100.64.0.2"), nil
		},
		checkDocker: func(ctx context.Context, socket string) (int, error) {
			return 1, nil
		},
		checkTemps: func(ctx context.Context) (float64, bool, error) {
			return 0, false, nil // No temperature sensor
		},
		inspectStorage: func(opts storage.Options) *pulsev1.StorageStatus {
			return &pulsev1.StorageStatus{
				DataDir:     "/var/lib/serverpulse",
				State:       pulsev1.StorageState_STORAGE_STATE_OK,
				FsFreeBytes: 5 * 1024 * 1024 * 1024,
			}
		},
	}

	cmd := newCheckCmd(env)
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("no temp should be a warning, not an error: %v", err)
	}

	outStr := out.String()
	if !strings.Contains(outStr, "⚠  temperature") {
		t.Errorf("expected warning icon for temperature:\n%s", outStr)
	}
}

func TestAgentCheckDockerDisabledAndStorageError(t *testing.T) {
	cfg := validTestAgentConfig("worker")
	cfg.Collector.DisableDocker = true

	env := &checkEnv{
		loadConfig: func(path string) (*config.Agent, error) {
			return cfg, nil
		},
		statFile: func(path string) (os.FileMode, error) {
			return 0o600, nil
		},
		tailscaleIP: func() (netip.Addr, error) {
			return netip.MustParseAddr("100.64.0.2"), nil
		},
		checkTemps: func(ctx context.Context) (float64, bool, error) {
			return 40.0, true, nil
		},
		inspectStorage: func(opts storage.Options) *pulsev1.StorageStatus {
			return &pulsev1.StorageStatus{
				DataDir: "/var/lib/serverpulse",
				State:   pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE,
				Message: "drive unmounted",
			}
		},
	}

	cmd := newCheckCmd(env)
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected failure due to storage UNAVAILABLE, got nil")
	}

	outStr := out.String()
	if !strings.Contains(outStr, "-  docker") {
		t.Errorf("expected - icon for skipped docker:\n%s", outStr)
	}
	if !strings.Contains(outStr, "✗  storage") {
		t.Errorf("expected ✗ icon for storage failure:\n%s", outStr)
	}
}

func TestAgentCheckWorkerUnreachable(t *testing.T) {
	cfg := validTestAgentConfig("master")

	env := &checkEnv{
		loadConfig: func(path string) (*config.Agent, error) {
			return cfg, nil
		},
		statFile: func(path string) (os.FileMode, error) {
			return 0o600, nil
		},
		tailscaleIP: func() (netip.Addr, error) {
			return netip.MustParseAddr("100.64.0.1"), nil
		},
		checkDocker: func(ctx context.Context, socket string) (int, error) {
			return 2, nil
		},
		checkTemps: func(ctx context.Context) (float64, bool, error) {
			return 45.0, true, nil
		},
		inspectStorage: func(opts storage.Options) *pulsev1.StorageStatus {
			return &pulsev1.StorageStatus{
				DataDir: "/var/lib/serverpulse",
				State:   pulsev1.StorageState_STORAGE_STATE_OK,
			}
		},
		probeWorker: func(ctx context.Context, addr, token string) (string, error) {
			return "", errors.New("connection refused")
		},
	}

	cmd := newCheckCmd(env)
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error due to worker unreachable, got nil")
	}

	outStr := out.String()
	if !strings.Contains(outStr, "✗  worker:stb-2") {
		t.Errorf("expected ✗ icon for unreachable worker:\n%s", outStr)
	}
}

func TestAgentCheckJSONOutput(t *testing.T) {
	cfg := validTestAgentConfig("worker")

	env := &checkEnv{
		loadConfig: func(path string) (*config.Agent, error) {
			return cfg, nil
		},
		statFile: func(path string) (os.FileMode, error) {
			return 0o600, nil
		},
		tailscaleIP: func() (netip.Addr, error) {
			return netip.MustParseAddr("100.64.0.2"), nil
		},
		checkDocker: func(ctx context.Context, socket string) (int, error) {
			return 1, nil
		},
		checkTemps: func(ctx context.Context) (float64, bool, error) {
			return 42.0, true, nil
		},
		inspectStorage: func(opts storage.Options) *pulsev1.StorageStatus {
			return &pulsev1.StorageStatus{
				DataDir: "/var/lib/serverpulse",
				State:   pulsev1.StorageState_STORAGE_STATE_OK,
			}
		},
	}

	cmd := newCheckCmd(env)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"-o", "json"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var items []checkItem
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatalf("failed to unmarshal JSON: %v, raw: %s", err, out.String())
	}
	if len(items) == 0 {
		t.Fatal("expected items in JSON output")
	}
}
