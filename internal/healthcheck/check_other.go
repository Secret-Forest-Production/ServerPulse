//go:build !linux

package healthcheck

import (
	"context"
	"runtime"
)

// LinuxProbe is a no-op stub for non-Linux development environments.
// All checks report healthy; no OS commands are executed.
type LinuxProbe struct{}

func NewLinuxProbe() SystemProbe { return LinuxProbe{} }

func (LinuxProbe) CheckMount(_ context.Context, _, _ string) (MountInfo, error) {
	_ = runtime.GOOS
	return MountInfo{Mounted: true}, nil
}

func (LinuxProbe) DeviceExists(_ string) (bool, error)                     { return true, nil }
func (LinuxProbe) Mount(_ context.Context, _ string) error                 { return nil }
func (LinuxProbe) IsDockerActive(_ context.Context, _ string) (bool, error) { return true, nil }
func (LinuxProbe) RestartDocker(_ context.Context, _ string) error         { return nil }
