package cli

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)

// fakeGetter answers GetCluster by address: errs[addr] fails, anything else
// returns a one-node snapshot named after the address host.
type fakeGetter struct {
	mu    sync.Mutex
	errs  map[string]error
	asked []string
}

func (f *fakeGetter) get(_ context.Context, t client.Target, _ time.Duration) (*pulsev1.ClusterSnapshot, error) {
	f.mu.Lock()
	f.asked = append(f.asked, t.Address)
	f.mu.Unlock()
	if err := f.errs[t.Address]; err != nil {
		return nil, err
	}
	host, _, _ := strings.Cut(t.Address, ":")
	return &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{{NodeId: host}}}, nil
}

func statusConfig() *cliconfig.Config {
	cfg := cliconfig.Default()
	cfg.Token = "spk_x"
	cfg.Endpoints = []cliconfig.Endpoint{
		{Name: "home", Address: "stb-1:7443"},
		{Name: "vps", Address: "vps:7443"},
	}
	return &cfg
}

var homeCache = map[string]nodecache.Entry{"home": {MasterNodeID: "stb-1", Nodes: []nodecache.Node{
	{NodeID: "stb-1", DirectAddress: "stb-1:7443"},
	{NodeID: "stb-2", DirectAddress: "stb-2:7443"},
	{NodeID: "stb-3", DirectAddress: "stb-3:7443"},
}}}

func vias(rs []statusResult) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.snap.GetNodes()[0].GetNodeId()+"@"+r.via)
	}
	return out
}

func TestStatusFallsBackToWorkers(t *testing.T) {
	g := &fakeGetter{errs: map[string]error{
		"stb-1:7443": status.Error(codes.Unavailable, "connection refused"),
		"stb-3:7443": status.Error(codes.DeadlineExceeded, "deadline"),
	}}
	var stderr bytes.Buffer
	results, err := collectStatus(context.Background(), statusConfig(), homeCache, time.Second, g.get, &stderr)

	if got := strings.Join(vias(results), " "); got != "stb-2@home (direct) vps@vps" {
		t.Fatalf("results = %s", got)
	}
	if exitcode.Of(err) != exitcode.Unreachable {
		t.Fatalf("exit code = %d, want %d so scripts notice the master is down", exitcode.Of(err), exitcode.Unreachable)
	}
	msg := stderr.String()
	for _, want := range []string{"home unreachable; showing its workers directly", "home→stb-3 (stb-3:7443): timed out"} {
		if !strings.Contains(msg, want) {
			t.Errorf("stderr missing %q:\n%s", want, msg)
		}
	}

	var table bytes.Buffer
	printStatusTable(&table, []*pulsev1.ClusterSnapshot{results[0].snap}, []string{results[0].via})
	if !strings.Contains(table.String(), "home (direct)") {
		t.Fatalf("VIA column:\n%s", table.String())
	}
}

func TestStatusConfigOverrideBeatsCache(t *testing.T) {
	cfg := statusConfig()
	cfg.Endpoints[0].Fallback = []cliconfig.FallbackNode{{NodeID: "stb-9", Address: "stb-9:7443"}}
	g := &fakeGetter{errs: map[string]error{"stb-1:7443": status.Error(codes.Unavailable, "down")}}
	results, _ := collectStatus(context.Background(), cfg, homeCache, time.Second, g.get, &bytes.Buffer{})
	if got := strings.Join(vias(results), " "); got != "stb-9@home (direct) vps@vps" {
		t.Fatalf("results = %s", got)
	}
}

func TestStatusNoFallbackOnAuthOrDisabled(t *testing.T) {
	// Auth failure: a config problem, never a reason to go direct.
	g := &fakeGetter{errs: map[string]error{"stb-1:7443": status.Error(codes.Unauthenticated, "bad token")}}
	results, err := collectStatus(context.Background(), statusConfig(), homeCache, time.Second, g.get, &bytes.Buffer{})
	if len(results) != 1 || exitcode.Of(err) != exitcode.Auth {
		t.Fatalf("auth: results = %v, code %d", vias(results), exitcode.Of(err))
	}

	// Fallback disabled: the caller passes no directory.
	g = &fakeGetter{errs: map[string]error{"stb-1:7443": status.Error(codes.Unavailable, "down")}}
	results, _ = collectStatus(context.Background(), statusConfig(), nil, time.Second, g.get, &bytes.Buffer{})
	if len(results) != 1 || len(g.asked) != 2 {
		t.Fatalf("disabled: results = %v, asked %v", vias(results), g.asked)
	}
}
