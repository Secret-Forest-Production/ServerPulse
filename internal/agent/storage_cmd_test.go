package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

func storageTestEnv(f *fakeEditEnv, systemd string, sameDev bool) *storageEnv {
	return &storageEnv{
		editEnv:    f.env(),
		systemdDir: systemd,
		sameDevice: func(string) (bool, error) { return sameDev, nil },
		now:        func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) },
	}
}

func TestStorageInitOnExternalDrive(t *testing.T) {
	cfgPath := writeTestConfig(t, "worker")
	systemd := t.TempDir()
	data := filepath.ToSlash(filepath.Join(t.TempDir(), "hdd", "serverpulse"))
	f := &fakeEditEnv{}

	out, err := runCmd(t, newStorageCmd(storageTestEnv(f, systemd, false)), "init", "--path", data, "--config", cfgPath)
	if err != nil {
		t.Fatalf("storage init: %v\n%s", err, out)
	}
	m, err := storage.ReadMarker(data)
	if err != nil || m.NodeID != "stb-1" {
		t.Fatalf("marker = %+v, %v", m, err)
	}
	unit, err := os.ReadFile(filepath.Join(systemd, dropInDir, dropInFile))
	if err != nil || !strings.Contains(string(unit), "ReadWritePaths=-"+data+"\n") {
		t.Fatalf("drop-in = %q, %v", unit, err)
	}
	cfg := loadTestConfig(t, cfgPath)
	if cfg.Storage.DataDir != data || !cfg.Storage.RequireMount {
		t.Fatalf("storage config = %+v", cfg.Storage)
	}
	if raw, _ := os.ReadFile(cfgPath); !strings.Contains(string(raw), "# Unique ID of this node") {
		t.Error("template comments lost")
	}
	for _, want := range []string{"chown serverpulse:serverpulse " + data, "systemctl daemon-reload", "systemctl restart serverpulse-agent"} {
		if !f.sys.ran(want) {
			t.Errorf("did not run %q; ran %v", want, f.sys.cmds)
		}
	}
	if len(f.healthAt) != 1 {
		t.Errorf("health checks = %v", f.healthAt)
	}

	// Running it again keeps the marker and changes nothing else.
	if out, err := runCmd(t, newStorageCmd(storageTestEnv(&fakeEditEnv{}, systemd, false)), "init", "--path", data, "--config", cfgPath, "--no-restart"); err != nil || !strings.Contains(out, "already present") {
		t.Fatalf("second init: %v\n%s", err, out)
	}
}

func TestStorageInitOnRootFilesystemKeepsRequireMountOff(t *testing.T) {
	cfgPath := writeTestConfig(t, "worker")
	data := filepath.ToSlash(filepath.Join(t.TempDir(), "sp"))
	out, err := runCmd(t, newStorageCmd(storageTestEnv(&fakeEditEnv{}, t.TempDir(), true)), "init", "--path", data, "--config", cfgPath, "--no-restart")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if cfg := loadTestConfig(t, cfgPath); cfg.Storage.RequireMount || cfg.Storage.DataDir != data {
		t.Fatalf("storage = %+v", cfg.Storage)
	}
	if !strings.Contains(out, "root filesystem") {
		t.Errorf("no eMMC note:\n%s", out)
	}
}

func TestStorageInitRejectsBadPaths(t *testing.T) {
	cfgPath := writeTestConfig(t, "worker")
	for _, p := range []string{"", "relative/dir", "/"} {
		_, err := runCmd(t, newStorageCmd(storageTestEnv(&fakeEditEnv{}, t.TempDir(), false)), "init", "--path", p, "--config", cfgPath)
		if exitcode.Of(err) != exitcode.Usage {
			t.Errorf("--path %q: err = %v", p, err)
		}
	}
}

func TestStorageStatusExitCode(t *testing.T) {
	cfgPath := writeTestConfig(t, "worker")
	missing := filepath.ToSlash(filepath.Join(t.TempDir(), "not-mounted"))
	if _, err := runCmd(t, newStorageCmd(storageTestEnv(&fakeEditEnv{}, t.TempDir(), false)), "init", "--path", missing, "--config", cfgPath, "--no-restart"); err != nil {
		t.Fatal(err)
	}
	// The drive goes away: the marker is gone.
	if err := os.Remove(filepath.Join(missing, storage.MarkerFile)); err != nil {
		t.Fatal(err)
	}
	out, err := runCmd(t, newStorageCmd(systemStorageEnv()), "status", "--config", cfgPath)
	if exitcode.Of(err) != exitcode.Storage {
		t.Fatalf("exit = %d (%v)\n%s", exitcode.Of(err), err, out)
	}
	for _, want := range []string{"State:      UNAVAILABLE", "audit", "require_mount"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
}
