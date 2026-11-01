//go:build !linux

package storage

import (
	"io"
	"os"
	"path/filepath"
)

// SameDeviceAsRoot cannot be answered portably; the agent only runs on
// Linux, so other platforms (development) treat every path as mounted.
func SameDeviceAsRoot(string) (bool, error) { return false, nil }

// lockDir only checks that the directory is writable; there is no flock.
func lockDir(dir string) (io.Closer, error) {
	return os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
}

func networkFS(string) (string, bool) { return "", false }
