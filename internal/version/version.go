// Package version holds build metadata, set via -ldflags -X at release time.
package version

import (
	"fmt"
	"runtime"
)

// APIVersion is the proto package version this binary speaks.
const APIVersion = "v1"

var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

func String() string {
	return fmt.Sprintf("serverpulse %s (commit %s, built %s, %s, %s/%s, api %s)",
		Version, Commit, Date, runtime.Version(), runtime.GOOS, runtime.GOARCH, APIVersion)
}
