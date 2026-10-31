package cli

import (
	"testing"

	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

func TestDirectoryRoutesEndpointsAndDirectWorkers(t *testing.T) {
	d := newDirectory([]client.Target{{Name: "home", Address: "stb-1:7443", Token: "spk_t"}, {Name: "vps", Address: "vps:7443"}})
	d.seed("home", nil, []client.Worker{{NodeID: "stb-2", Address: "old:7443"}})
	d.learn("home", []client.Worker{{NodeID: "stb-2", Address: "stb-2:7443"}})

	if tg, err := d.target("home"); err != nil || tg.Address != "stb-1:7443" {
		t.Fatalf("home: %+v %v", tg, err)
	}
	tg, err := d.target(client.DirectName("home", "stb-2"))
	if err != nil || tg.Address != "stb-2:7443" || tg.Token != "spk_t" {
		t.Fatalf("direct stb-2 should use the learned address and the endpoint's token: %+v %v", tg, err)
	}
	if _, err := d.target(client.DirectName("home", "stb-9")); err == nil {
		t.Fatal("unknown worker should fail")
	}
	if _, err := d.target("nope"); err == nil {
		t.Fatal("unknown endpoint should fail")
	}
}

func TestDirectoryConfigOverrideIsPinned(t *testing.T) {
	d := newDirectory([]client.Target{{Name: "home", Address: "stb-1:7443"}})
	d.seed("home", []client.Worker{{NodeID: "stb-2", Address: "pinned:7443"}}, nil)
	d.learn("home", []client.Worker{{NodeID: "stb-2", Address: "learned:7443"}})
	if tg, _ := d.target(client.DirectName("home", "stb-2")); tg.Address != "pinned:7443" {
		t.Fatalf("config fallback list must win over learned addresses, got %s", tg.Address)
	}
}
