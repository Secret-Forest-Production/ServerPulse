package storage

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

var (
	stOK          = pulsev1.StorageState_STORAGE_STATE_OK
	stLow         = pulsev1.StorageState_STORAGE_STATE_LOW_SPACE
	stQuota       = pulsev1.StorageState_STORAGE_STATE_QUOTA_REACHED
	stUnavailable = pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE
	stError       = pulsev1.StorageState_STORAGE_STATE_ERROR
)

// env is a store on a temp dir with a fake disk and clock.
type env struct {
	t       *testing.T
	dir     string
	opts    Options
	free    uint64
	sameDev bool
	now     time.Time
	logs    *bytes.Buffer
}

func newEnv(t *testing.T, mutate func(*config.Storage)) *env {
	t.Helper()
	e := &env{t: t, dir: filepath.Join(t.TempDir(), "data"), free: 100 << 30,
		now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), logs: &bytes.Buffer{}}
	cfg := config.DefaultAgent().Storage
	cfg.DataDir = e.dir
	cfg.Categories = map[string]config.StorageCategory{}
	if mutate != nil {
		mutate(&cfg)
	}
	e.opts = FromConfig(cfg, "stb-1", "")
	e.opts.SameDeviceAsRoot = func(string) (bool, error) { return e.sameDev, nil }
	e.opts.DiskUsage = func(string) (uint64, uint64, error) { return e.free, 200 << 30, nil }
	e.opts.Now = func() time.Time { return e.now }
	return e
}

func (e *env) open() *Store {
	s := Open(e.opts, slog.New(slog.NewTextHandler(e.logs, nil)))
	e.t.Cleanup(s.closeLocks) // Windows cannot delete an open file
	return s
}

func enable(name string, c config.StorageCategory) func(*config.Storage) {
	return func(s *config.Storage) {
		on := true
		c.Enabled = &on
		s.Categories[name] = c
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAppendFlushesToCategoryFiles(t *testing.T) {
	e := newEnv(t, func(s *config.Storage) {
		enable("logs", config.StorageCategory{})(s)
	})
	s := e.open()
	if st := s.Status(); st.GetState() != stOK {
		t.Fatalf("state = %v: %s", st.GetState(), st.GetMessage())
	}
	s.Append(Audit, []byte(`{"event":"container_action"}`))
	s.Append(Logs, []byte("{\"msg\":\"hello\"}\n"))
	s.flush()

	if got := read(t, filepath.Join(e.dir, "audit", "audit.jsonl")); got != "{\"event\":\"container_action\"}\n" {
		t.Fatalf("audit file = %q", got)
	}
	if got := read(t, filepath.Join(e.dir, "logs", "agent.jsonl")); got != "{\"msg\":\"hello\"}\n" {
		t.Fatalf("logs file = %q", got)
	}
	st := s.Status()
	if st.GetUsedBytes() == 0 || st.GetDataDir() != e.dir || st.GetQuotaBytes() != 512<<20 {
		t.Fatalf("status = %v", st)
	}
	for _, c := range st.GetCategories() {
		if c.GetName() == "audit" && (!c.GetEnabled() || c.GetUsedBytes() == 0 || c.GetQuotaBytes() != 128<<20) {
			t.Errorf("audit usage = %v", c)
		}
		if c.GetName() == "history" && c.GetEnabled() {
			t.Error("history should be disabled by default")
		}
	}
	if !exists(filepath.Join(e.dir, lockFile)) {
		t.Error("lock file not created")
	}
}

func TestMountGuardNeverWritesToEMMC(t *testing.T) {
	e := newEnv(t, func(s *config.Storage) { s.RequireMount = true })
	if err := os.MkdirAll(e.dir, 0o700); err != nil { // the empty mount point
		t.Fatal(err)
	}
	s := e.open()
	st := s.Status()
	if st.GetState() != stUnavailable || !strings.Contains(st.GetMessage(), MarkerFile) {
		t.Fatalf("no marker: state = %v %q", st.GetState(), st.GetMessage())
	}
	s.Append(Audit, []byte(`{"n":1}`))
	s.WriteState("workers.pb", []byte("snap"))
	s.flush()
	if entries, _ := os.ReadDir(e.dir); len(entries) != 0 {
		t.Fatalf("wrote to the mount point: %v", entries)
	}
	if got := s.Status().GetBufferedBytes(); got == 0 {
		t.Fatal("entries should be buffered in RAM")
	}
	if got, err := s.ReadState("workers.pb"); err != nil || string(got) != "snap" {
		t.Fatalf("pending state = %q, %v", got, err)
	}

	// Marker present but still the root filesystem: still not mounted.
	if _, err := Prepare(e.dir, "stb-1", e.now); err != nil {
		t.Fatal(err)
	}
	e.sameDev = true
	s.check()
	if st := s.Status(); st.GetState() != stUnavailable || !strings.Contains(st.GetMessage(), "root filesystem") {
		t.Fatalf("same device: %v %q", st.GetState(), st.GetMessage())
	}

	// The drive is mounted: the buffer is flushed (STOR-08).
	e.sameDev = false
	s.check()
	s.flush()
	if got := read(t, filepath.Join(e.dir, "audit", "audit.jsonl")); got != "{\"n\":1}\n" {
		t.Fatalf("audit after recovery = %q", got)
	}
	if got := read(t, filepath.Join(e.dir, "state", "workers.pb")); got != "snap" {
		t.Fatalf("state after recovery = %q", got)
	}
	if st := s.Status(); st.GetState() != stOK || st.GetBufferedBytes() != 0 {
		t.Fatalf("after recovery: %v", st)
	}
}

func TestRAMBufferEvictsLogsBeforeAudit(t *testing.T) {
	e := newEnv(t, func(s *config.Storage) {
		s.RequireMount = true
		s.MemoryBuffer = 100
		enable("logs", config.StorageCategory{})(s)
	})
	s := e.open()
	s.Append(Audit, []byte(strings.Repeat("a", 39))) // 40 bytes with newline
	s.Append(Logs, []byte(strings.Repeat("l", 39)))
	s.Append(Audit, []byte(strings.Repeat("b", 39))) // needs room: the log line goes
	s.mu.Lock()
	audit, logs := len(s.cats[Audit].queue), len(s.cats[Logs].queue)
	s.mu.Unlock()
	if audit != 2 || logs != 0 {
		t.Fatalf("queued audit=%d logs=%d, want 2/0", audit, logs)
	}
	if st := s.Status(); st.GetDroppedEntries() != 1 || st.GetBufferedBytes() != 80 {
		t.Fatalf("status = %v", st)
	}
}

func TestOnUnavailableDrop(t *testing.T) {
	e := newEnv(t, func(s *config.Storage) {
		s.RequireMount = true
		s.OnUnavailable = "drop"
	})
	s := e.open()
	s.Append(Audit, []byte(`{}`))
	if st := s.Status(); st.GetBufferedBytes() != 0 || st.GetDroppedEntries() != 1 {
		t.Fatalf("status = %v", st)
	}
}

func TestLowSpacePausesNonCritical(t *testing.T) {
	e := newEnv(t, enable("logs", config.StorageCategory{}))
	e.free = 100 << 20 // < min_free 1GB
	s := e.open()
	if st := s.Status(); st.GetState() != stLow {
		t.Fatalf("state = %v", st.GetState())
	}
	s.Append(Logs, []byte(`{"msg":"x"}`))
	s.Append(Audit, []byte(`{"event":"y"}`))
	s.flush()
	if exists(filepath.Join(e.dir, "logs", "agent.jsonl")) {
		t.Fatal("logs written while low on space")
	}
	if !exists(filepath.Join(e.dir, "audit", "audit.jsonl")) {
		t.Fatal("audit must still be written")
	}
}

func gunzip(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRotationCompressesAndRetentionDeletes(t *testing.T) {
	e := newEnv(t, enable("audit", config.StorageCategory{MaxSize: 1 << 20, RotateSize: 100, Retention: config.Duration(24 * time.Hour)}))
	s := e.open()
	line := strings.Repeat("x", 59) // 60 bytes with newline
	for i := range 3 {
		s.Append(Audit, []byte(line))
		s.flush()
		e.now = e.now.Add(time.Second * time.Duration(i+1))
	}
	dir := filepath.Join(e.dir, "audit")
	files, err := rotatedFiles(dir, "audit")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("rotated files = %v, want 2", files)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.path, ".jsonl.gz") {
			t.Fatalf("not compressed: %s", f.path)
		}
		if got := gunzip(t, f.path); got != line+"\n" {
			t.Fatalf("rotated content = %q", got)
		}
	}
	if got := read(t, filepath.Join(dir, "audit.jsonl")); got != line+"\n" {
		t.Fatalf("active = %q", got)
	}

	// Older than retention: deleted on the next check.
	old := e.now.Add(-48 * time.Hour)
	if err := os.Chtimes(files[0].path, old, old); err != nil {
		t.Fatal(err)
	}
	s.check()
	if exists(files[0].path) || !exists(files[1].path) {
		t.Fatal("retention should delete only the expired file")
	}
}

func TestQuotaIsNeverExceeded(t *testing.T) {
	e := newEnv(t, enable("audit", config.StorageCategory{MaxSize: 1000, RotateSize: 300}))
	e.opts.MaxSize = 1 << 20
	s := e.open()
	for i := range 200 {
		s.Append(Audit, []byte(fmt.Sprintf(`{"i":%04d,"pad":"%s"}`, i, strings.Repeat("p", 40))))
		s.flush()
		e.now = e.now.Add(time.Second)
		used, _ := dirSize(filepath.Join(e.dir, "audit"))
		if used > 1000 {
			t.Fatalf("after %d entries the category uses %d bytes > quota 1000", i+1, used)
		}
	}
	if st := s.Status(); st.GetState() != stQuota {
		t.Fatalf("state = %v, want QUOTA_REACHED", st.GetState())
	}
	// The newest entry is kept; the oldest rotated files went first.
	if got := read(t, filepath.Join(e.dir, "audit", "audit.jsonl")); !strings.Contains(got, `"i":0199`) {
		t.Fatalf("newest entry missing from active file: %q", got)
	}
}

func TestTotalQuotaPrunesOtherCategories(t *testing.T) {
	e := newEnv(t, func(s *config.Storage) {
		enable("audit", config.StorageCategory{MaxSize: 600, RotateSize: 100})(s)
		enable("logs", config.StorageCategory{MaxSize: 600, RotateSize: 100})(s)
	})
	e.opts.MaxSize = 700
	s := e.open()
	line := strings.Repeat("x", 59)
	for i := range 30 {
		s.Append(Logs, []byte(line))
		s.Append(Audit, []byte(line))
		s.flush()
		e.now = e.now.Add(time.Second)
		a, _ := dirSize(filepath.Join(e.dir, "audit"))
		l, _ := dirSize(filepath.Join(e.dir, "logs"))
		if a+l > 700 {
			t.Fatalf("round %d: total %d > 700", i, a+l)
		}
	}
}

func TestStateRoundTripAtomic(t *testing.T) {
	e := newEnv(t, nil)
	s := e.open()
	s.WriteState("workers.pb", []byte("v1"))
	s.flush()
	s.WriteState("workers.pb", []byte("version 2"))
	s.flush()
	got, err := s.ReadState("workers.pb")
	if err != nil || string(got) != "version 2" {
		t.Fatalf("ReadState = %q, %v", got, err)
	}
	if exists(filepath.Join(e.dir, "state", "workers.pb.tmp")) {
		t.Fatal("temp file left behind")
	}
	s.WriteState("../escape", []byte("x"))
	s.flush()
	if exists(filepath.Join(e.dir, "escape")) {
		t.Fatal("state name escaped the state dir")
	}
}

func TestInspectCreatesNothing(t *testing.T) {
	e := newEnv(t, nil)
	st := Inspect(e.opts)
	if st.GetState() != stUnavailable || !strings.Contains(st.GetMessage(), "does not exist yet") {
		t.Fatalf("inspect = %v %q", st.GetState(), st.GetMessage())
	}
	if exists(e.dir) {
		t.Fatal("Inspect created the data dir")
	}

	s := e.open()
	s.Append(Audit, []byte(`{}`))
	s.flush()
	s.closeLocks()
	if st := Inspect(e.opts); st.GetState() != stOK || st.GetUsedBytes() == 0 {
		t.Fatalf("inspect after writes = %v", st)
	}
}

func TestSecondAgentOnSameDirIsRefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("flock is Linux-only")
	}
	e := newEnv(t, nil)
	first := e.open()
	defer first.closeLocks()
	second := e.open()
	if st := second.Status(); st.GetState() != stError || !strings.Contains(st.GetMessage(), "another serverpulse agent") {
		t.Fatalf("second store = %v %q", st.GetState(), st.GetMessage())
	}
}

func TestWriterAndDisabledCategory(t *testing.T) {
	e := newEnv(t, nil)
	s := e.open()
	h := slog.New(slog.NewJSONHandler(s.Writer(Audit), nil))
	h.Info("audit", "event", "container_action")
	s.Append(Logs, []byte("ignored: logs is disabled")) // disabled by default
	s.flush()
	if got := read(t, filepath.Join(e.dir, "audit", "audit.jsonl")); !strings.Contains(got, `"event":"container_action"`) || strings.Count(got, "\n") != 1 {
		t.Fatalf("audit = %q", got)
	}
	if exists(filepath.Join(e.dir, "logs")) {
		t.Fatal("disabled category created a directory")
	}
}

func TestPrepareKeepsExistingMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hdd")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if created, err := Prepare(dir, "stb-1", t0); err != nil || !created {
		t.Fatalf("first prepare: %v %v", created, err)
	}
	if created, err := Prepare(dir, "stb-2", t0.Add(time.Hour)); err != nil || created {
		t.Fatalf("second prepare: %v %v", created, err)
	}
	m, err := ReadMarker(dir)
	if err != nil || m.NodeID != "stb-1" || !m.CreatedAt.Equal(t0) {
		t.Fatalf("marker = %+v, %v", m, err)
	}
}
