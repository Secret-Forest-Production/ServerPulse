package server

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
)

const (
	readToken  = "spk_read"
	adminToken = "spk_admin"
)

type harness struct {
	client  pulsev1.PulseServiceClient
	health  healthpb.HealthClient
	samples *atomic.Int64
}

func newHarness(t *testing.T, token string, allowPeer bool) *harness {
	t.Helper()
	v, err := auth.NewVerifier([]auth.TokenConfig{
		{Name: "reader", SHA256: auth.Hash(readToken), Scope: "read"},
		{Name: "admin", SHA256: auth.Hash(adminToken), Scope: "admin"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	guard := auth.NewGuard(v, nil)
	guard.AllowPeer = func(net.Addr) bool { return allowPeer }

	var samples atomic.Int64
	svc := New(Options{NodeID: "stb-2", Mode: pulsev1.AgentMode_AGENT_MODE_WORKER}, LocalCluster{
		Ref: &pulsev1.NodeRef{NodeId: "stb-2", DirectAddress: "stb-2:7443"},
		Local: func() *pulsev1.NodeSnapshot {
			samples.Add(1)
			return &pulsev1.NodeSnapshot{NodeId: "stb-2", Status: pulsev1.NodeStatus_NODE_STATUS_ONLINE}
		},
	})
	gs, hs := NewGRPCServer(svc, guard, nil)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	lis := bufconn.Listen(1 << 20)
	go gs.Serve(lis) //nolint:errcheck
	t.Cleanup(gs.Stop)

	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
	}
	if token != "" {
		opts = append(opts, grpc.WithPerRPCCredentials(auth.BearerToken(token)))
	}
	conn, err := grpc.NewClient("passthrough:///bufnet", opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &harness{client: pulsev1.NewPulseServiceClient(conn), health: healthpb.NewHealthClient(conn), samples: &samples}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func wantCode(t *testing.T, err error, code codes.Code) {
	t.Helper()
	if status.Code(err) != code {
		t.Fatalf("got %v, want %v", err, code)
	}
}

func TestGetAgentInfoReportsCallerScope(t *testing.T) {
	h := newHarness(t, adminToken, true)
	resp, err := h.client.GetAgentInfo(ctxT(t), &pulsev1.GetAgentInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetInfo().GetCallerScope() != pulsev1.TokenScope_TOKEN_SCOPE_ADMIN || resp.GetInfo().GetApiVersion() != "v1" {
		t.Fatalf("info = %+v", resp.GetInfo())
	}
}

func TestAuthRejections(t *testing.T) {
	_, err := newHarness(t, "", true).client.ListNodes(ctxT(t), &pulsev1.ListNodesRequest{})
	wantCode(t, err, codes.Unauthenticated)

	_, err = newHarness(t, "spk_wrong", true).client.ListNodes(ctxT(t), &pulsev1.ListNodesRequest{})
	wantCode(t, err, codes.Unauthenticated)

	_, err = newHarness(t, adminToken, false).client.ListNodes(ctxT(t), &pulsev1.ListNodesRequest{})
	wantCode(t, err, codes.PermissionDenied)
}

func TestReadScopeCannotRunActions(t *testing.T) {
	h := newHarness(t, readToken, true)
	_, err := h.client.ContainerAction(ctxT(t), &pulsev1.ContainerActionRequest{NodeId: "stb-2"})
	wantCode(t, err, codes.PermissionDenied)

	// Admin passes auth and reaches the handler, which validates the request.
	_, err = newHarness(t, adminToken, true).client.ContainerAction(ctxT(t), &pulsev1.ContainerActionRequest{NodeId: "stb-2"})
	wantCode(t, err, codes.InvalidArgument)
}

func TestHealthNeedsNoToken(t *testing.T) {
	resp, err := newHarness(t, "", true).health.Check(ctxT(t), &healthpb.HealthCheckRequest{})
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("health = %v, %v", resp, err)
	}
}

func TestListNodes(t *testing.T) {
	resp, err := newHarness(t, readToken, true).client.ListNodes(ctxT(t), &pulsev1.ListNodesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetNodes()) != 1 || resp.GetNodes()[0].GetDirectAddress() != "stb-2:7443" {
		t.Fatalf("nodes = %v", resp.GetNodes())
	}
}

func TestWatchClusterSendsImmediatelyThenOnInterval(t *testing.T) {
	h := newHarness(t, readToken, true)
	start := time.Now()
	stream, err := h.client.WatchCluster(ctxT(t), &pulsev1.WatchClusterRequest{IntervalMs: 1000})
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("first snapshot took %v; should be immediate", time.Since(start))
	}
	if first.GetSnapshot().GetSourceNodeId() != "stb-2" || len(first.GetSnapshot().GetNodes()) != 1 {
		t.Fatalf("snapshot = %v", first.GetSnapshot())
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("second snapshot after %v; expected ~1s interval", elapsed)
	}
}

func TestWatchClusterFiltersNodes(t *testing.T) {
	stream, err := newHarness(t, readToken, true).client.WatchCluster(ctxT(t), &pulsev1.WatchClusterRequest{NodeIds: []string{"other"}})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(msg.GetSnapshot().GetNodes()); n != 0 {
		t.Fatalf("expected filtered out, got %d nodes", n)
	}
}

func TestClampInterval(t *testing.T) {
	def := 2 * time.Second
	for ms, want := range map[uint32]time.Duration{0: def, 10: time.Second, 5000: 5 * time.Second, 600000: time.Minute} {
		if got := clampInterval(ms, def); got != want {
			t.Errorf("clampInterval(%d) = %v, want %v", ms, got, want)
		}
	}
}
