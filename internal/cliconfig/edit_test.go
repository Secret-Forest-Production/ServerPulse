package cliconfig

import (
	"strings"
	"testing"
)

const baseConfig = `# my personal comment
token: spk_x
endpoints:
  - name: home
    address: stb-1:7443 # the master
ui:
  node_order: [stb-1]
`

func TestAddEndpointKeepsComments(t *testing.T) {
	out, err := AddEndpoint([]byte(baseConfig), Endpoint{Name: "vps", Address: "vps:7443"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# my personal comment", "# the master", "name: vps", "address: vps:7443", "node_order"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	cfg, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Endpoints) != 2 || cfg.Endpoints[1].Name != "vps" {
		t.Fatalf("endpoints = %+v", cfg.Endpoints)
	}
}

func TestAddEndpointRejectsDuplicates(t *testing.T) {
	if _, err := AddEndpoint([]byte(baseConfig), Endpoint{Name: "home", Address: "x:1"}); err == nil {
		t.Error("duplicate name should fail")
	}
	if _, err := AddEndpoint([]byte(baseConfig), Endpoint{Name: "other", Address: "STB-1:7443"}); err == nil {
		t.Error("duplicate address should fail")
	}
}

func TestAddEndpointToInlineList(t *testing.T) {
	raw := "token: spk_x\nendpoints: [{name: home, address: 'h:1'}]\n"
	out, err := AddEndpoint([]byte(raw), Endpoint{Name: "b", Address: "b:1", Token: "spk_b"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(out)
	if err != nil || len(cfg.Endpoints) != 2 || cfg.Endpoints[1].Token != "spk_b" {
		t.Fatalf("got %+v %v\n%s", cfg, err, out)
	}
}

func TestRemoveEndpoint(t *testing.T) {
	two, _ := AddEndpoint([]byte(baseConfig), Endpoint{Name: "vps", Address: "vps:7443"})
	out, err := RemoveEndpoint(two, "home")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := Parse(out)
	if len(cfg.Endpoints) != 1 || cfg.Endpoints[0].Name != "vps" {
		t.Fatalf("endpoints = %+v", cfg.Endpoints)
	}
	if _, err := RemoveEndpoint(out, "vps"); err == nil {
		t.Error("removing the last endpoint should fail")
	}
	if _, err := RemoveEndpoint(out, "nope"); err == nil {
		t.Error("unknown name should fail")
	}
}
