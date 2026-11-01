package version

import (
	"strconv"
	"strings"
)

// release is a parsed build version: a SemVer tag plus, for builds after
// the tag, the number of commits since it (from `git describe`).
type release struct {
	major, minor, patch int
	commits             int  // commits after the tag; -1 for a pre-release (v0.2.0-rc1)
	ok                  bool // false for "dev", a bare commit hash, or garbage
}

// parse reads versions as `task build` embeds them:
//
//	v0.2.0                  a tagged release
//	v0.2.0-dirty            the same with uncommitted changes (ignored)
//	v0.2.0-3-gabc1234       3 commits after v0.2.0
//	v0.2.0-rc1              a pre-release, older than v0.2.0
func parse(v string) release {
	v = strings.TrimPrefix(strings.TrimSuffix(v, "-dirty"), "v")
	base, rest, _ := strings.Cut(v, "-")
	nums := strings.Split(base, ".")
	if len(nums) != 3 {
		return release{}
	}
	var r release
	for i, p := range []*int{&r.major, &r.minor, &r.patch} {
		n, err := strconv.Atoi(nums[i])
		if err != nil || n < 0 {
			return release{}
		}
		*p = n
	}
	if rest != "" {
		r.commits = -1
		if count, hash, found := strings.Cut(rest, "-"); found && strings.HasPrefix(hash, "g") {
			if n, err := strconv.Atoi(count); err == nil && n >= 0 {
				r.commits = n
			}
		}
	}
	r.ok = true
	return r
}

// Compare orders two build versions: -1 if a is older than b, 0 if they
// are the same release (or the same number of commits after it), 1 if a
// is newer. ok is false when either cannot be compared ("dev" builds from
// `go run`, untagged hashes), so callers never warn about those.
func Compare(a, b string) (cmp int, ok bool) {
	ra, rb := parse(a), parse(b)
	if !ra.ok || !rb.ok {
		return 0, false
	}
	for _, d := range [][2]int{{ra.major, rb.major}, {ra.minor, rb.minor}, {ra.patch, rb.patch}, {ra.commits, rb.commits}} {
		switch {
		case d[0] < d[1]:
			return -1, true
		case d[0] > d[1]:
			return 1, true
		}
	}
	return 0, true
}

// Older reports whether version v is known to be older than ref.
func Older(v, ref string) bool {
	c, ok := Compare(v, ref)
	return ok && c < 0
}
