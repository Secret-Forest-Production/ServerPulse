package agent

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/template"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"quote": strconv.Quote,
}).ParseFS(templateFS, "templates/*.tmpl"))

// ConfigParams fills templates/agent.yaml.tmpl.
type ConfigParams struct {
	Generator          string // the command that produced the file, for the header comment
	NodeID             string
	DisplayName        string
	Mode               string
	Listen             string
	Tokens             []config.Token
	ClusterTokenSHA256 string // worker side
	ClusterToken       string // master side (plaintext)
	Workers            []config.Worker
}

// RenderConfig renders an agent.yaml and verifies it parses and validates,
// so a generated file is never one the agent would refuse.
func RenderConfig(p ConfigParams) ([]byte, error) {
	if p.DisplayName == "" {
		p.DisplayName = p.NodeID
	}
	if p.Listen == "" {
		p.Listen = "tailscale:7443"
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "agent.yaml.tmpl", p); err != nil {
		return nil, err
	}
	if _, err := config.ParseAgent(buf.Bytes()); err != nil {
		return nil, fmt.Errorf("generated config is invalid: %w", err)
	}
	return buf.Bytes(), nil
}

type unitParams struct {
	BinPath    string
	ConfigPath string
	Group      string
}

func renderUnit(p unitParams) ([]byte, error) {
	var buf bytes.Buffer
	err := templates.ExecuteTemplate(&buf, "serverpulse-agent.service.tmpl", p)
	return buf.Bytes(), err
}

var nonNodeID = regexp.MustCompile(`[^a-z0-9-]+`)

// DefaultNodeID derives a valid node_id from the hostname.
func DefaultNodeID() string {
	h, err := os.Hostname()
	if err != nil {
		return "node-1"
	}
	id := strings.Trim(nonNodeID.ReplaceAllString(strings.ToLower(h), "-"), "-")
	if len(id) > 32 {
		id = strings.TrimRight(id[:32], "-")
	}
	if id == "" {
		return "node-1"
	}
	return id
}

// tokenSetup is the outcome of choosing a token for a new config: either an
// existing hash, or a freshly generated token whose plaintext must be shown
// to the user exactly once.
type tokenSetup struct {
	Token     config.Token
	Plaintext string // empty when an existing hash was supplied
}

func setupToken(name, scope, existingHash string) (tokenSetup, error) {
	if _, err := auth.ParseScope(scope); err != nil {
		return tokenSetup{}, err
	}
	if existingHash != "" {
		h := strings.ToLower(strings.TrimSpace(existingHash))
		if strings.HasPrefix(h, auth.TokenPrefix) {
			return tokenSetup{}, fmt.Errorf("--token-hash expects the sha256 hash, not the token itself; hash it with `serverpulse agent token hash`")
		}
		return tokenSetup{Token: config.Token{Name: name, SHA256: h, Scope: scope}}, nil
	}
	tok, err := auth.NewToken()
	if err != nil {
		return tokenSetup{}, err
	}
	return tokenSetup{Token: config.Token{Name: name, SHA256: auth.Hash(tok), Scope: scope}, Plaintext: tok}, nil
}
