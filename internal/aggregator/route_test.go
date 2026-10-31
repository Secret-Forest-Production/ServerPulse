package aggregator

import (
	"io"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

type nopCloser struct{ closed *int }

func (n nopCloser) Close() error { *n.closed++; return nil }

func TestRouteDialsOnceWithClusterToken(t *testing.T) {
	var dialed []client.Target
	closed := 0
	a := New(Options{
		Workers: []config.Worker{{NodeID: "stb-2", Address: "stb-2:7443"}},
		Token:   "spk_cluster",
		Dial: func(tg client.Target) (pulsev1.PulseServiceClient, io.Closer, error) {
			dialed = append(dialed, tg)
			return pulsev1.NewPulseServiceClient(nil), nopCloser{&closed}, nil
		},
	})

	c1, ok := a.Route("stb-2")
	if !ok || c1 == nil {
		t.Fatal("stb-2 should be routable")
	}
	c2, _ := a.Route("stb-2")
	if len(dialed) != 1 || c1 != c2 {
		t.Fatalf("connection should be reused; dialed %d times", len(dialed))
	}
	if dialed[0].Address != "stb-2:7443" || dialed[0].Token != "spk_cluster" {
		t.Fatalf("dialed %+v", dialed[0])
	}
	if _, ok := a.Route("stb-9"); ok {
		t.Fatal("unknown node must not route")
	}

	a.closeRoutes()
	if closed != 1 {
		t.Fatalf("closed = %d, want 1", closed)
	}
}
