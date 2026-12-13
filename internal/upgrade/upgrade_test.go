package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestResolveLatestAndDownloadTarGz(t *testing.T) {
	binContent := []byte("#!/bin/sh\necho serverpulse-v0.4.0\n")
	archive := buildTarGz(t, map[string][]byte{
		"serverpulse": binContent,
		"README.md":   []byte("docs"),
	})
	assetName := "serverpulse_0.4.0_linux_arm64.tar.gz"
	checksums := []byte(sha256Hex(archive) + "  " + assetName + "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v0.4.0", http.StatusFound)
		case "/releases/download/v0.4.0/checksums.txt":
			_, _ = w.Write(checksums)
		case "/releases/download/v0.4.0/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	opts := Options{
		RepoURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CurrentVersion: "v0.3.0",
		GOOS:           "linux",
		GOARCH:         "arm64",
	}
	plan, err := Resolve(context.Background(), opts)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if plan.TargetVersion != "v0.4.0" {
		t.Fatalf("TargetVersion = %q, want v0.4.0", plan.TargetVersion)
	}
	if plan.UpToDate {
		t.Fatalf("UpToDate = true, want false")
	}

	dst := filepath.Join(t.TempDir(), "serverpulse")
	if err := DownloadBinary(context.Background(), opts, plan, dst); err != nil {
		t.Fatalf("DownloadBinary: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, binContent) {
		t.Fatalf("extracted content mismatch")
	}
}

func TestResolveUpToDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v0.4.0", http.StatusFound)
	}))
	defer srv.Close()

	plan, err := Resolve(context.Background(), Options{
		RepoURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CurrentVersion: "v0.4.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.UpToDate {
		t.Fatal("expected UpToDate = true")
	}

	forced, err := Resolve(context.Background(), Options{
		RepoURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CurrentVersion: "v0.4.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
		Force:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if forced.UpToDate {
		t.Fatal("expected UpToDate = false when Force=true")
	}
}

func TestDownloadBinaryChecksumMismatch(t *testing.T) {
	archive := buildTarGz(t, map[string][]byte{"serverpulse": []byte("bin")})
	assetName := "serverpulse_0.4.0_linux_amd64.tar.gz"
	checksums := []byte(strings.Repeat("0", 64) + "  " + assetName + "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v0.4.0/checksums.txt":
			_, _ = w.Write(checksums)
		case "/releases/download/v0.4.0/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	opts := Options{
		RepoURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CurrentVersion: "v0.3.0",
		TargetVersion:  "0.4.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
	}
	plan, err := Resolve(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	err = DownloadBinary(context.Background(), opts, plan, filepath.Join(t.TempDir(), "serverpulse"))
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
}

func TestDownloadZipAndReplaceBinary(t *testing.T) {
	binContent := []byte("MZ-fake-windows-exe")
	archive := buildZip(t, map[string][]byte{"serverpulse.exe": binContent})
	assetName := "serverpulse_0.4.0_windows_amd64.zip"
	checksums := []byte(sha256Hex(archive) + "  " + assetName + "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v0.4.0/checksums.txt":
			_, _ = w.Write(checksums)
		case "/releases/download/v0.4.0/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	opts := Options{
		RepoURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CurrentVersion: "v0.3.0",
		TargetVersion:  "v0.4.0",
		GOOS:           "windows",
		GOARCH:         "amd64",
	}
	plan, err := Resolve(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	downloaded := filepath.Join(dir, "new.exe")
	if err := DownloadBinary(context.Background(), opts, plan, downloaded); err != nil {
		t.Fatalf("DownloadBinary: %v", err)
	}

	target := filepath.Join(dir, "serverpulse.exe")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceBinary(downloaded, target); err != nil {
		t.Fatalf("ReplaceBinary: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, binContent) {
		t.Fatalf("replaced binary content mismatch")
	}
}
