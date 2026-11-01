package storage

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// rotated is one rotated (or compressed) file of a category.
type rotated struct {
	path    string
	size    int64
	modTime time.Time
}

// rotatedFiles lists a category's rotated files, oldest first. The active
// file and anything that does not look like ours are left alone.
func rotatedFiles(dir, base string) ([]rotated, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []rotated
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, base+"-") ||
			!(strings.HasSuffix(name, ".jsonl.gz") || strings.HasSuffix(name, ".jsonl")) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, rotated{path: filepath.Join(dir, name), size: info.Size(), modTime: info.ModTime()})
	}
	// The timestamp in the name sorts chronologically.
	slices.SortFunc(out, func(a, b rotated) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// dirSize sums the regular files directly in dir (categories are flat).
func dirSize(dir string) (uint64, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var total uint64
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil {
			total += uint64(info.Size())
		}
	}
	return total, nil
}

// rotate renames the active file to <base>-<UTC time>.jsonl and compresses
// it to .jsonl.gz. It returns the change in bytes on disk (negative: the
// compressed copy is smaller).
func rotate(dir, base string, now time.Time) (delta int64, err error) {
	active := filepath.Join(dir, base+".jsonl")
	info, err := os.Stat(active)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	stamp := now.UTC().Format("20060102T150405")
	plain := filepath.Join(dir, fmt.Sprintf("%s-%s.jsonl", base, stamp))
	for i := 1; exists(plain) || exists(plain+".gz"); i++ {
		plain = filepath.Join(dir, fmt.Sprintf("%s-%s-%d.jsonl", base, stamp, i))
	}
	if err := os.Rename(active, plain); err != nil {
		return 0, err
	}
	gzSize, err := gzipFile(plain)
	if err != nil {
		// The plain rotated file stays; it is pruned and retained like a
		// compressed one.
		return 0, err
	}
	return gzSize - info.Size(), nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// gzipFile writes p.gz next to p (via a temp file), then removes p.
func gzipFile(p string) (int64, error) {
	in, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp := p + ".gz.tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if serr := out.Sync(); err == nil {
		err = serr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, p+".gz"); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	in.Close()
	if err := os.Remove(p); err != nil {
		return 0, err
	}
	info, err := os.Stat(p + ".gz")
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// appendLines appends data to path, creating it 0600. Critical categories
// are synced so an audit record survives a power cut right after an action.
func appendLines(path string, data []byte, sync bool) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil && sync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// writeAtomic replaces path with data via a synced temp file and rename,
// so a crash leaves either the old or the new content, never half of it.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
