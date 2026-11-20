package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintStorageTable(t *testing.T) {
	rows := []storageRow{
		{
			NodeID:    "stb-1",
			DataDir:   "/mnt/hdd/serverpulse",
			State:     "OK",
			UsedBytes: 120 * 1024 * 1024,
			Quota:     512 * 1024 * 1024,
			FreeFS:    45 * 1024 * 1024 * 1024,
			Message:   "-",
		},
		{
			NodeID:    "stb-3",
			DataDir:   "/mnt/usb/serverpulse",
			State:     "UNAVAILABLE",
			UsedBytes: 8 * 1024 * 1024,
			Quota:     512 * 1024 * 1024,
			FreeFS:    0,
			Message:   "mount marker missing (RAM buffer)",
		},
	}

	var buf bytes.Buffer
	printStorageTable(&buf, rows)
	out := buf.String()

	if !strings.Contains(out, "NODE   DATA DIR              STATE        USED / QUOTA     FREE FS  MESSAGE") {
		t.Fatalf("unexpected header:\n%s", out)
	}
	if !strings.Contains(out, "stb-1  /mnt/hdd/serverpulse  OK           120 MB / 512 MB  45 GB    -") {
		t.Errorf("row 0 mismatch:\n%s", out)
	}
	if !strings.Contains(out, "stb-3  /mnt/usb/serverpulse  UNAVAILABLE  8.0 MB / 512 MB  -        mount marker missing (RAM buffer)") {
		t.Errorf("row 1 mismatch:\n%s", out)
	}
}
