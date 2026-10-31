//go:build linux

package agent

import (
	"os"
	"syscall"
)

// fileOwner returns the uid/gid of fi, when the platform exposes them.
func fileOwner(fi os.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// copyOwner gives the temp file the original config's owner. agent.yaml is
// serverpulse:serverpulse 0600; these commands run as root, so without this
// the renamed file would belong to root and the agent could no longer read
// its own config after the restart.
func copyOwner(path string, orig os.FileInfo) error {
	uid, gid, ok := fileOwner(orig)
	if !ok {
		return nil
	}
	if cur, err := os.Stat(path); err == nil {
		if cu, cg, ok := fileOwner(cur); ok && cu == uid && cg == gid {
			return nil // already right; avoids a needless EPERM for non-root
		}
	}
	return os.Chown(path, uid, gid)
}
