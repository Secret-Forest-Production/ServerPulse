// Package nodecache persists the node directory the CLI learns from each
// master's ListNodes (PRD §6.3), so that fallback to the workers still
// works when the master is already down at startup.
//
// The file is a small JSON document keyed by endpoint name. It is a cache:
// a missing or corrupt file is treated as empty, never as an error.
package nodecache

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileName is the cache file inside the cache directory.
const FileName = "nodes.json"

// Node is one entry of a master's node directory.
type Node struct {
	NodeID        string `json:"node_id"`
	DisplayName   string `json:"display_name,omitempty"`
	DirectAddress string `json:"direct_address,omitempty"`
}

// Entry is what one endpoint reported the last time the CLI connected.
type Entry struct {
	MasterNodeID string    `json:"master_node_id"`
	Nodes        []Node    `json:"nodes"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Cache reads and writes the directory file. It is safe for concurrent use
// within one process; concurrent CLIs just race last-writer-wins, which is
// fine for a cache.
type Cache struct {
	path string
	mu   sync.Mutex
}

// DefaultPath is <user cache dir>/serverpulse/nodes.json
// (~/.cache on Linux, %LOCALAPPDATA% on Windows). dataDir, the CLI config's
// data_dir, replaces the directory when set.
func DefaultPath(dataDir string) (string, error) {
	if dataDir != "" {
		return filepath.Join(dataDir, FileName), nil
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "serverpulse", FileName), nil
}

// New returns a cache backed by path. Nothing is read until Load.
func New(path string) *Cache { return &Cache{path: path} }

// Path is the file this cache uses.
func (c *Cache) Path() string { return c.path }

// Load returns every endpoint's entry. A missing, unreadable or corrupt
// file yields an empty map: losing the cache only means fallback has to
// rely on the config's manual list until the master is seen again.
func (c *Cache) Load() map[string]Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.load()
}

func (c *Cache) load() map[string]Entry {
	out := map[string]Entry{}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]Entry{}
	}
	return out
}

// Get returns one endpoint's entry.
func (c *Cache) Get(endpoint string) (Entry, bool) {
	e, ok := c.Load()[endpoint]
	return e, ok
}

// Put stores one endpoint's entry, keeping the others. The write is atomic
// (temp file + rename) so a crash or a concurrent reader never sees a
// half-written file.
func (c *Cache) Put(endpoint string, e Entry) error {
	if c.path == "" {
		return errors.New("nodecache: no path")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	all := c.load()
	all[endpoint] = e
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nodes-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.path)
}

// Clear removes the cache file if it exists.
func (c *Cache) Clear() error {
	if c.path == "" {
		return errors.New("nodecache: no path")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err := os.Remove(c.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

