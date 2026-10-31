// Package cliconfig loads the CLI client config (PRD §9.2):
// endpoints to connect to, the access token, and UI preferences.
package cliconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

// SystemPath is the shared config for every user on a node (Linux only).
const SystemPath = "/etc/serverpulse/cli.yaml"

type Config struct {
	Token     string     `yaml:"token"`
	Endpoints []Endpoint `yaml:"endpoints"`
	Fallback  Fallback   `yaml:"fallback"`
	DataDir   string     `yaml:"data_dir"`
	UI        UI         `yaml:"ui"`
}

type Endpoint struct {
	Name        string         `yaml:"name"`
	Address     string         `yaml:"address"`
	Token       string         `yaml:"token,omitempty"`
	Fallback    []FallbackNode `yaml:"fallback,omitempty"`
	Compression string         `yaml:"compression,omitempty"`
}

type FallbackNode struct {
	NodeID  string `yaml:"node_id"`
	Address string `yaml:"address"`
}

type Fallback struct {
	Enabled          bool            `yaml:"enabled"`
	After            config.Duration `yaml:"after"`
	RecoverSnapshots int             `yaml:"recover_snapshots"`
}

type UI struct {
	RefreshInterval config.Duration `yaml:"refresh_interval"`
	Theme           string          `yaml:"theme"`
	NodeOrder       []string        `yaml:"node_order"`
	ConfirmActions  bool            `yaml:"confirm_actions"`
	LogBufferLines  int             `yaml:"log_buffer_lines"`
	LogDefaultTail  int             `yaml:"log_default_tail"`
}

func Default() Config {
	return Config{
		Fallback: Fallback{Enabled: true, After: config.Duration(10 * time.Second), RecoverSnapshots: 2},
		UI: UI{
			RefreshInterval: config.Duration(2 * time.Second),
			Theme:           "auto",
			ConfirmActions:  true,
			LogBufferLines:  5000,
			LogDefaultTail:  200,
		},
	}
}

// Loaded is a parsed config plus where it came from and non-fatal warnings
// (e.g. loose file permissions) the caller should show.
type Loaded struct {
	Config   Config
	Path     string
	Warnings []string
}

// SearchPaths returns the lookup order: --config, SERVERPULSE_CONFIG, the
// per-user file, then the shared system file.
func SearchPaths(flag string) []string {
	if flag != "" {
		return []string{flag}
	}
	if env := os.Getenv("SERVERPULSE_CONFIG"); env != "" {
		return []string{env}
	}
	var paths []string
	if p, err := UserPath(); err == nil {
		paths = append(paths, p)
	}
	if runtime.GOOS != "windows" {
		paths = append(paths, SystemPath)
	}
	return paths
}

// UserPath is ~/.config/serverpulse/config.yaml (Linux/macOS) or
// %APPDATA%\serverpulse\config.yaml (Windows).
func UserPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "serverpulse", "config.yaml"), nil
}

// ErrNotFound means no config file exists at any search path.
var ErrNotFound = errors.New("no CLI config found; create one with `serverpulse config init`")

// Load finds and parses the first existing config in the search order.
func Load(flag string) (*Loaded, error) {
	for _, p := range SearchPaths(flag) {
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			if flag != "" {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		cfg, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		l := &Loaded{Config: *cfg, Path: p}
		if w := permissionWarning(p); w != "" {
			l.Warnings = append(l.Warnings, w)
		}
		return l, nil
	}
	return nil, ErrNotFound
}

func Parse(raw []byte) (*Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader([]byte(os.ExpandEnv(string(raw)))))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("config is empty; create one with `serverpulse config init`")
		}
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// TokenFor returns the token used for an endpoint: SERVERPULSE_TOKEN wins,
// then the endpoint's own token, then the global one.
func (c *Config) TokenFor(ep Endpoint) string {
	if env := os.Getenv("SERVERPULSE_TOKEN"); env != "" {
		return env
	}
	if ep.Token != "" {
		return ep.Token
	}
	return c.Token
}

func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if len(c.Endpoints) == 0 {
		add("endpoints: at least one endpoint is required")
	}
	names := map[string]bool{}
	for i, ep := range c.Endpoints {
		switch {
		case ep.Name == "":
			add("endpoints[%d]: name is required", i)
		case names[ep.Name]:
			add("endpoints[%d]: duplicate name %q", i, ep.Name)
		}
		names[ep.Name] = true
		if _, _, err := net.SplitHostPort(ep.Address); err != nil {
			add("endpoints[%d] (%s): address %q must be host:port", i, ep.Name, ep.Address)
		}
		if c.TokenFor(ep) == "" {
			add("endpoints[%d] (%s): no token (set token: at the top level or per endpoint)", i, ep.Name)
		}
		if ep.Compression != "" && ep.Compression != "gzip" {
			add("endpoints[%d] (%s): compression must be empty or \"gzip\"", i, ep.Name)
		}
		for j, f := range ep.Fallback {
			if _, _, err := net.SplitHostPort(f.Address); err != nil || f.NodeID == "" {
				add("endpoints[%d].fallback[%d]: needs node_id and host:port address", i, j)
			}
		}
	}
	if c.UI.RefreshInterval <= 0 {
		add("ui.refresh_interval must be > 0")
	}
	switch c.UI.Theme {
	case "auto", "dark", "light":
	default:
		add("ui.theme must be auto, dark or light")
	}
	return errors.Join(errs...)
}

// Marshal renders the config as YAML with a short header comment.
func Marshal(c *Config) ([]byte, error) {
	body, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	header := "# ServerPulse CLI config. Reference: prd.md section 9.2\n" +
		"# Check it with: serverpulse config validate\n\n"
	return append([]byte(header), body...), nil
}

func permissionWarning(path string) string {
	if runtime.GOOS == "windows" || path == SystemPath {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Sprintf("%s contains a token but has permissions %o; run: chmod 600 %s", path, fi.Mode().Perm(), path)
	}
	return ""
}

// ParseEndpointFlag parses "name=host:port".
func ParseEndpointFlag(s string) (Endpoint, error) {
	name, addr, ok := strings.Cut(s, "=")
	if !ok || name == "" || addr == "" {
		return Endpoint{}, fmt.Errorf("endpoint %q must look like name=host:port", s)
	}
	return Endpoint{Name: name, Address: addr}, nil
}
