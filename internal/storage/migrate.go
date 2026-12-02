package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// MigrateOptions configures copying storage data to a new directory.
type MigrateOptions struct {
	FromDir string
	ToDir   string
}

// MigrateResult summarizes a completed storage migration.
type MigrateResult struct {
	FromDir     string `json:"from_dir"`
	ToDir       string `json:"to_dir"`
	FilesCopied int    `json:"files_copied"`
	BytesCopied int64  `json:"bytes_copied"`
}

// Migrate copies all storage files from FromDir to ToDir, verifying each
// file's SHA-256 checksum. It refuses to run if FromDir is currently locked
// by a running agent.
func Migrate(opts MigrateOptions) (MigrateResult, error) {
	res := MigrateResult{FromDir: opts.FromDir, ToDir: opts.ToDir}

	fromAbs, err := filepath.Abs(opts.FromDir)
	if err != nil {
		return res, fmt.Errorf("from_dir: %w", err)
	}
	toAbs, err := filepath.Abs(opts.ToDir)
	if err != nil {
		return res, fmt.Errorf("to_dir: %w", err)
	}
	if fromAbs == toAbs {
		return res, errors.New("source and destination directories must be different")
	}

	info, err := os.Stat(fromAbs)
	if err != nil {
		return res, fmt.Errorf("source %s: %w", fromAbs, err)
	}
	if !info.IsDir() {
		return res, fmt.Errorf("source %s is not a directory", fromAbs)
	}

	// Refuse if an agent is actively holding the directory lock.
	lk, err := lockDir(fromAbs)
	if err != nil {
		if errors.Is(err, errLocked) {
			return res, errors.New("agent appears to be running (storage lock held); stop serverpulse-agent before migrating")
		}
		return res, fmt.Errorf("check lock on %s: %w", fromAbs, err)
	}
	defer lk.Close()

	if err := os.MkdirAll(toAbs, 0o700); err != nil {
		return res, fmt.Errorf("create destination %s: %w", toAbs, err)
	}

	err = filepath.WalkDir(fromAbs, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(fromAbs, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Name() == lockFile {
			return nil
		}
		dest := filepath.Join(toAbs, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		n, err := copyAndVerify(path, dest)
		if err != nil {
			return err
		}
		res.FilesCopied++
		res.BytesCopied += n
		return nil
	})
	if err != nil {
		return res, err
	}
	return res, nil
}

func copyAndVerify(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create %s: %w", tmp, err)
	}

	hSrc := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hSrc), in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("copy %s -> %s: %w", src, tmp, errors.Join(copyErr, syncErr, closeErr))
	}

	// Re-read tmp to verify checksum on destination.
	dstSum, err := fileSHA256(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("verify %s: %w", tmp, err)
	}
	srcSum := hex.EncodeToString(hSrc.Sum(nil))
	if dstSum != srcSum {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("checksum mismatch for %s: src=%s dst=%s", dst, srcSum, dstSum)
	}

	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("rename %s -> %s: %w", tmp, dst, err)
	}
	return n, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
