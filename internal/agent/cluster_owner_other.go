//go:build !linux

package agent

import "os"

// fileOwner is unavailable off Linux; the agent service only runs there.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

// copyOwner is a no-op off Linux, where there is no serverpulse service user
// whose access could be lost.
func copyOwner(string, os.FileInfo) error { return nil }
