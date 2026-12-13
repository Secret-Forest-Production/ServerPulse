// Package upgrade downloads, verifies, and installs ServerPulse releases from GitHub.
package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

const (
	// DefaultRepoURL is the public GitHub repository hosting releases.
	DefaultRepoURL = "https://github.com/Secret-Forest-Production/ServerPulse"

	maxAssetBytes    = 128 << 20 // 128 MiB safety cap
	maxChecksumBytes = 1 << 20   // 1 MiB safety cap
	httpTimeout      = 60 * time.Second
)

// Options configures release resolution and download.
type Options struct {
	RepoURL        string
	HTTPClient     *http.Client
	CurrentVersion string
	TargetVersion  string // empty = latest release
	GOOS           string
	GOARCH         string
	Force          bool
}

// Plan describes the resolved release target and download URLs.
type Plan struct {
	CurrentVersion string
	TargetVersion  string
	AssetName      string
	AssetURL       string
	ChecksumsURL   string
	UpToDate       bool
}

func (o *Options) withDefaults() Options {
	out := *o
	if out.RepoURL == "" {
		out.RepoURL = DefaultRepoURL
	}
	out.RepoURL = strings.TrimRight(out.RepoURL, "/")
	if out.CurrentVersion == "" {
		out.CurrentVersion = version.Version
	}
	if out.GOOS == "" {
		out.GOOS = runtime.GOOS
	}
	if out.GOARCH == "" {
		out.GOARCH = runtime.GOARCH
	}
	if out.HTTPClient == nil {
		out.HTTPClient = &http.Client{Timeout: httpTimeout}
	}
	return out
}

// AssetName returns the expected GoReleaser archive filename for tag/os/arch.
func AssetName(tag, goos, goarch string) string {
	ver := strings.TrimPrefix(tag, "v")
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("serverpulse_%s_%s_%s.%s", ver, goos, goarch, ext)
}

// BinaryName returns the executable filename inside the release archive.
func BinaryName(goos string) string {
	if goos == "windows" {
		return "serverpulse.exe"
	}
	return "serverpulse"
}

// Resolve determines the target release version, asset URLs, and whether an
// upgrade is needed.
func Resolve(ctx context.Context, opts Options) (Plan, error) {
	o := opts.withDefaults()

	var target string
	if o.TargetVersion != "" {
		target = normalizeTag(o.TargetVersion)
		if _, ok := version.Compare(target, target); !ok {
			return Plan{}, exitcode.Wrap(exitcode.Usage, fmt.Errorf("invalid version %q (expected vX.Y.Z)", o.TargetVersion))
		}
	} else {
		var err error
		target, err = resolveLatestTag(ctx, o.HTTPClient, o.RepoURL)
		if err != nil {
			return Plan{}, err
		}
	}

	asset := AssetName(target, o.GOOS, o.GOARCH)
	base := fmt.Sprintf("%s/releases/download/%s", o.RepoURL, target)
	plan := Plan{
		CurrentVersion: o.CurrentVersion,
		TargetVersion:  target,
		AssetName:      asset,
		AssetURL:       base + "/" + asset,
		ChecksumsURL:   base + "/checksums.txt",
	}

	if !o.Force {
		if cmp, ok := version.Compare(o.CurrentVersion, target); ok && cmp >= 0 {
			plan.UpToDate = true
		}
	}
	return plan, nil
}

func normalizeTag(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// resolveLatestTag follows the GitHub /releases/latest redirect without hitting
// the rate-limited REST API.
func resolveLatestTag(ctx context.Context, baseClient *http.Client, repoURL string) (string, error) {
	client := *baseClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("check latest release: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return "", exitcode.Wrap(exitcode.Unreachable, errors.New("latest release redirect had no Location header"))
		}
		u, err := url.Parse(loc)
		if err != nil {
			return "", exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("parse redirect %q: %w", loc, err))
		}
		tag := path.Base(u.Path)
		if tag == "" || tag == "." || tag == "latest" {
			return "", exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("unexpected release tag in redirect %q", loc))
		}
		return normalizeTag(tag), nil
	}

	return "", exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("check latest release: unexpected HTTP %d from %s", resp.StatusCode, req.URL))
}

// DownloadBinary downloads the release archive and checksums.txt, verifies the
// SHA-256 checksum, and extracts the binary to dstPath with mode 0755.
func DownloadBinary(ctx context.Context, opts Options, plan Plan, dstPath string) error {
	o := opts.withDefaults()

	checksumsData, err := fetchBytes(ctx, o.HTTPClient, plan.ChecksumsURL, maxChecksumBytes)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	wantHex, err := ParseChecksum(checksumsData, plan.AssetName)
	if err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp("", "serverpulse-upgrade-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	archivePath := filepath.Join(tmpDir, plan.AssetName)
	gotHex, err := downloadToFileSHA256(ctx, o.HTTPClient, plan.AssetURL, archivePath)
	if err != nil {
		return fmt.Errorf("download %s: %w", plan.AssetName, err)
	}
	if !strings.EqualFold(gotHex, wantHex) {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", plan.AssetName, gotHex, wantHex)
	}

	binName := BinaryName(o.GOOS)
	if strings.HasSuffix(plan.AssetName, ".zip") {
		return extractFromZip(archivePath, binName, dstPath)
	}
	return extractFromTarGz(archivePath, binName, dstPath)
}

// ParseChecksum finds the SHA-256 hex digest for filename inside checksums.txt.
func ParseChecksum(data []byte, filename string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename || path.Base(name) == filename {
			return fields[0], nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", exitcode.Wrap(exitcode.NotFound, fmt.Errorf("checksum for %q not found in checksums.txt", filename))
}

func fetchBytes(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Unreachable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, exitcode.Wrap(exitcode.NotFound, fmt.Errorf("HTTP 404 for %s", rawURL))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response exceeded %d bytes", limit)
	}
	return b, nil
}

func downloadToFileSHA256(ctx context.Context, client *http.Client, rawURL, dst string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", exitcode.Wrap(exitcode.Unreachable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return "", exitcode.Wrap(exitcode.NotFound, fmt.Errorf("release asset not found (HTTP 404): %s", rawURL))
	}
	if resp.StatusCode != http.StatusOK {
		return "", exitcode.Wrap(exitcode.Unreachable, fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL))
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxAssetBytes+1)
	n, err := io.Copy(f, io.TeeReader(limited, h))
	if err != nil {
		return "", err
	}
	if n > maxAssetBytes {
		return "", fmt.Errorf("asset exceeded %d bytes", maxAssetBytes)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func extractFromTarGz(archivePath, binName, dstPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if path.Base(hdr.Name) == binName {
			return writeStreamToFile(tr, dstPath, 0o755)
		}
	}
	return fmt.Errorf("binary %q not found inside %s", binName, filepath.Base(archivePath))
}

func extractFromZip(archivePath, binName, dstPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if path.Base(f.Name) == binName {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = writeStreamToFile(rc, dstPath, 0o755)
			rc.Close()
			return err
		}
	}
	return fmt.Errorf("binary %q not found inside %s", binName, filepath.Base(archivePath))
}

func writeStreamToFile(r io.Reader, dstPath string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(r, maxAssetBytes)); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ReplaceBinary safely replaces targetBinPath with the binary at srcBinPath.
// On Windows, it moves the running executable aside to .old before renaming.
func ReplaceBinary(srcBinPath, targetBinPath string) error {
	src, err := os.Open(srcBinPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dir := filepath.Dir(targetBinPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmpPath := targetBinPath + ".new"
	if err := writeStreamToFile(src, tmpPath, 0o755); err != nil {
		return err
	}

	if runtime.GOOS == "windows" {
		oldPath := targetBinPath + ".old"
		_ = os.Remove(oldPath)
		if _, err := os.Stat(targetBinPath); err == nil {
			if err := os.Rename(targetBinPath, oldPath); err != nil {
				_ = os.Remove(tmpPath)
				return err
			}
		}
		if err := os.Rename(tmpPath, targetBinPath); err != nil {
			_ = os.Rename(oldPath, targetBinPath)
			_ = os.Remove(tmpPath)
			return err
		}
		_ = os.Remove(oldPath)
		return nil
	}

	if err := os.Rename(tmpPath, targetBinPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
