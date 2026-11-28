// Package healthcheck implements the auto-heal & hardware disk guard engine.
package healthcheck

import "context"

// MountInfo is the result of CheckMount.
type MountInfo struct {
	Mounted       bool // true when path is mounted on a different device from /
	ReadOnly      bool // true when mount options include "ro"
	IOError       bool // true when a probe stat returned EIO
	HardwareFault bool // true when ENODEV, EROFS, or EIO detected
}

// SystemProbe abstracts all OS/systemd/filesystem operations so the engine
// can be unit-tested without root or Linux.
type SystemProbe interface {
	// CheckMount checks whether path is mounted on a separate device,
	// whether the filesystem is read-only, and probes for I/O errors.
	// marker is an optional file name inside path to stat (e.g. ".serverpulse-storage").
	CheckMount(ctx context.Context, path, marker string) (MountInfo, error)

	// DeviceExists checks whether a block device node exists at deviceHint
	// (e.g. /dev/disk/by-uuid/...). Returns true when deviceHint is "".
	DeviceExists(deviceHint string) (bool, error)

	// Mount runs: mount <path> (or mount -a if path is "").
	Mount(ctx context.Context, path string) error

	// IsDockerActive checks whether systemd unit is active and the Docker
	// socket responds to a ping.
	IsDockerActive(ctx context.Context, unit string) (bool, error)

	// RestartDocker runs: systemctl restart <unit>.
	RestartDocker(ctx context.Context, unit string) error
}
