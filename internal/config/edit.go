package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"

	"gopkg.in/yaml.v3"
)

// The helpers in this file change an existing agent.yaml for the
// `serverpulse agent worker ...` and `agent cluster ...` commands. They edit
// the YAML node tree instead of re-marshalling the Agent struct, so the
// user's comments, ordering and unset defaults survive, and every result is
// run through ParseAgent so an edit can never produce a config the agent
// would refuse to start with.

// ErrWorkerNotFound is returned (wrapped) by RemoveWorker for an unknown
// node_id, so callers can map it to a "not found" exit code.
var ErrWorkerNotFound = errors.New("unknown worker")

// RequireMaster explains that worker management only makes sense on the
// master, which is the node that dials the workers.
func RequireMaster(c *Agent) error {
	if c.Mode != "master" {
		return fmt.Errorf("this node %q is a %s (mode: %s); workers are managed on the master, run this command there",
			c.NodeID, c.Mode, c.Mode)
	}
	return nil
}

// AddWorker appends w to the master's workers list. The master must already
// have a cluster_client.token (see SetClusterClientToken), because the
// validator refuses workers without one.
func AddWorker(raw []byte, w Worker) ([]byte, error) {
	cfg, err := ParseAgent(raw)
	if err != nil {
		return nil, err
	}
	if err := RequireMaster(cfg); err != nil {
		return nil, err
	}
	if !nodeIDRe.MatchString(w.NodeID) {
		return nil, fmt.Errorf("node_id %q must match %s (e.g. stb-2)", w.NodeID, nodeIDRe)
	}
	if _, _, err := net.SplitHostPort(w.Address); err != nil {
		return nil, fmt.Errorf("address %q: %v", w.Address, err)
	}
	if w.NodeID == cfg.NodeID {
		return nil, fmt.Errorf("%q is this master's own node_id; a worker needs its own node_id", w.NodeID)
	}
	for _, e := range cfg.Workers {
		if e.NodeID == w.NodeID {
			return nil, fmt.Errorf("a worker with node_id %q already exists (%s); remove it first with `serverpulse agent worker remove %s`",
				w.NodeID, e.Address, w.NodeID)
		}
		if strings.EqualFold(e.Address, w.Address) {
			return nil, fmt.Errorf("%s is already configured as worker %q", w.Address, e.NodeID)
		}
	}

	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	seq := mappingValue(root, "workers")
	if seq == nil {
		seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		root.Content = append(root.Content, scalar("workers"), seq)
	} else if seq.Kind != yaml.SequenceNode {
		// `workers:` with no value decodes as null; turn it into a list.
		*seq = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", HeadComment: seq.HeadComment, LineComment: seq.LineComment}
	}
	// `workers: []` (as the template writes it) is a flow list; switch to
	// block style so the new entry reads like a hand-written one.
	seq.Style = 0

	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	item.Content = append(item.Content, scalar("node_id"), scalar(w.NodeID))
	if w.DisplayName != "" {
		item.Content = append(item.Content, scalar("display_name"), quoted(w.DisplayName))
	}
	item.Content = append(item.Content, scalar("address"), quoted(w.Address))
	seq.Content = append(seq.Content, item)

	return encodeValidated(doc)
}

// RemoveWorker deletes the worker with the given node_id. The cluster token
// is kept so other workers keep working.
func RemoveWorker(raw []byte, nodeID string) ([]byte, error) {
	cfg, err := ParseAgent(raw)
	if err != nil {
		return nil, err
	}
	if err := RequireMaster(cfg); err != nil {
		return nil, err
	}
	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	seq := mappingValue(root, "workers")
	if seq != nil && seq.Kind == yaml.SequenceNode {
		for i, item := range seq.Content {
			if n := mappingValue(item, "node_id"); n != nil && n.Value == nodeID {
				seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
				if len(seq.Content) == 0 {
					seq.Style = yaml.FlowStyle // write `workers: []`, as the template does
				}
				return encodeValidated(doc)
			}
		}
	}
	ids := make([]string, 0, len(cfg.Workers))
	for _, w := range cfg.Workers {
		ids = append(ids, w.NodeID)
	}
	known := "none configured"
	if len(ids) > 0 {
		known = "configured: " + strings.Join(ids, ", ")
	}
	return nil, fmt.Errorf("%w: %q is not in workers (%s)", ErrWorkerNotFound, nodeID, known)
}

// SetClusterClientToken sets cluster_client.token (the plaintext token the
// master presents to workers), creating the cluster_client mapping if
// needed. A new mapping is placed right after workers so the two related
// settings stay together.
func SetClusterClientToken(raw []byte, token string) ([]byte, error) {
	if token == "" {
		return nil, errors.New("cluster token is empty")
	}
	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	cc := mappingValue(root, "cluster_client")
	if cc == nil {
		cc = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		insertAfter(root, "workers", scalar("cluster_client"), cc)
	} else if cc.Kind != yaml.MappingNode {
		*cc = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: cc.HeadComment, LineComment: cc.LineComment}
	}
	setScalar(cc, "token", token)
	return encodeValidated(doc)
}

// SetClusterTokenHash sets auth.cluster_token_sha256 on a worker, which is
// what lets the master's cluster token in.
func SetClusterTokenHash(raw []byte, sha256 string) ([]byte, error) {
	h := strings.ToLower(strings.TrimSpace(sha256))
	if !sha256Re.MatchString(h) {
		return nil, fmt.Errorf("cluster token hash %q must be 64 hex characters (the sha256, not the token)", sha256)
	}
	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	a := mappingValue(root, "auth")
	if a == nil {
		a = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, scalar("auth"), a)
	} else if a.Kind != yaml.MappingNode {
		return nil, errors.New("auth: must be a mapping (with tokens: and cluster_token_sha256:)")
	}
	setScalar(a, "cluster_token_sha256", h)
	return encodeValidated(doc)
}

// SetStorageDataDir points storage.data_dir at dir and sets
// storage.require_mount, creating the storage mapping if needed (for
// `serverpulse agent storage init`).
func SetStorageDataDir(raw []byte, dir string, requireMount bool) ([]byte, error) {
	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	st := mappingValue(root, "storage")
	if st == nil {
		st = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		insertAfter(root, "logs", scalar("storage"), st)
	} else if st.Kind != yaml.MappingNode {
		*st = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: st.HeadComment, LineComment: st.LineComment}
	}
	setScalar(st, "data_dir", dir)
	setPlain(st, "require_mount", "!!bool", fmt.Sprint(requireMount))
	return encodeValidated(doc)
}

// setPlain is setScalar for unquoted values (booleans, numbers).
func setPlain(m *yaml.Node, key, tag, value string) {
	if v := mappingValue(m, key); v != nil {
		*v = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value,
			HeadComment: v.HeadComment, LineComment: v.LineComment, FootComment: v.FootComment}
		return
	}
	m.Content = append(m.Content, scalar(key), &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value})
}

func parseDoc(raw []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("config is not a YAML mapping")
	}
	return &doc, doc.Content[0], nil
}

func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// setScalar sets key to a quoted string in mapping m, replacing the value
// in place (keeping its comments) when the key already exists.
func setScalar(m *yaml.Node, key, value string) {
	if v := mappingValue(m, key); v != nil {
		*v = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: value,
			HeadComment: v.HeadComment, LineComment: v.LineComment, FootComment: v.FootComment}
		return
	}
	m.Content = append(m.Content, scalar(key), quoted(value))
}

// insertAfter inserts key/value after the entry named after, or at the end
// when there is no such entry.
func insertAfter(m *yaml.Node, after string, key, value *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == after {
			rest := append([]*yaml.Node{key, value}, m.Content[i+2:]...)
			m.Content = append(m.Content[:i+2], rest...)
			return
		}
	}
	m.Content = append(m.Content, key, value)
}

func scalar(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func quoted(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: v}
}

func encodeValidated(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	if _, err := ParseAgent(buf.Bytes()); err != nil {
		return nil, fmt.Errorf("edited config would be invalid: %w", err)
	}
	return buf.Bytes(), nil
}
