// Package config loads and validates the agent configuration (PRD §9.1).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
)

const DefaultAgentPath = "/etc/serverpulse/agent.yaml"

type Agent struct {
	NodeID                string      `yaml:"node_id"`
	DisplayName           string      `yaml:"display_name"`
	Mode                  string      `yaml:"mode"`
	Listen                string      `yaml:"listen"`
	AllowNonTailscaleBind bool        `yaml:"allow_non_tailscale_bind"`
	AdvertiseAddress      string      `yaml:"advertise_address"`
	Auth                  Auth        `yaml:"auth"`
	Collector             Collector   `yaml:"collector"`
	Stream                Stream      `yaml:"stream"`
	Actions               Actions     `yaml:"actions"`
	Logs                  Logs        `yaml:"logs"`
	Storage               Storage     `yaml:"storage"`
	Workers               []Worker    `yaml:"workers"`
	ClusterClient         ClusterAuth       `yaml:"cluster_client"`
	Log                   Log               `yaml:"log"`
	HealthCheck           HealthCheckConfig `yaml:"healthcheck"`
}

type Auth struct {
	Tokens             []Token `yaml:"tokens"`
	ClusterTokenSHA256 string  `yaml:"cluster_token_sha256"`
}

type Token struct {
	Name   string `yaml:"name"`
	SHA256 string `yaml:"sha256"`
	Scope  string `yaml:"scope"`
}

type Collector struct {
	SampleInterval      Duration `yaml:"sample_interval"`
	DockerListInterval  Duration `yaml:"docker_list_interval"`
	DockerStatsInterval Duration `yaml:"docker_stats_interval"`
	DiskMountInclude    []string `yaml:"disk_mount_include"`
	NetInterfaceExclude []string `yaml:"net_interface_exclude"`
	DockerSocket        string   `yaml:"docker_socket"`
	// DisableDocker turns the Docker collector off entirely (e.g. a node
	// without Docker), instead of reporting a connection error forever.
	DisableDocker bool `yaml:"disable_docker"`
}

type Stream struct {
	Interval     Duration `yaml:"interval"`
	StaleAfter   Duration `yaml:"stale_after"`
	OfflineAfter Duration `yaml:"offline_after"`
}

type Actions struct {
	ReadOnly            bool     `yaml:"read_only"`
	StopTimeout         Duration `yaml:"stop_timeout"`
	ProtectedContainers []string `yaml:"protected_containers"`
}

type Logs struct {
	Enabled     bool   `yaml:"enabled"`
	MaxStreams  int    `yaml:"max_streams"`
	DefaultTail uint32 `yaml:"default_tail"`
	MaxTail     uint32 `yaml:"max_tail"`
}

type Storage struct {
	DataDir        string                     `yaml:"data_dir"`
	RequireMount   bool                       `yaml:"require_mount"`
	MaxSize        ByteSize                   `yaml:"max_size"`
	MinFree        ByteSize                   `yaml:"min_free"`
	MinFreePercent float64                    `yaml:"min_free_percent"`
	FlushInterval  Duration                   `yaml:"flush_interval"`
	OnUnavailable  string                     `yaml:"on_unavailable"`
	MemoryBuffer   ByteSize                   `yaml:"memory_buffer"`
	Categories     map[string]StorageCategory `yaml:"categories"`
	Paths          map[string]string          `yaml:"paths"`
}

// StorageCategory is one category as written in the file. Unset fields
// take the category's default (see StorageCategories), so
// `audit: { max_size: 64MB }` keeps audit enabled.
type StorageCategory struct {
	Enabled    *bool    `yaml:"enabled"`
	MaxSize    ByteSize `yaml:"max_size"`
	RotateSize ByteSize `yaml:"rotate_size"`
	Retention  Duration `yaml:"retention"`
}

// ResolvedCategory is a storage category with every default applied.
type ResolvedCategory struct {
	Enabled    bool
	MaxSize    uint64 // 0 = no own quota (still counts toward storage.max_size)
	RotateSize uint64 // 0 = never rotated (state)
	Retention  time.Duration
}

// StorageCategoryNames lists the categories in display order.
var StorageCategoryNames = []string{"audit", "logs", "state", "history"}

const day = 24 * time.Hour

// defaultCategories follows PRD §4.E.1 and the §9.1 example.
var defaultCategories = map[string]ResolvedCategory{
	"audit":   {Enabled: true, MaxSize: 128 << 20, RotateSize: 10 << 20, Retention: 90 * day},
	"logs":    {Enabled: false, MaxSize: 256 << 20, RotateSize: 10 << 20, Retention: 7 * day},
	"state":   {Enabled: true},
	"history": {Enabled: false, MaxSize: 128 << 20, RotateSize: 10 << 20, Retention: 7 * day},
}

// StorageCategories returns every known category with defaults applied to
// whatever the file left unset.
func (s Storage) StorageCategories() map[string]ResolvedCategory {
	out := make(map[string]ResolvedCategory, len(defaultCategories))
	for name, def := range defaultCategories {
		r := def
		if c, ok := s.Categories[name]; ok {
			if c.Enabled != nil {
				r.Enabled = *c.Enabled
			}
			if c.MaxSize > 0 {
				r.MaxSize = uint64(c.MaxSize)
			}
			if c.RotateSize > 0 {
				r.RotateSize = uint64(c.RotateSize)
			}
			if c.Retention > 0 {
				r.Retention = c.Retention.D()
			}
		}
		out[name] = r
	}
	return out
}

// CategoryPath is where a category's files live: storage.paths.<name>, or
// <data_dir>/<name>.
func (s Storage) CategoryPath(name string) string {
	if p := s.Paths[name]; p != "" {
		return p
	}
	return strings.TrimRight(s.DataDir, "/\\") + "/" + name
}

type Worker struct {
	NodeID      string `yaml:"node_id"`
	DisplayName string `yaml:"display_name"`
	Address     string `yaml:"address"`
}

type ClusterAuth struct {
	Token string `yaml:"token"`
}

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	Output string `yaml:"output"`
}

// HealthCheckConfig configures the auto-heal & hardware disk guard engine.
type HealthCheckConfig struct {
	Enabled           bool          `yaml:"enabled"`
	Interval          Duration      `yaml:"interval"`
	StartupDelay      Duration      `yaml:"startup_delay"`
	Mounts            []MountTarget `yaml:"mounts"`
	AutoMount         bool          `yaml:"auto_mount"`
	AutoRestartDocker bool          `yaml:"auto_restart_docker"`
	DockerService     string        `yaml:"docker_service"`
	MaxAttempts       int           `yaml:"max_attempts"`
	Cooldown          Duration      `yaml:"cooldown"`
	HealthyResetAfter Duration      `yaml:"healthy_reset_after"`
	CommandTimeout    Duration      `yaml:"command_timeout"`
}

// MountTarget describes one external mount point to monitor and heal.
type MountTarget struct {
	Path       string `yaml:"path"`
	DeviceHint string `yaml:"device_hint"`
	MarkerFile string `yaml:"marker_file"`
}

// DefaultAgent returns the defaults from PRD §7 and §9.1. Values in the
// config file override them.
func DefaultAgent() Agent {
	return Agent{
		Mode:   "worker",
		Listen: "tailscale:7443",
		Collector: Collector{
			SampleInterval:      Duration(2 * time.Second),
			DockerListInterval:  Duration(5 * time.Second),
			DockerStatsInterval: Duration(10 * time.Second),
			NetInterfaceExclude: []string{"lo", "docker0", "veth*", "br-*", "sit*", "ip6tnl*", "tunl*", "ip6gre*", "gre*"},
		},
		Stream: Stream{
			Interval:     Duration(2 * time.Second),
			StaleAfter:   Duration(6 * time.Second),
			OfflineAfter: Duration(30 * time.Second),
		},
		Actions: Actions{StopTimeout: Duration(10 * time.Second)},
		Logs:    Logs{Enabled: true, MaxStreams: 4, DefaultTail: 200, MaxTail: 5000},
		Storage: Storage{
			DataDir:        "/var/lib/serverpulse",
			MaxSize:        512 << 20,
			MinFree:        1 << 30,
			MinFreePercent: 5,
			FlushInterval:  Duration(30 * time.Second),
			OnUnavailable:  "memory",
			MemoryBuffer:   8 << 20,
		},
		Log: Log{Level: "info", Format: "json", Output: "journald"},
		HealthCheck: HealthCheckConfig{
			Enabled:           false,
			Interval:          Duration(20 * time.Second),
			StartupDelay:      Duration(5 * time.Second),
			AutoMount:         true,
			AutoRestartDocker: true,
			DockerService:     "docker.service",
			MaxAttempts:       3,
			Cooldown:          Duration(60 * time.Second),
			HealthyResetAfter: Duration(5 * time.Minute),
			CommandTimeout:    Duration(25 * time.Second),
		},
	}
}

// LoadAgent reads, env-expands, parses and validates an agent config.
// Unknown keys are rejected so typos do not silently fall back to defaults.
func LoadAgent(path string) (*Agent, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := checkPermissions(path); err != nil {
		return nil, err
	}
	cfg, err := ParseAgent(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func ParseAgent(raw []byte) (*Agent, error) {
	expanded := []byte(os.ExpandEnv(string(raw)))
	if err := checkTopLevel(expanded); err != nil {
		return nil, err
	}
	cfg := DefaultAgent()
	dec := yaml.NewDecoder(bytes.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if cfg.DisplayName == "" {
		cfg.DisplayName = cfg.NodeID
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// checkTopLevel turns the most common editing mistakes (an empty file, or
// pasting only the `token new` snippet) into an actionable message instead
// of yaml's "cannot unmarshal !!seq into config.Agent".
func checkTopLevel(raw []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return errors.New("config is empty; start from deploy/agent.example.yaml")
	}
	top := doc.Content[0]
	switch top.Kind {
	case yaml.MappingNode:
		return nil
	case yaml.SequenceNode:
		return fmt.Errorf("line %d: the file starts with a list item (\"- ...\"), but the config must start with settings like \"node_id: stb-1\". "+
			"The snippet from `serverpulse agent token new` belongs under auth: → tokens:, not at the top of the file", top.Line)
	default:
		return fmt.Errorf("line %d: the config must be a set of \"key: value\" settings (e.g. \"node_id: stb-1\")", top.Line)
	}
}

var (
	nodeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Validate returns every problem found, joined, so a user can fix the whole
// file in one pass.
func (c *Agent) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !nodeIDRe.MatchString(c.NodeID) {
		add("node_id %q must match %s", c.NodeID, nodeIDRe)
	}
	if c.Mode != "master" && c.Mode != "worker" {
		add("mode must be \"master\" or \"worker\", got %q", c.Mode)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		add("listen %q: %v", c.Listen, err)
	} else if !c.AllowNonTailscaleBind {
		if err := netutil.CheckBindHost(c.Listen); err != nil {
			add("listen: %v", err)
		}
	}
	if c.AdvertiseAddress != "" {
		if _, _, err := net.SplitHostPort(c.AdvertiseAddress); err != nil {
			add("advertise_address %q: %v", c.AdvertiseAddress, err)
		}
	}

	if len(c.Auth.Tokens) == 0 {
		add("auth.tokens: at least one token is required (create one with `serverpulse agent token new`)")
	}
	names := map[string]bool{}
	for i, t := range c.Auth.Tokens {
		if t.Name == "" {
			add("auth.tokens[%d]: name is required", i)
		} else if names[t.Name] {
			add("auth.tokens[%d]: duplicate name %q", i, t.Name)
		}
		names[t.Name] = true
		if !sha256Re.MatchString(t.SHA256) {
			add("auth.tokens[%d] (%s): sha256 must be 64 lowercase hex characters", i, t.Name)
		}
		if t.Scope != "read" && t.Scope != "admin" {
			add("auth.tokens[%d] (%s): scope must be \"read\" or \"admin\", got %q", i, t.Name, t.Scope)
		}
	}
	if h := c.Auth.ClusterTokenSHA256; h != "" && !sha256Re.MatchString(h) {
		add("auth.cluster_token_sha256 must be 64 lowercase hex characters")
	}

	positive := map[string]Duration{
		"collector.sample_interval":      c.Collector.SampleInterval,
		"collector.docker_list_interval": c.Collector.DockerListInterval,
		"stream.interval":                c.Stream.Interval,
		"stream.stale_after":             c.Stream.StaleAfter,
		"stream.offline_after":           c.Stream.OfflineAfter,
		"actions.stop_timeout":           c.Actions.StopTimeout,
	}
	for name, d := range positive {
		if d <= 0 {
			add("%s must be > 0", name)
		}
	}
	if c.Collector.DockerStatsInterval < 0 {
		add("collector.docker_stats_interval must be >= 0 (0 disables stats)")
	}
	if c.Stream.OfflineAfter < c.Stream.StaleAfter {
		add("stream.offline_after must be >= stream.stale_after")
	}

	if c.Logs.MaxStreams < 1 {
		add("logs.max_streams must be >= 1")
	}
	if c.Logs.DefaultTail > c.Logs.MaxTail {
		add("logs.default_tail must be <= logs.max_tail")
	}

	if !strings.HasPrefix(c.Storage.DataDir, "/") && !isWindowsAbs(c.Storage.DataDir) {
		add("storage.data_dir must be an absolute path")
	}
	if c.Storage.OnUnavailable != "memory" && c.Storage.OnUnavailable != "drop" {
		add("storage.on_unavailable must be \"memory\" or \"drop\"")
	}
	for name := range c.Storage.Categories {
		if _, ok := defaultCategories[name]; !ok {
			add("storage.categories: unknown category %q (known: %s)", name, strings.Join(StorageCategoryNames, ", "))
		}
	}
	for name, p := range c.Storage.Paths {
		if _, ok := defaultCategories[name]; !ok {
			add("storage.paths: unknown category %q", name)
		}
		if !strings.HasPrefix(p, "/") && !isWindowsAbs(p) {
			add("storage.paths.%s must be an absolute path", name)
		}
	}
	if c.Storage.MaxSize == 0 {
		add("storage.max_size must be > 0")
	}
	if c.Storage.MinFreePercent < 0 || c.Storage.MinFreePercent >= 100 {
		add("storage.min_free_percent must be between 0 and 100")
	}
	if c.Storage.FlushInterval <= 0 {
		add("storage.flush_interval must be > 0")
	}
	if c.Storage.OnUnavailable == "memory" && c.Storage.MemoryBuffer == 0 {
		add("storage.memory_buffer must be > 0 when on_unavailable is memory")
	}
	var catTotal uint64
	cats := c.Storage.StorageCategories()
	for _, name := range StorageCategoryNames {
		cat := cats[name]
		if !cat.Enabled {
			continue
		}
		catTotal += cat.MaxSize
		if cat.RotateSize > 0 && cat.MaxSize > 0 && cat.RotateSize > cat.MaxSize {
			add("storage.categories.%s: rotate_size (%d) must be <= max_size (%d)", name, cat.RotateSize, cat.MaxSize)
		}
	}
	if catTotal > uint64(c.Storage.MaxSize) {
		add("storage.categories: max_size of the enabled categories adds up to %d, more than storage.max_size (%d)", catTotal, c.Storage.MaxSize)
	}
	if (c.Log.Output == "file" || c.Log.Output == "both") && !cats["logs"].Enabled {
		add("log.output %q writes to the storage category \"logs\"; set storage.categories.logs.enabled: true", c.Log.Output)
	}

	if c.Mode == "master" {
		ids := map[string]bool{c.NodeID: true}
		for i, w := range c.Workers {
			if !nodeIDRe.MatchString(w.NodeID) {
				add("workers[%d]: node_id %q is invalid", i, w.NodeID)
			} else if ids[w.NodeID] {
				add("workers[%d]: duplicate node_id %q", i, w.NodeID)
			}
			ids[w.NodeID] = true
			if _, _, err := net.SplitHostPort(w.Address); err != nil {
				add("workers[%d] (%s): address %q: %v", i, w.NodeID, w.Address, err)
			}
		}
		if len(c.Workers) > 0 && c.ClusterClient.Token == "" {
			add("cluster_client.token is required when workers are configured")
		}
	} else if len(c.Workers) > 0 {
		add("workers is only valid in master mode")
	}

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level must be debug, info, warn or error")
	}
	if c.Log.Format != "json" && c.Log.Format != "text" {
		add("log.format must be json or text")
	}
	switch c.Log.Output {
	case "journald", "file", "both":
	default:
		add("log.output must be journald, file or both")
	}

	return errors.Join(errs...)
}

func isWindowsAbs(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// checkPermissions enforces SEC-09: the file holds token hashes and the
// cluster token, so it must not be readable by other users.
func checkPermissions(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has permissions %o; must not be accessible by group/others (chmod 600)", path, fi.Mode().Perm())
	}
	return nil
}
