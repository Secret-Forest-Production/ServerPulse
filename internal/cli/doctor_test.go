package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func writeDoctorTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "cli.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDoctorAllHealthy(t *testing.T) {
	cfgYAML := `
token: "spk_test1234567890123456789012345678"
endpoints:
  - name: home
    address: "stb-1:7443"
  - name: vps
    address: "vps:7443"
fallback:
  enabled: true
`
	cfgPath := writeDoctorTestConfig(t, cfgYAML)

	fakeProber := func(_ context.Context, t client.Target, _ time.Duration) probeResult {
		mode := pulsev1.AgentMode_AGENT_MODE_WORKER
		scope := pulsev1.TokenScope_TOKEN_SCOPE_ADMIN
		if t.Name == "home" {
			mode = pulsev1.AgentMode_AGENT_MODE_MASTER
		}
		return probeResult{
			Info: &pulsev1.AgentInfo{
				NodeId:         t.Name + "-node",
				Version:        "0.3.1",
				ApiVersion:     "v1",
				Mode:           mode,
				CallerScope:    scope,
				ActionsEnabled: true,
				LogsEnabled:    true,
			},
			Latency: 15 * time.Millisecond,
			Err:     nil,
		}
	}

	cmd := newDoctorCmdWithProber(&cfgPath, fakeProber)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("expected doctor to succeed, got %v", err)
	}

	outStr := out.String()
	if !strings.Contains(outStr, "✓") {
		t.Errorf("output missing ✓: %s", outStr)
	}
	if !strings.Contains(outStr, "home-node (master)") || !strings.Contains(outStr, "vps-node (worker)") {
		t.Errorf("output missing expected node info: %s", outStr)
	}
	if !strings.Contains(outStr, "admin") {
		t.Errorf("output missing admin scope: %s", outStr)
	}
}

func TestDoctorDetectsOlderAgentAndAuthFailure(t *testing.T) {
	cfgYAML := `
token: "spk_test1234567890123456789012345678"
endpoints:
  - name: home
    address: "stb-1:7443"
  - name: vps
    address: "vps:7443"
`
	cfgPath := writeDoctorTestConfig(t, cfgYAML)

	fakeProber := func(_ context.Context, t client.Target, _ time.Duration) probeResult {
		if t.Name == "vps" {
			return probeResult{
				Err: status.Error(codes.Unauthenticated, "invalid token"),
			}
		}
		return probeResult{
			Info: &pulsev1.AgentInfo{
				NodeId:         "home-node",
				Version:        "0.0.1", // definitely older
				ApiVersion:     "v1",
				Mode:           pulsev1.AgentMode_AGENT_MODE_MASTER,
				CallerScope:    pulsev1.TokenScope_TOKEN_SCOPE_READ,
				ActionsEnabled: false,
				LogsEnabled:    true,
			},
			Latency: 5 * time.Millisecond,
		}
	}

	cmd := newDoctorCmdWithProber(&cfgPath, fakeProber)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error due to vps unauthenticated, got nil")
	}
	if exitcode.Of(err) != exitcode.Auth {
		t.Fatalf("expected Auth exit code (%d), got %d", exitcode.Auth, exitcode.Of(err))
	}

	outStr := out.String()
	if !strings.Contains(outStr, "⚠ older than this CLI") {
		t.Errorf("expected warning for older agent, got:\n%s", outStr)
	}
	if !strings.Contains(outStr, "✗") {
		t.Errorf("expected ✗ for unreachable/auth failed vps, got:\n%s", outStr)
	}
}

func TestDoctorEndpointFilter(t *testing.T) {
	cfgYAML := `
token: "spk_test1234567890123456789012345678"
endpoints:
  - name: home
    address: "stb-1:7443"
  - name: vps
    address: "vps:7443"
`
	cfgPath := writeDoctorTestConfig(t, cfgYAML)

	called := make(map[string]bool)
	fakeProber := func(_ context.Context, t client.Target, _ time.Duration) probeResult {
		called[t.Name] = true
		return probeResult{
			Info: &pulsev1.AgentInfo{
				NodeId:  t.Name,
				Version: "0.3.1",
			},
		}
	}

	cmd := newDoctorCmdWithProber(&cfgPath, fakeProber)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"-e", "vps"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if called["home"] || !called["vps"] {
		t.Errorf("expected only vps to be probed, called: %v", called)
	}

	// Filter with unknown endpoint
	cmdUnknown := newDoctorCmdWithProber(&cfgPath, fakeProber)
	cmdUnknown.SetArgs([]string{"-e", "unknown"})
	err := cmdUnknown.Execute()
	if err == nil || exitcode.Of(err) != exitcode.Usage {
		t.Errorf("expected Usage exit code for unknown endpoint, got err=%v", err)
	}
}

func TestDoctorJSONOutput(t *testing.T) {
	cfgYAML := `
token: "spk_test1234567890123456789012345678"
endpoints:
  - name: home
    address: "stb-1:7443"
`
	cfgPath := writeDoctorTestConfig(t, cfgYAML)

	fakeProber := func(_ context.Context, t client.Target, _ time.Duration) probeResult {
		return probeResult{
			Info: &pulsev1.AgentInfo{
				NodeId:      "home-node",
				Version:     "0.3.1",
				ApiVersion:  "v1",
				Mode:        pulsev1.AgentMode_AGENT_MODE_MASTER,
				CallerScope: pulsev1.TokenScope_TOKEN_SCOPE_ADMIN,
			},
			Latency: 10 * time.Millisecond,
		}
	}

	cmd := newDoctorCmdWithProber(&cfgPath, fakeProber)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"-o", "json"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var rep doctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("failed to unmarshal JSON: %v, raw: %s", err, out.String())
	}
	if len(rep.Endpoints) != 1 || rep.Endpoints[0].Name != "home" || !rep.Endpoints[0].Reachable {
		t.Errorf("unexpected report content: %+v", rep)
	}
}
