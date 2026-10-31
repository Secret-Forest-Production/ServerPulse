package cliconfig

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// AddEndpoint appends an endpoint to an existing config file's YAML and
// returns the new file contents. It edits the YAML node tree rather than
// re-marshalling the struct, so the user's comments and ordering survive.
// The result is validated before it is returned.
func AddEndpoint(raw []byte, ep Endpoint) ([]byte, error) {
	cfg, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	for _, e := range cfg.Endpoints {
		if e.Name == ep.Name {
			return nil, fmt.Errorf("an endpoint named %q already exists (%s)", ep.Name, e.Address)
		}
		if strings.EqualFold(e.Address, ep.Address) {
			return nil, fmt.Errorf("%s is already configured as endpoint %q", ep.Address, e.Name)
		}
	}

	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	seq := mappingValue(root, "endpoints")
	if seq == nil {
		seq = &yaml.Node{Kind: yaml.SequenceNode}
		root.Content = append(root.Content, scalar("endpoints"), seq)
	}
	// An inline list like `endpoints: [{...}]` would mix styles; switch it
	// to block style so the new entry reads like the others.
	seq.Style = 0

	item := &yaml.Node{Kind: yaml.MappingNode}
	item.Content = append(item.Content, scalar("name"), scalar(ep.Name), scalar("address"), scalar(ep.Address))
	if ep.Token != "" {
		item.Content = append(item.Content, scalar("token"), scalar(ep.Token))
	}
	seq.Content = append(seq.Content, item)

	return encodeValidated(doc)
}

// RemoveEndpoint deletes the endpoint with the given name.
func RemoveEndpoint(raw []byte, name string) ([]byte, error) {
	doc, root, err := parseDoc(raw)
	if err != nil {
		return nil, err
	}
	seq := mappingValue(root, "endpoints")
	if seq == nil {
		return nil, fmt.Errorf("no endpoint named %q", name)
	}
	for i, item := range seq.Content {
		if n := mappingValue(item, "name"); n != nil && n.Value == name {
			if len(seq.Content) == 1 {
				return nil, errors.New("cannot remove the last endpoint")
			}
			seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
			return encodeValidated(doc)
		}
	}
	return nil, fmt.Errorf("no endpoint named %q", name)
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

func scalar(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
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
	if _, err := Parse(buf.Bytes()); err != nil {
		return nil, fmt.Errorf("edited config would be invalid: %w", err)
	}
	return buf.Bytes(), nil
}
