// Package server implements serverpulse.v1.PulseService.
package server

import (
	"context"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/healthcheck"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

// Cluster is everything this endpoint can report: only the local node on a
// worker, the local node plus workers on a master.
type Cluster interface {
	Nodes() []*pulsev1.NodeRef
	Snapshot() []*pulsev1.NodeSnapshot
}

type Options struct {
	NodeID         string
	Mode           pulsev1.AgentMode
	ActionsEnabled bool
	LogsEnabled    bool
	// StreamInterval is used when a WatchCluster request asks for 0.
	StreamInterval time.Duration

	// Actor runs container actions on this node; nil when Docker is off.
	Actor Actor
	// Router reaches other nodes (a master's workers); nil on a worker.
	Router Router
	// StopTimeout is how long stop/restart wait before SIGKILL.
	StopTimeout time.Duration
	// Audit receives one record per container action (AGT-10) and one
	// metadata-only record per log stream.
	Audit *slog.Logger

	// Logs streams local container logs; nil when Docker is off.
	Logs LogStreamer
	// MaxLogStreams caps concurrent log streams, proxied ones included
	// (logs.max_streams).
	MaxLogStreams int
	// DefaultTail is used when a request asks for 0 lines; MaxTail clamps.
	DefaultTail uint32
	MaxTail     uint32

	// Healer runs manual heal cycles; nil when healthcheck is disabled.
	Healer Healer
}

// Healer executes manual heal cycles on behalf of TriggerHeal RPC.
type Healer interface {
	TriggerHeal(ctx context.Context, dryRun bool, requestID string) healthcheck.HealResult
}

const (
	minStreamInterval = time.Second
	maxStreamInterval = 60 * time.Second
)

type Server struct {
	pulsev1.UnimplementedPulseServiceServer

	opts     Options
	cluster  Cluster
	logSlots chan struct{} // one token per active log stream
}

func New(opts Options, cluster Cluster) *Server {
	if opts.StreamInterval <= 0 {
		opts.StreamInterval = 2 * time.Second
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = 10 * time.Second
	}
	if opts.Audit == nil {
		opts.Audit = slog.Default()
	}
	if opts.MaxLogStreams <= 0 {
		opts.MaxLogStreams = 4
	}
	if opts.MaxTail == 0 {
		opts.MaxTail = 5000
	}
	if opts.DefaultTail == 0 {
		opts.DefaultTail = min(200, opts.MaxTail)
	}
	return &Server{opts: opts, cluster: cluster, logSlots: make(chan struct{}, opts.MaxLogStreams)}
}

func (s *Server) GetAgentInfo(ctx context.Context, _ *pulsev1.GetAgentInfoRequest) (*pulsev1.GetAgentInfoResponse, error) {
	info := &pulsev1.AgentInfo{
		NodeId:         s.opts.NodeID,
		Version:        version.Version,
		ApiVersion:     version.APIVersion,
		Mode:           s.opts.Mode,
		ActionsEnabled: s.opts.ActionsEnabled,
		LogsEnabled:    s.opts.LogsEnabled,
	}
	if id, ok := auth.FromContext(ctx); ok {
		info.CallerScope = toProtoScope(id.Scope)
	}
	return &pulsev1.GetAgentInfoResponse{Info: info}, nil
}

func (s *Server) ListNodes(context.Context, *pulsev1.ListNodesRequest) (*pulsev1.ListNodesResponse, error) {
	return &pulsev1.ListNodesResponse{Nodes: s.cluster.Nodes()}, nil
}

func (s *Server) GetCluster(context.Context, *pulsev1.GetClusterRequest) (*pulsev1.GetClusterResponse, error) {
	return &pulsev1.GetClusterResponse{Snapshot: s.snapshot(nil)}, nil
}

// WatchCluster sends a snapshot immediately, then on every interval until
// the client goes away.
func (s *Server) WatchCluster(req *pulsev1.WatchClusterRequest, stream grpc.ServerStreamingServer[pulsev1.WatchClusterResponse]) error {
	interval := clampInterval(req.GetIntervalMs(), s.opts.StreamInterval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if err := stream.Send(&pulsev1.WatchClusterResponse{Snapshot: s.snapshot(req.GetNodeIds())}); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *Server) snapshot(nodeIDs []string) *pulsev1.ClusterSnapshot {
	nodes := s.cluster.Snapshot()
	if len(nodeIDs) > 0 {
		nodes = slices.DeleteFunc(slices.Clone(nodes), func(n *pulsev1.NodeSnapshot) bool {
			return !slices.Contains(nodeIDs, n.GetNodeId())
		})
	}
	return &pulsev1.ClusterSnapshot{
		SourceNodeId: s.opts.NodeID,
		GeneratedAt:  timestamppb.Now(),
		Nodes:        nodes,
	}
}

func (s *Server) TriggerHeal(ctx context.Context, req *pulsev1.TriggerHealRequest) (*pulsev1.TriggerHealResponse, error) {
	if s.opts.Router != nil && req.GetNodeId() != "" && req.GetNodeId() != s.opts.NodeID {
		return s.proxyTriggerHeal(ctx, req)
	}
	if s.opts.Healer == nil {
		return nil, status.Error(codes.Unimplemented, "health check engine not enabled on this node")
	}

	id, _ := auth.FromContext(ctx)
	reqID := req.GetRequestId()
	if reqID == "" {
		reqID = time.Now().Format("20060102150405.000000000")
	}
	s.opts.Audit.Info("trigger_heal",
		"node_id", s.opts.NodeID,
		"dry_run", req.GetDryRun(),
		"request_id", reqID,
		"caller", id.Name,
		slog.String("component", "audit"),
	)

	result := s.opts.Healer.TriggerHeal(ctx, req.GetDryRun(), reqID)
	return &pulsev1.TriggerHealResponse{
		Status:       result.Status,
		ActionsTaken: result.ActionsTaken,
		Message:      result.Message,
	}, nil
}

func (s *Server) proxyTriggerHeal(ctx context.Context, req *pulsev1.TriggerHealRequest) (*pulsev1.TriggerHealResponse, error) {
	conn, err := s.opts.Router.DialNode(ctx, req.GetNodeId())
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "cannot reach node %s: %v", req.GetNodeId(), err)
	}
	defer conn.Close()
	return pulsev1.NewPulseServiceClient(conn).TriggerHeal(ctx, req)
}

func clampInterval(ms uint32, def time.Duration) time.Duration {
	if ms == 0 {
		return def
	}
	return min(max(time.Duration(ms)*time.Millisecond, minStreamInterval), maxStreamInterval)
}

func toProtoScope(s auth.Scope) pulsev1.TokenScope {
	switch s {
	case auth.ScopeRead:
		return pulsev1.TokenScope_TOKEN_SCOPE_READ
	case auth.ScopeAdmin:
		return pulsev1.TokenScope_TOKEN_SCOPE_ADMIN
	default:
		return pulsev1.TokenScope_TOKEN_SCOPE_UNSPECIFIED
	}
}

// NewGRPCServer wires the service, auth, panic recovery, keepalive policy
// and the standard health service into a *grpc.Server.
func NewGRPCServer(svc pulsev1.PulseServiceServer, guard *auth.Guard, log *slog.Logger) (*grpc.Server, *health.Server) {
	if log == nil {
		log = slog.Default()
	}
	gs := grpc.NewServer(
		grpc.ChainUnaryInterceptor(recoverUnary(log), guard.Unary()),
		grpc.ChainStreamInterceptor(recoverStream(log), guard.Stream()),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
	)
	pulsev1.RegisterPulseServiceServer(gs, svc)
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	return gs, hs
}

func recoverUnary(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Error("panic in handler", "method", info.FullMethod, "panic", r, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

func recoverStream(log *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Error("panic in handler", "method", info.FullMethod, "panic", r, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(srv, ss)
	}
}
