//go:build linux

package healthcheck

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// LinuxProbe is the production SystemProbe implementation for Linux.
type LinuxProbe struct{}

func NewLinuxProbe() SystemProbe { return LinuxProbe{} }

func (LinuxProbe) CheckMount(ctx context.Context, path, marker string) (MountInfo, error) {
	var info MountInfo

	var rootStat, pathStat syscall.Stat_t
	if err := syscall.Stat("/", &rootStat); err != nil {
		return info, fmt.Errorf("stat /: %w", err)
	}
	err := syscall.Stat(path, &pathStat)
	if err != nil {
		if errors.Is(err, syscall.ENODEV) || errors.Is(err, syscall.EIO) {
			info.HardwareFault = true
			info.IOError = errors.Is(err, syscall.EIO)
			return info, nil
		}
		return info, fmt.Errorf("stat %s: %w", path, err)
	}
	info.Mounted = pathStat.Dev != rootStat.Dev

	info.ReadOnly = isMountedReadOnly(path)
	if info.ReadOnly {
		info.HardwareFault = true
	}

	if info.Mounted && marker != "" {
		probe := path + "/" + marker
		if err := syscall.Stat(probe, &pathStat); err != nil {
			if errors.Is(err, syscall.EIO) {
				info.IOError = true
				info.HardwareFault = true
			}
		}
	}
	return info, nil
}

func isMountedReadOnly(path string) bool {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 || fields[1] != path {
			continue
		}
		for _, opt := range strings.Split(fields[3], ",") {
			if opt == "ro" {
				return true
			}
		}
	}
	return false
}

func (LinuxProbe) DeviceExists(deviceHint string) (bool, error) {
	if deviceHint == "" {
		return true, nil
	}
	_, err := os.Stat(deviceHint)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (LinuxProbe) Mount(ctx context.Context, path string) error {
	var cmd *exec.Cmd
	if path == "" {
		cmd = exec.CommandContext(ctx, "mount", "-a")
	} else {
		cmd = exec.CommandContext(ctx, "mount", path)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mount %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (LinuxProbe) IsDockerActive(ctx context.Context, unit string) (bool, error) {
	cmd := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", unit)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return false, nil
	}
	return false, err
}

func (LinuxProbe) RestartDocker(ctx context.Context, unit string) error {
	cmd := exec.CommandContext(ctx, "systemctl", "restart", unit)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl restart %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}
