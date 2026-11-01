//go:build linux

package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// SameDeviceAsRoot reports whether path is on the same filesystem as "/",
// which for an external data_dir means the drive is not mounted and path is
// just the empty mount point on the eMMC (STOR-04).
func SameDeviceAsRoot(path string) (bool, error) {
	var p, r syscall.Stat_t
	if err := syscall.Stat(path, &p); err != nil {
		return false, err
	}
	if err := syscall.Stat("/", &r); err != nil {
		return false, err
	}
	return p.Dev == r.Dev, nil
}

// lockDir takes an exclusive, non-blocking flock on <dir>/.lock (STOR-10).
// The lock lives as long as the returned file stays open.
func lockDir(dir string) (io.Closer, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLocked
		}
		return nil, fmt.Errorf("lock %s: %w", filepath.Join(dir, lockFile), err)
	}
	return f, nil
}

// networkFS reports whether path is on NFS or SMB, where flock is not
// reliable across machines.
func networkFS(path string) (string, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return "", false
	}
	switch uint32(st.Type) {
	case 0x6969:
		return "NFS", true
	case 0x517b, 0xff534d42, 0xfe534d42:
		return "SMB/CIFS", true
	}
	return "", false
}
