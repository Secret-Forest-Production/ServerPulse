// Package storage is everything the agent persists (PRD §4.E): audit
// records, optional agent log files, and small state files, under a
// configurable data_dir with quotas, rotation and retention.
//
// The STB's eMMC is small and wears out, so the store never writes to a
// data_dir that fails the mount guard (STOR-04): it buffers in RAM instead
// (STOR-05) and flushes once the drive is back (STOR-08). Writes are
// batched (STOR-07); only audit and state are synced to disk.
//
// Concurrency: Append, WriteState and Status may be called from any
// goroutine. All disk I/O happens on the goroutine that calls Run (and in
// Open, before Run starts). The store never logs while holding its mutex,
// because the agent's own log may be written back into the store.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

const (
	// MarkerFile proves the right drive is mounted at data_dir.
	MarkerFile = ".serverpulse-storage"
	lockFile   = ".lock"

	flushThreshold  = 64 << 10 // STOR-07: flush a category early at 64 KB
	defaultRecheck  = 30 * time.Second
	quotaStateLasts = 2 * defaultRecheck
)

// Category names.
const (
	Audit   = "audit"
	Logs    = "logs"
	State   = "state"
	History = "history"
)

var (
	errLocked = errors.New("locked by another process")
	// ErrUnavailable is returned by ReadState while the storage cannot be
	// read (drive not mounted, not writable, …).
	ErrUnavailable = errors.New("storage unavailable")
)

// critical categories keep being written when space is low (STOR-06) and
// are synced; they are also the last to be evicted from the RAM buffer.
func critical(name string) bool { return name == Audit || name == State }

// fileBase is the active file name (without .jsonl) per category, as in
// PRD §4.E.2.
var fileBase = map[string]string{Audit: "audit", Logs: "agent", History: "history"}

// Category is one resolved storage category.
type Category struct {
	Enabled    bool
	MaxSize    uint64 // 0 = only the total quota applies
	RotateSize uint64 // 0 = never rotated
	Retention  time.Duration
	Path       string // directory holding the category's files
	// Root is the directory the mount guard checks: data_dir, or Path
	// itself when the category has its own storage.paths entry.
	Root string
}

// Options configures a Store.
type Options struct {
	NodeID         string
	DataDir        string
	RequireMount   bool
	MaxSize        uint64
	MinFree        uint64
	MinFreePercent float64
	FlushInterval  time.Duration
	OnUnavailable  string // "memory" or "drop"
	MemoryBuffer   uint64
	Categories     map[string]Category

	// Test hooks; nil means the real implementation.
	SameDeviceAsRoot func(path string) (bool, error)
	DiskUsage        func(path string) (free, total uint64, err error)
	Now              func() time.Time
	RecheckInterval  time.Duration
}

// FromConfig resolves the agent config's storage section. dataDir, when
// set, overrides storage.data_dir (--data-dir / SERVERPULSE_DATA_DIR).
func FromConfig(c config.Storage, nodeID, dataDir string) Options {
	if dataDir != "" {
		c.DataDir = dataDir
	}
	cats := map[string]Category{}
	for name, r := range c.StorageCategories() {
		root := c.DataDir
		if p := c.Paths[name]; p != "" {
			root = p
		}
		cats[name] = Category{
			Enabled: r.Enabled, MaxSize: r.MaxSize, RotateSize: r.RotateSize, Retention: r.Retention,
			Path: filepath.Clean(c.CategoryPath(name)), Root: filepath.Clean(root),
		}
	}
	return Options{
		NodeID:         nodeID,
		DataDir:        filepath.Clean(c.DataDir),
		RequireMount:   c.RequireMount,
		MaxSize:        uint64(c.MaxSize),
		MinFree:        uint64(c.MinFree),
		MinFreePercent: c.MinFreePercent,
		FlushInterval:  c.FlushInterval.D(),
		OnUnavailable:  c.OnUnavailable,
		MemoryBuffer:   uint64(c.MemoryBuffer),
		Categories:     cats,
	}
}

type volume struct {
	path        string
	state       pulsev1.StorageState // OK, LOW_SPACE, UNAVAILABLE or ERROR
	msg         string
	free        uint64
	total       uint64
	lock        io.Closer // held while usable (STOR-10)
	warnedNetFS bool
}

func (v *volume) writable() bool {
	return v.state == pulsev1.StorageState_STORAGE_STATE_OK || v.state == pulsev1.StorageState_STORAGE_STATE_LOW_SPACE
}

type category struct {
	name  string
	cfg   Category
	vol   *volume
	queue [][]byte
	qsize uint64
	used  uint64 // bytes on disk
}

// accepts reports whether new entries should be written (or buffered) at
// all: low space pauses the non-critical categories (STOR-06).
func (c *category) paused() bool {
	return c.vol.state == pulsev1.StorageState_STORAGE_STATE_LOW_SPACE && !critical(c.name)
}

// Store is the agent's persistent storage.
type Store struct {
	opts     Options
	log      *slog.Logger
	readOnly bool // Inspect: never create, lock or write anything

	mu      sync.Mutex
	cats    map[string]*category // enabled categories only
	vols    []*volume
	queued  uint64            // bytes in all category queues
	states  map[string][]byte // state files waiting to be written
	dropped uint64
	quotaAt time.Time // last time the quota forced pruning or dropping

	kick    chan struct{}
	recheck chan struct{}
}

// Open builds the store and checks every location once, so ReadState works
// right away. It never fails: problems show up as the storage state.
func Open(opts Options, log *slog.Logger) *Store {
	s := newStore(opts, log, false)
	s.check()
	return s
}

// Inspect reports the storage status of a config without creating,
// locking or writing anything (`serverpulse agent storage status`).
func Inspect(opts Options) *pulsev1.StorageStatus {
	s := newStore(opts, slog.New(slog.DiscardHandler), true)
	s.check()
	return s.Status()
}

func newStore(opts Options, log *slog.Logger, readOnly bool) *Store {
	if opts.SameDeviceAsRoot == nil {
		opts.SameDeviceAsRoot = SameDeviceAsRoot
	}
	if opts.DiskUsage == nil {
		opts.DiskUsage = diskUsage
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RecheckInterval <= 0 {
		opts.RecheckInterval = defaultRecheck
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = 30 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	s := &Store{
		opts: opts, log: log, readOnly: readOnly,
		cats: map[string]*category{}, states: map[string][]byte{},
		kick: make(chan struct{}, 1), recheck: make(chan struct{}, 1),
	}
	byPath := map[string]*volume{}
	for _, name := range config.StorageCategoryNames {
		cfg, ok := opts.Categories[name]
		if !ok || !cfg.Enabled {
			continue
		}
		v := byPath[cfg.Root]
		if v == nil {
			v = &volume{path: cfg.Root, state: pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE, msg: "not checked yet"}
			byPath[cfg.Root] = v
			s.vols = append(s.vols, v)
		}
		s.cats[name] = &category{name: name, cfg: cfg, vol: v}
	}
	if c := s.cats[History]; c != nil && !readOnly {
		log.Warn("storage category history is not implemented yet; nothing will be written to it")
	}
	return s
}

func diskUsage(path string) (free, total uint64, err error) {
	u, err := disk.Usage(path)
	if err != nil {
		return 0, 0, err
	}
	return u.Free, u.Total, nil
}

// Run flushes on the flush interval, when a critical entry or 64 KB is
// queued, and rechecks every location every 30 s or on Recheck (SIGHUP).
// On return everything still queued has been written if possible.
func (s *Store) Run(ctx context.Context) {
	flush := time.NewTicker(s.opts.FlushInterval)
	defer flush.Stop()
	recheck := time.NewTicker(s.opts.RecheckInterval)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			s.flush()
			s.closeLocks()
			return
		case <-s.kick:
			s.flush()
		case <-flush.C:
			s.flush()
		case <-recheck.C:
			s.check()
			s.flush()
		case <-s.recheck:
			s.check()
			s.flush()
		}
	}
}

// Recheck asks Run to re-check every location now (SIGHUP, STOR-08).
func (s *Store) Recheck() { signal(s.recheck) }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Writer returns an io.Writer that appends each Write as one entry of the
// category, e.g. for a slog.JSONHandler.
func (s *Store) Writer(category string) io.Writer { return entryWriter{s, category} }

type entryWriter struct {
	s   *Store
	cat string
}

func (w entryWriter) Write(p []byte) (int, error) {
	w.s.Append(w.cat, p)
	return len(p), nil
}

// Append queues one JSON Lines entry. It never blocks on disk: entries are
// written by Run, or held in RAM while the storage is unavailable.
func (s *Store) Append(name string, entry []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cats[name]
	if c == nil || name == State {
		return
	}
	if c.paused() {
		s.dropped++
		return
	}
	if !c.vol.writable() && s.opts.OnUnavailable == "drop" {
		s.dropped++
		return
	}
	line := make([]byte, len(entry), len(entry)+1)
	copy(line, entry)
	if len(line) == 0 || line[len(line)-1] != '\n' {
		line = append(line, '\n')
	}
	n := uint64(len(line))
	for s.queued+n > s.opts.MemoryBuffer && s.evictLocked() {
	}
	if s.queued+n > s.opts.MemoryBuffer {
		s.dropped++
		return
	}
	c.queue = append(c.queue, line)
	c.qsize += n
	s.queued += n
	if c.vol.writable() && (critical(name) || c.qsize >= flushThreshold) {
		signal(s.kick)
	}
}

// evictLocked drops the oldest queued entry, non-critical categories
// first, so audit records survive longest in RAM (STOR-05).
func (s *Store) evictLocked() bool {
	for _, name := range []string{Logs, History, Audit} {
		c := s.cats[name]
		if c == nil || len(c.queue) == 0 {
			continue
		}
		n := uint64(len(c.queue[0]))
		c.queue[0] = nil
		c.queue = c.queue[1:]
		c.qsize -= n
		s.queued -= n
		s.dropped++
		return true
	}
	return false
}

// WriteState stores a small file in the state category, replacing the
// previous content atomically. While the storage is unavailable the latest
// content is kept in RAM and written once it is back.
func (s *Store) WriteState(name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cats[State]
	if c == nil || filepath.Base(name) != name {
		return
	}
	s.states[name] = slices.Clone(data)
	if c.vol.writable() {
		signal(s.kick)
	}
}

// ReadState returns a state file's content: the pending one if it was not
// written yet, else the one on disk.
func (s *Store) ReadState(name string) ([]byte, error) {
	s.mu.Lock()
	c := s.cats[State]
	if c == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: the state category is disabled", ErrUnavailable)
	}
	if data, ok := s.states[name]; ok {
		s.mu.Unlock()
		return slices.Clone(data), nil
	}
	ok := c.vol.writable()
	dir := c.cfg.Path
	s.mu.Unlock()
	if !ok {
		return nil, ErrUnavailable
	}
	return os.ReadFile(filepath.Join(dir, filepath.Base(name)))
}

type batch struct {
	c     *category
	lines [][]byte
}

// flush writes everything queued for usable locations.
func (s *Store) flush() {
	if s.readOnly {
		return
	}
	s.mu.Lock()
	var jobs []batch
	for _, name := range config.StorageCategoryNames {
		c := s.cats[name]
		if c == nil || len(c.queue) == 0 || !c.vol.writable() {
			continue
		}
		jobs = append(jobs, batch{c, c.queue})
		s.queued -= c.qsize
		c.queue, c.qsize = nil, 0
	}
	var states map[string][]byte
	if c := s.cats[State]; c != nil && len(s.states) > 0 && c.vol.writable() {
		states, s.states = s.states, map[string][]byte{}
	}
	s.mu.Unlock()

	for _, j := range jobs {
		if err := s.writeLines(j.c, j.lines); err != nil {
			s.fail(j.c, err, func() { s.requeueLocked(j.c, j.lines) })
		}
	}
	if c := s.cats[State]; states != nil {
		for name, data := range states {
			if err := s.writeState(c, name, data); err != nil {
				s.fail(c, err, func() {
					if _, newer := s.states[name]; !newer {
						s.states[name] = data
					}
				})
			}
		}
	}
}

// writeLines appends a batch to a category's active file, rotating first
// when the file would pass rotate_size, and making room within the quotas
// (STOR-02, STOR-03). Entries that still do not fit are dropped: the quota
// is never exceeded.
func (s *Store) writeLines(c *category, lines [][]byte) error {
	var size uint64
	for _, l := range lines {
		size += uint64(len(l))
	}
	base := fileBase[c.name]
	active := filepath.Join(c.cfg.Path, base+".jsonl")
	if c.cfg.RotateSize > 0 {
		if info, err := os.Stat(active); err == nil && info.Size() > 0 && uint64(info.Size())+size > c.cfg.RotateSize {
			delta, err := rotate(c.cfg.Path, base, s.opts.Now())
			s.addUsed(c, delta)
			if err != nil {
				return fmt.Errorf("rotate %s: %w", active, err)
			}
		}
	}
	room, err := s.makeRoom(c, size)
	if err != nil {
		return err
	}
	if room < size {
		// Keep the newest entries that fit.
		var kept [][]byte
		var keptSize uint64
		for i := len(lines) - 1; i >= 0; i-- {
			n := uint64(len(lines[i]))
			if keptSize+n > room {
				break
			}
			kept = append(kept, lines[i])
			keptSize += n
		}
		slices.Reverse(kept)
		s.mu.Lock()
		s.dropped += uint64(len(lines) - len(kept))
		s.quotaAt = s.opts.Now()
		s.mu.Unlock()
		lines, size = kept, keptSize
	}
	if len(lines) == 0 {
		return nil
	}
	if err := appendLines(active, slices.Concat(lines...), critical(c.name)); err != nil {
		return err
	}
	s.addUsed(c, int64(size))
	return nil
}

func (s *Store) writeState(c *category, name string, data []byte) error {
	p := filepath.Join(c.cfg.Path, name)
	var old int64
	if info, err := os.Stat(p); err == nil {
		old = info.Size()
	}
	need := uint64(max(int64(len(data))-old, 0))
	room, err := s.makeRoom(c, need)
	if err != nil {
		return err
	}
	if room < need {
		s.mu.Lock()
		s.dropped++
		s.quotaAt = s.opts.Now()
		s.mu.Unlock()
		return nil
	}
	if err := writeAtomic(p, data); err != nil {
		return err
	}
	s.addUsed(c, int64(len(data))-old)
	return nil
}

func (s *Store) addUsed(c *category, delta int64) {
	s.mu.Lock()
	c.used = uint64(max(int64(c.used)+delta, 0))
	s.mu.Unlock()
}

func (s *Store) totalUsedLocked() uint64 {
	var t uint64
	for _, c := range s.cats {
		t += c.used
	}
	return t
}

// makeRoom deletes the oldest rotated files until need more bytes fit in
// both the category quota and the total quota, and returns how many bytes
// fit (need, or less when nothing more can be deleted).
func (s *Store) makeRoom(c *category, need uint64) (uint64, error) {
	for {
		s.mu.Lock()
		catRoom := ^uint64(0)
		if c.cfg.MaxSize > 0 {
			catRoom = c.cfg.MaxSize - min(c.used, c.cfg.MaxSize)
		}
		total := s.totalUsedLocked()
		totalRoom := s.opts.MaxSize - min(total, s.opts.MaxSize)
		room := min(catRoom, totalRoom)
		s.mu.Unlock()
		if room >= need {
			return need, nil
		}

		// Over the category quota: its own oldest file. Over the total:
		// the oldest rotated file of any category.
		var victim *rotated
		var owner *category
		candidates := []*category{c}
		if catRoom >= need {
			candidates = s.writableCats()
		}
		for _, oc := range candidates {
			base, ok := fileBase[oc.name]
			if !ok {
				continue
			}
			files, err := rotatedFiles(oc.cfg.Path, base)
			if err != nil || len(files) == 0 {
				continue
			}
			if victim == nil || files[0].modTime.Before(victim.modTime) {
				victim, owner = &files[0], oc
			}
		}
		if victim == nil {
			return room, nil
		}
		if err := os.Remove(victim.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		s.addUsed(owner, -victim.size)
		s.mu.Lock()
		s.quotaAt = s.opts.Now()
		s.mu.Unlock()
	}
}

func (s *Store) writableCats() []*category {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*category
	for _, name := range config.StorageCategoryNames {
		if c := s.cats[name]; c != nil && c.vol.writable() {
			out = append(out, c)
		}
	}
	return out
}

// fail marks the category's location as broken after a write error,
// gives the entries back (restore runs under the mutex), and logs once per
// change of message.
func (s *Store) fail(c *category, err error, restore func()) {
	s.mu.Lock()
	v := c.vol
	msg := fmt.Sprintf("write failed: %v", err)
	changed := v.msg != msg
	v.state, v.msg = pulsev1.StorageState_STORAGE_STATE_ERROR, msg
	if s.opts.OnUnavailable == "drop" {
		s.dropped++
	} else {
		restore()
	}
	s.mu.Unlock()
	if changed {
		s.log.Warn("storage write failed; keeping entries in RAM until the next check", "path", v.path, "err", err)
	}
}

// requeueLocked puts failed lines back in front of the queue, within the
// RAM limit.
func (s *Store) requeueLocked(c *category, lines [][]byte) {
	var keep [][]byte
	for i := len(lines) - 1; i >= 0; i-- {
		n := uint64(len(lines[i]))
		if s.queued+n > s.opts.MemoryBuffer {
			s.dropped += uint64(i + 1)
			break
		}
		keep = append(keep, lines[i])
		s.queued += n
		c.qsize += n
	}
	slices.Reverse(keep)
	c.queue = append(keep, c.queue...)
}

// check re-evaluates every location (mount guard, lock, free space),
// then refreshes usage and applies retention where writing is possible.
func (s *Store) check() {
	for _, v := range s.vols {
		st, msg, free, total := s.checkVolume(v)
		s.mu.Lock()
		prev, prevMsg := v.state, v.msg
		v.state, v.msg, v.free, v.total = st, msg, free, total
		s.mu.Unlock()
		if st != prev || msg != prevMsg {
			s.logTransition(v.path, prev, st, msg)
		}
		if !v.writable() && v.lock != nil {
			v.lock.Close()
			v.lock = nil
		}
	}
	now := s.opts.Now()
	for _, name := range config.StorageCategoryNames {
		c := s.cats[name]
		if c == nil {
			continue
		}
		s.mu.Lock()
		ok := c.vol.writable()
		s.mu.Unlock()
		if !ok {
			continue
		}
		if !s.readOnly {
			if err := os.MkdirAll(c.cfg.Path, 0o700); err != nil {
				s.fail(c, err, func() {})
				continue
			}
			if base, ok := fileBase[name]; ok && c.cfg.Retention > 0 {
				s.applyRetention(c, base, now)
			}
		}
		used, err := dirSize(c.cfg.Path)
		if err == nil {
			s.mu.Lock()
			c.used = used
			s.mu.Unlock()
		}
	}
}

func (s *Store) applyRetention(c *category, base string, now time.Time) {
	files, err := rotatedFiles(c.cfg.Path, base)
	if err != nil {
		return
	}
	cutoff := now.Add(-c.cfg.Retention)
	for _, f := range files {
		if f.modTime.Before(cutoff) {
			_ = os.Remove(f.path)
		}
	}
}

func (s *Store) logTransition(path string, prev, st pulsev1.StorageState, msg string) {
	switch {
	case st == pulsev1.StorageState_STORAGE_STATE_OK:
		if prev != pulsev1.StorageState_STORAGE_STATE_UNSPECIFIED {
			s.log.Info("storage available", "path", path)
		}
	case st == pulsev1.StorageState_STORAGE_STATE_LOW_SPACE:
		s.log.Warn("storage low on space; pausing non-critical categories", "path", path, "detail", msg)
	default:
		s.log.Warn("storage unavailable", "path", path, "state", stateName(st), "reason", msg)
	}
}

// checkVolume runs the mount guard (STOR-04), takes the directory lock
// (STOR-10) and measures free space (STOR-06). Without require_mount it
// may create the directory; with it, it never creates anything, because a
// missing marker means the drive is not mounted.
func (s *Store) checkVolume(v *volume) (pulsev1.StorageState, string, uint64, uint64) {
	unavailable := pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE
	failed := pulsev1.StorageState_STORAGE_STATE_ERROR
	if s.opts.RequireMount {
		if _, err := os.Stat(v.path); err != nil {
			return unavailable, fmt.Sprintf("%s does not exist (drive not mounted?)", v.path), 0, 0
		}
		if !exists(filepath.Join(v.path, MarkerFile)) {
			return unavailable, fmt.Sprintf("%s has no %s marker (drive not mounted? set it up with: sudo serverpulse agent storage init --path %s)", v.path, MarkerFile, v.path), 0, 0
		}
		same, err := s.opts.SameDeviceAsRoot(v.path)
		if err != nil {
			return failed, err.Error(), 0, 0
		}
		if same {
			return unavailable, fmt.Sprintf("%s is on the root filesystem (drive not mounted?)", v.path), 0, 0
		}
	} else if s.readOnly {
		if _, err := os.Stat(v.path); err != nil {
			return unavailable, fmt.Sprintf("%s does not exist yet (the agent creates it)", v.path), 0, 0
		}
	} else if err := os.MkdirAll(v.path, 0o700); err != nil {
		return failed, fmt.Sprintf("cannot create %s: %v", v.path, err), 0, 0
	}

	if !s.readOnly && v.lock == nil {
		l, err := lockDir(v.path)
		switch {
		case errors.Is(err, errLocked):
			return failed, fmt.Sprintf("%s is in use by another serverpulse agent (%s is locked)", v.path, lockFile), 0, 0
		case err != nil:
			hint := ""
			if errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), "read-only") {
				hint = " (the systemd unit only allows writing to whitelisted paths; run: sudo serverpulse agent storage init --path " + v.path + ")"
			}
			return failed, fmt.Sprintf("%s is not writable: %v%s", v.path, err, hint), 0, 0
		}
		v.lock = l
		if fsType, ok := networkFS(v.path); ok && !v.warnedNetFS {
			v.warnedNetFS = true
			s.log.Warn("data_dir is on a network filesystem; the directory lock is not reliable there", "path", v.path, "fs", fsType)
		}
	}

	free, total, err := s.opts.DiskUsage(v.path)
	if err != nil {
		return failed, fmt.Sprintf("cannot read free space of %s: %v", v.path, err), 0, 0
	}
	if free < s.opts.MinFree || (total > 0 && float64(free)/float64(total)*100 < s.opts.MinFreePercent) {
		return pulsev1.StorageState_STORAGE_STATE_LOW_SPACE,
			fmt.Sprintf("only %s free on %s (min_free %s / %.0f%%)", human(free), v.path, human(s.opts.MinFree), s.opts.MinFreePercent), free, total
	}
	return pulsev1.StorageState_STORAGE_STATE_OK, "", free, total
}

func (s *Store) closeLocks() {
	for _, v := range s.vols {
		if v.lock != nil {
			v.lock.Close()
			v.lock = nil
		}
	}
}

// severity orders states for the overall status: the worst one wins.
func severity(st pulsev1.StorageState) int {
	switch st {
	case pulsev1.StorageState_STORAGE_STATE_ERROR:
		return 4
	case pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE:
		return 3
	case pulsev1.StorageState_STORAGE_STATE_LOW_SPACE:
		return 2
	case pulsev1.StorageState_STORAGE_STATE_QUOTA_REACHED:
		return 1
	default:
		return 0
	}
}

// Status is the storage part of the node snapshot (STOR-09).
func (s *Store) Status() *pulsev1.StorageStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &pulsev1.StorageStatus{
		DataDir:        s.opts.DataDir,
		State:          pulsev1.StorageState_STORAGE_STATE_OK,
		QuotaBytes:     s.opts.MaxSize,
		DroppedEntries: s.dropped,
	}
	var main *volume
	for _, v := range s.vols {
		if v.path == s.opts.DataDir || main == nil {
			main = v
		}
		if severity(v.state) > severity(st.State) {
			st.State, st.Message = v.state, v.msg
		}
	}
	if main != nil {
		st.FsFreeBytes, st.FsTotalBytes = main.free, main.total
	}
	if len(s.vols) == 0 {
		st.Message = "every storage category is disabled"
	}
	if st.State == pulsev1.StorageState_STORAGE_STATE_OK && !s.quotaAt.IsZero() && s.opts.Now().Sub(s.quotaAt) < quotaStateLasts {
		st.State, st.Message = pulsev1.StorageState_STORAGE_STATE_QUOTA_REACHED, "quota reached; deleting the oldest rotated files"
	}
	for _, name := range config.StorageCategoryNames {
		cfg := s.opts.Categories[name]
		u := &pulsev1.StorageCategoryUsage{Name: name, Path: cfg.Path, Enabled: cfg.Enabled, QuotaBytes: cfg.MaxSize}
		if c := s.cats[name]; c != nil {
			u.UsedBytes = c.used
			st.UsedBytes += c.used
			if !c.vol.writable() {
				st.BufferedBytes += c.qsize
			}
		}
		st.Categories = append(st.Categories, u)
	}
	if c := s.cats[State]; c != nil && !c.vol.writable() {
		for _, d := range s.states {
			st.BufferedBytes += uint64(len(d))
		}
	}
	return st
}

func stateName(st pulsev1.StorageState) string {
	return strings.TrimPrefix(st.String(), "STORAGE_STATE_")
}

// StateName is the short state name used in CLI output ("OK", "LOW_SPACE").
func StateName(st pulsev1.StorageState) string { return stateName(st) }

func human(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%s", float64(b)/float64(div), "KMGTPE"[exp:exp+1])
}
