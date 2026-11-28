// Package agent wires the daemon (`serverpulse agent run`) and holds the
// `serverpulse agent ...` commands.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/aggregator"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/healthcheck"
	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
	"github.com/Secret-Forest-Production/serverpulse/internal/server"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

const (
	listenRetryFor   = 2 * time.Minute
	gracefulStopWait = 5 * time.Second
)

// Run starts the collector, storage and gRPC server and blocks until ctx
// is cancelled, then shuts down gracefully, flushing storage last.
func Run(ctx context.Context, cfg *config.Agent, log *slog.Logger, store *storage.Store) error {
	tokens := make([]auth.TokenConfig, 0, len(cfg.Auth.Tokens))
	for _, t := range cfg.Auth.Tokens {
		tokens = append(tokens, auth.TokenConfig{Name: t.Name, SHA256: t.SHA256, Scope: t.Scope})
	}
	verifier, err := auth.NewVerifier(tokens, cfg.Auth.ClusterTokenSHA256)
	if err != nil {
		return err
	}
	guard := auth.NewGuard(verifier, log)
	if cfg.AllowNonTailscaleBind {
		log.Warn("allow_non_tailscale_bind is set: connections from any network are accepted (token auth still applies)")
		guard.AllowPeer = func(net.Addr) bool { return true }
	}

	mode := pulsev1.AgentMode_AGENT_MODE_WORKER
	if cfg.Mode == "master" {
		mode = pulsev1.AgentMode_AGENT_MODE_MASTER
	}

	// Storage outlives the gRPC server so the last audit records and
	// worker state are flushed after every handler has returned.
	storeCtx, stopStore := context.WithCancel(context.WithoutCancel(ctx))
	storeDone := make(chan struct{})
	go func() {
		store.Run(storeCtx)
		close(storeDone)
	}()
	defer func() {
		stopStore()
		<-storeDone
	}()
	go recheckOnHangup(ctx, store)

	col := newCollector(cfg, log, store, nil)
	var healer server.Healer
	if cfg.HealthCheck.Enabled {
		probe := healthcheck.NewLinuxProbe()
		var dockerRefresh func()
		if d := col.Docker(); d != nil {
			dockerRefresh = d.Refresh
		}
		hcEngine := healthcheck.New(cfg.HealthCheck, probe, store.Recheck, dockerRefresh, log.With("component", "healthcheck"))
		go hcEngine.Run(ctx)
		healer = hcEngine
		col = newCollector(cfg, log, store, hcEngine.Status)
	}
	go col.Run(ctx)

	lis, err := listenWithRetry(ctx, cfg.Listen, log)
	if err != nil {
		return err
	}
	advertise := cfg.AdvertiseAddress
	if advertise == "" {
		advertise = lis.Addr().String()
	}

	local := &pulsev1.NodeRef{
		NodeId:        cfg.NodeID,
		DisplayName:   cfg.DisplayName,
		Mode:          mode,
		DirectAddress: advertise,
	}
	var cluster server.Cluster = server.LocalCluster{Ref: local, Local: col.Snapshot}
	var router server.Router
	if cfg.Mode == "master" && len(cfg.Workers) > 0 {
		agg := aggregator.New(aggregator.Options{
			Local:         local,
			LocalSnapshot: col.Snapshot,
			Workers:       cfg.Workers,
			Token:         cfg.ClusterClient.Token,
			Interval:      cfg.Stream.Interval.D(),
			StaleAfter:    cfg.Stream.StaleAfter.D(),
			OfflineAfter:  cfg.Stream.OfflineAfter.D(),
			Log:           log.With("component", "aggregator"),
			State:         store,
		})
		go agg.Run(ctx)
		cluster, router = agg, agg
	}

	// A nil *collector.Docker stored in the interface would not compare
	// equal to nil, so only set Actor when Docker is actually enabled.
	var actor server.Actor
	var logStreamer server.LogStreamer
	if d := col.Docker(); d != nil {
		actor, logStreamer = d, d
	}

	svc := server.New(server.Options{
		NodeID:         cfg.NodeID,
		Mode:           mode,
		ActionsEnabled: !cfg.Actions.ReadOnly,
		LogsEnabled:    cfg.Logs.Enabled,
		StreamInterval: cfg.Stream.Interval.D(),
		Actor:          actor,
		Router:         router,
		StopTimeout:    cfg.Actions.StopTimeout.D(),
		Audit:          auditLogger(log, store),
		Logs:           logStreamer,
		MaxLogStreams:  cfg.Logs.MaxStreams,
		DefaultTail:    cfg.Logs.DefaultTail,
		MaxTail:        cfg.Logs.MaxTail,
		Healer:         healer,
	}, cluster)
	gs, hs := server.NewGRPCServer(svc, guard, log)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	serveErr := make(chan error, 1)
	go func() { serveErr <- gs.Serve(lis) }()
	log.Info("agent started", "version", version.Version, "node_id", cfg.NodeID, "mode", cfg.Mode, "listen", lis.Addr().String())

	select {
	case err := <-serveErr:
		return fmt.Errorf("grpc server: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down")
	hs.Shutdown()
	stopped := make(chan struct{})
	go func() {
		gs.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(gracefulStopWait):
		// Watch streams never end on their own; cut them off.
		gs.Stop()
	}
	return nil
}

// recheckOnHangup re-checks storage on SIGHUP, e.g. right after mounting
// the drive, instead of waiting up to 30 s (STOR-08).
func recheckOnHangup(ctx context.Context, store *storage.Store) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
			store.Recheck()
		}
	}
}

func newCollector(cfg *config.Agent, log *slog.Logger, store *storage.Store, hcStatus func() *pulsev1.HealthCheckStatus) *collector.Collector {
	sys := collector.NewSystem(collector.GopsutilSource{}, collector.SystemOptions{
		DiskMountInclude:    cfg.Collector.DiskMountInclude,
		NetInterfaceExclude: cfg.Collector.NetInterfaceExclude,
	})

	var dock *collector.Docker
	if !cfg.Collector.DisableDocker {
		src, err := collector.NewMobyDockerSource(cfg.Collector.DockerSocket)
		if err != nil {
			log.Error("docker client setup failed; container data disabled", "err", err)
		} else {
			protected := cfg.Actions.ProtectedContainers
			dock = collector.NewDocker(src, collector.DockerOptions{
				ListInterval: cfg.Collector.DockerListInterval.D(),
				Protected:    func(name string) bool { return slices.Contains(protected, name) },
			}, log.With("component", "docker"))
		}
	}

	return collector.New(collector.Options{
		NodeID:         cfg.NodeID,
		DisplayName:    cfg.DisplayName,
		AgentVersion:   version.Version,
		SampleInterval: cfg.Collector.SampleInterval.D(),
		Storage:        store.Status,
		HealthCheck:    hcStatus,
	}, sys, dock, log.With("component", "collector"))
}

// listenWithRetry tolerates Tailscale not being up yet at boot (AGT-16):
// both resolving "tailscale:PORT" and binding a Tailscale IP fail until
// tailscaled has configured the interface.
func listenWithRetry(ctx context.Context, listen string, log *slog.Logger) (net.Listener, error) {
	deadline := time.Now().Add(listenRetryFor)
	backoff := time.Second
	for {
		addr, err := netutil.ResolveListen(listen)
		if err == nil {
			var lis net.Listener
			lis, err = net.Listen("tcp", addr)
			if err == nil {
				return lis, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("listen on %s: %w (gave up after %s)", listen, err, listenRetryFor)
		}
		if !errors.Is(err, netutil.ErrNoTailscaleAddr) {
			log.Warn("listen failed, retrying", "listen", listen, "err", err, "retry_in", backoff)
		} else {
			log.Info("waiting for Tailscale address", "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}
