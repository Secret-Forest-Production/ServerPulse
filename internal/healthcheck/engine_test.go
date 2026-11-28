package healthcheck

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

type fakeProbe struct {
	mountInfo    MountInfo
	mountErr     error
	deviceExists bool
	deviceErr    error
	mountCallErr error
	dockerActive bool
	dockerErr    error
	restartErr   error

	mountCalls   int
	restartCalls int
}

func (f *fakeProbe) CheckMount(_ context.Context, _, _ string) (MountInfo, error) {
	return f.mountInfo, f.mountErr
}
func (f *fakeProbe) DeviceExists(_ string) (bool, error) {
	return f.deviceExists, f.deviceErr
}
func (f *fakeProbe) Mount(_ context.Context, _ string) error {
	f.mountCalls++
	if f.mountCallErr != nil {
		return f.mountCallErr
	}
	f.mountInfo.Mounted = true
	return nil
}
func (f *fakeProbe) IsDockerActive(_ context.Context, _ string) (bool, error) {
	return f.dockerActive, f.dockerErr
}
func (f *fakeProbe) RestartDocker(_ context.Context, _ string) error {
	f.restartCalls++
	return f.restartErr
}

func testCfg() config.HealthCheckConfig {
	return config.HealthCheckConfig{
		Enabled:           true,
		Interval:          config.Duration(100 * time.Millisecond),
		StartupDelay:      config.Duration(0),
		Mounts:            []config.MountTarget{{Path: "/mnt/data", DeviceHint: "/dev/disk/by-uuid/test-uuid"}},
		AutoMount:         true,
		AutoRestartDocker: true,
		DockerService:     "docker.service",
		MaxAttempts:       3,
		Cooldown:          config.Duration(0),
		HealthyResetAfter: config.Duration(5 * time.Minute),
		CommandTimeout:    config.Duration(5 * time.Second),
	}
}

func newTestEngine(probe *fakeProbe) *Engine {
	return New(
		testCfg(),
		probe,
		func() {},
		func() {},
		slog.Default(),
	)
}

func TestScenario1_NormalRebootHeal(t *testing.T) {
	probe := &fakeProbe{
		mountInfo:    MountInfo{Mounted: false},
		deviceExists: true,
		dockerActive: true,
	}
	eng := newTestEngine(probe)

	result := eng.runCycle(context.Background(), false, "req-1", slog.Default())

	if result.Status.State != pulsev1.HealState_HEAL_STATE_HEALTHY {
		t.Errorf("expected HEALTHY after successful mount, got %s", result.Status.State)
	}
	if probe.mountCalls != 1 {
		t.Errorf("expected 1 Mount() call, got %d", probe.mountCalls)
	}
	if probe.restartCalls != 0 {
		t.Errorf("expected 0 RestartDocker() calls (docker was active), got %d", probe.restartCalls)
	}
	found := false
	for _, a := range result.ActionsTaken {
		if a == "mount /mnt/data: ok" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected 'mount /mnt/data: ok' in actions, got %v", result.ActionsTaken)
	}
}

func TestScenario2_ENODEVLatch(t *testing.T) {
	probe := &fakeProbe{
		mountInfo:    MountInfo{Mounted: false},
		deviceExists: false,
		dockerActive: true,
	}
	eng := newTestEngine(probe)

	result := eng.runCycle(context.Background(), false, "req-2", slog.Default())

	if result.Status.State != pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
		t.Errorf("expected LATCHED_FAULT on ENODEV, got %s", result.Status.State)
	}
	if !result.Status.HardwareFault {
		t.Error("expected hardware_fault=true")
	}
	if probe.mountCalls != 0 {
		t.Errorf("must NOT call Mount() when device missing, got %d", probe.mountCalls)
	}
	if probe.restartCalls != 0 {
		t.Errorf("must NOT call RestartDocker() on hardware fault, got %d", probe.restartCalls)
	}
}

func TestScenario3_EIOReadOnlyLatch(t *testing.T) {
	probe := &fakeProbe{
		mountInfo:    MountInfo{Mounted: true, ReadOnly: true, HardwareFault: true},
		deviceExists: true,
		dockerActive: true,
	}
	eng := newTestEngine(probe)

	result := eng.runCycle(context.Background(), false, "req-3", slog.Default())

	if result.Status.State != pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
		t.Errorf("expected LATCHED_FAULT on read-only mount, got %s", result.Status.State)
	}
	if !result.Status.HardwareFault {
		t.Error("expected hardware_fault=true on read-only mount")
	}
	if probe.mountCalls != 0 || probe.restartCalls != 0 {
		t.Error("must NOT attempt remediation on read-only/EIO hardware fault")
	}
}

var errMountFailed = fmt.Errorf("mount failed: simulated error")

func TestScenario4_FlappingExhaustsAttempts(t *testing.T) {
	cfg := testCfg()
	cfg.MaxAttempts = 3
	cfg.HealthyResetAfter = config.Duration(5 * time.Minute)

	probe := &fakeProbe{
		deviceExists: true,
		dockerActive: true,
	}
	eng := New(cfg, probe, func() {}, func() {}, slog.Default())
	log := slog.Default()

	probe.mountInfo = MountInfo{Mounted: false}
	probe.mountCallErr = errMountFailed
	eng.runCycle(context.Background(), false, "req-4a", log)

	if eng.attempts != 1 {
		t.Errorf("expected attempts=1, got %d", eng.attempts)
	}
	if eng.state != pulsev1.HealState_HEAL_STATE_DEGRADED {
		t.Errorf("expected DEGRADED after attempt 1, got %s", eng.state)
	}

	eng.runCycle(context.Background(), false, "req-4b", log)
	if eng.attempts != 2 {
		t.Errorf("expected attempts=2, got %d", eng.attempts)
	}

	eng.runCycle(context.Background(), false, "req-4c", log)
	if eng.state != pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
		t.Errorf("expected LATCHED_FAULT after MaxAttempts, got %s", eng.state)
	}

	mountCallsBefore := probe.mountCalls
	eng.runCycle(context.Background(), false, "req-4d", log)
	if probe.mountCalls != mountCallsBefore {
		t.Error("LATCHED engine must not call Mount() during passive cycle")
	}
}

func TestScenario5_ManualHealResetsLatch(t *testing.T) {
	probe := &fakeProbe{
		mountInfo:    MountInfo{Mounted: false},
		deviceExists: true,
		dockerActive: true,
	}
	cfg := testCfg()
	cfg.MaxAttempts = 1
	probe.mountCallErr = errMountFailed
	eng := New(cfg, probe, func() {}, func() {}, slog.Default())

	eng.runCycle(context.Background(), false, "setup", slog.Default())
	if eng.state != pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
		t.Fatalf("precondition: expected LATCHED_FAULT, got %s", eng.state)
	}

	probe.mountCallErr = nil
	probe.mountInfo = MountInfo{Mounted: false}

	result := eng.TriggerHeal(context.Background(), false, "req-5-manual")

	if result.Status.State != pulsev1.HealState_HEAL_STATE_HEALTHY {
		t.Errorf("expected HEALTHY after manual heal, got %s: %s", result.Status.State, result.Message)
	}
	if result.Status.Attempts != 0 {
		t.Errorf("expected attempts=0 after successful manual heal, got %d", result.Status.Attempts)
	}
}
