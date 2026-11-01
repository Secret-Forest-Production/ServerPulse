package storage

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Marker is the content of .serverpulse-storage: which node prepared the
// directory and when. Its presence is what the mount guard checks.
type Marker struct {
	NodeID    string    `json:"node_id"`
	CreatedAt time.Time `json:"created_at"`
}

// Prepare creates dir (0700) and its marker for `agent storage init`. An
// existing marker is kept, so running init twice is harmless; created
// reports whether a new one was written.
func Prepare(dir, nodeID string, now time.Time) (created bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return false, err
	}
	p := filepath.Join(dir, MarkerFile)
	if _, err := os.Stat(p); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	data, err := json.MarshalIndent(Marker{NodeID: nodeID, CreatedAt: now.UTC()}, "", "  ")
	if err != nil {
		return false, err
	}
	return true, writeAtomic(p, append(data, '\n'))
}

// ReadMarker reads a directory's marker.
func ReadMarker(dir string) (Marker, error) {
	var m Marker
	data, err := os.ReadFile(filepath.Join(dir, MarkerFile))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(data, &m)
}
