package auth

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
)

// methodScopes lists the minimum scope per RPC. Methods missing here are
// denied, so a new RPC cannot be exposed by accident.
var methodScopes = map[string]Scope{
	pulsev1.PulseService_GetAgentInfo_FullMethodName:        ScopeRead,
	pulsev1.PulseService_ListNodes_FullMethodName:           ScopeRead,
	pulsev1.PulseService_GetCluster_FullMethodName:          ScopeRead,
	pulsev1.PulseService_WatchCluster_FullMethodName:        ScopeRead,
	pulsev1.PulseService_StreamContainerLogs_FullMethodName: ScopeRead,
	pulsev1.PulseService_ContainerAction_FullMethodName:     ScopeAdmin,
	pulsev1.PulseService_TriggerHeal_FullMethodName:         ScopeAdmin,
}

// Health checks only reveal SERVING/NOT_SERVING and are used by probes that
// carry no token.
const healthPrefix = "/grpc.health.v1.Health/"

type identityKey struct{}

// FromContext returns the authenticated caller for the current RPC.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// Guard authorises every RPC: peer check, bearer token, then method scope.
type Guard struct {
	verifier *Verifier
	limiter  *Limiter
	log      *slog.Logger
	// AllowPeer decides whether a remote address may connect at all.
	// Defaults to Tailscale + loopback; tests replace it.
	AllowPeer func(net.Addr) bool
}

func NewGuard(v *Verifier, log *slog.Logger) *Guard {
	if log == nil {
		log = slog.Default()
	}
	return &Guard{
		verifier:  v,
		limiter:   NewLimiter(10, time.Minute, 5*time.Minute),
		log:       log,
		AllowPeer: defaultAllowPeer,
	}
}

func defaultAllowPeer(addr net.Addr) bool {
	ip, ok := netutil.PeerIP(addr)
	return ok && netutil.IsAllowedPeer(ip)
}

func (g *Guard) authorize(ctx context.Context, method string) (context.Context, error) {
	p, _ := peer.FromContext(ctx)
	var addr net.Addr
	if p != nil {
		addr = p.Addr
	}
	if !g.AllowPeer(addr) {
		g.log.Warn("rejected non-Tailscale peer", "peer", addr, "method", method)
		return nil, status.Error(codes.PermissionDenied, "peer not allowed")
	}
	if strings.HasPrefix(method, healthPrefix) {
		return ctx, nil
	}

	key := limiterKey(addr)
	if g.limiter.Blocked(key) {
		return nil, status.Error(codes.ResourceExhausted, "too many failed authentication attempts")
	}
	token, ok := bearerToken(ctx)
	if !ok {
		g.limiter.Fail(key)
		return nil, status.Error(codes.Unauthenticated, "missing bearer token")
	}
	id, ok := g.verifier.Verify(token)
	if !ok {
		g.limiter.Fail(key)
		g.log.Warn("invalid token", "peer", addr, "method", method)
		return nil, status.Error(codes.Unauthenticated, "invalid token")
	}

	required, known := methodScopes[method]
	if !known {
		return nil, status.Error(codes.PermissionDenied, "method not allowed")
	}
	if id.Scope < required {
		return nil, status.Errorf(codes.PermissionDenied, "token %q has scope %s; %s required", id.Name, id.Scope, required)
	}
	return context.WithValue(ctx, identityKey{}, id), nil
}

func (g *Guard) Unary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := g.authorize(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func (g *Guard) Stream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := g.authorize(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}
		return handler(srv, &wrappedStream{ServerStream: ss, ctx: ctx})
	}
}

type wrappedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedStream) Context() context.Context { return w.ctx }

func bearerToken(ctx context.Context) (string, bool) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", false
	}
	for _, v := range md.Get("authorization") {
		if tok, ok := strings.CutPrefix(v, "Bearer "); ok && tok != "" {
			return tok, true
		}
	}
	return "", false
}

func limiterKey(addr net.Addr) string {
	if ip, ok := netutil.PeerIP(addr); ok {
		return ip.String()
	}
	if addr != nil {
		return addr.String()
	}
	return "unknown"
}

// Limiter blocks a key for a while after too many failures in a window
// (SEC-06: 10 failures per minute → blocked for 5 minutes).
type Limiter struct {
	max     int
	window  time.Duration
	block   time.Duration
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]*limitEntry
}

type limitEntry struct {
	failures     []time.Time
	blockedUntil time.Time
}

func NewLimiter(max int, window, block time.Duration) *Limiter {
	return &Limiter{max: max, window: window, block: block, now: time.Now, entries: map[string]*limitEntry{}}
}

func (l *Limiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	return ok && l.now().Before(e.blockedUntil)
}

func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e, ok := l.entries[key]
	if !ok {
		e = &limitEntry{}
		l.entries[key] = e
	}
	cutoff := now.Add(-l.window)
	kept := e.failures[:0]
	for _, t := range e.failures {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	e.failures = append(kept, now)
	if len(e.failures) >= l.max {
		e.blockedUntil = now.Add(l.block)
		e.failures = e.failures[:0]
	}
	// Drop stale entries so the map does not grow without bound.
	for k, v := range l.entries {
		if len(v.failures) == 0 && now.After(v.blockedUntil) && k != key {
			delete(l.entries, k)
		}
	}
}

// BearerToken implements credentials.PerRPCCredentials for clients. Transport
// security is provided by Tailscale, so it does not require TLS.
type BearerToken string

func (t BearerToken) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(t)}, nil
}

func (BearerToken) RequireTransportSecurity() bool { return false }
