package collector

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// Options identifies the local node and sets the sampling cadence.
type Options struct {
	NodeID         string
	DisplayName    string
	AgentVersion   string
	SampleInterval time.Duration
	// Storage reports the agent's storage status (STOR-09); nil omits it.
	Storage func() *pulsev1.StorageStatus
	// HealthCheck reports the health check engine status; nil omits it.
	HealthCheck func() *pulsev1.HealthCheckStatus
}

type systemSample struct {
	metrics *pulsev1.SystemMetrics
	at      time.Time
}

// Collector owns the local node's sampling loops and serves the latest
// NodeSnapshot. Snapshot is safe to call from any goroutine.
type Collector struct {
	opts   Options
	system *System
	docker *Docker // nil when Docker is disabled
	log    *slog.Logger

	host     atomic.Pointer[pulsev1.HostInfo]
	hostname atomic.Pointer[string]
	latest   atomic.Pointer[systemSample]
}

func New(opts Options, system *System, docker *Docker, log *slog.Logger) *Collector {
	if opts.SampleInterval <= 0 {
		opts.SampleInterval = 2 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Collector{opts: opts, system: system, docker: docker, log: log}
}

// Docker returns the Docker collector, or nil when Docker is disabled.
func (c *Collector) Docker() *Docker { return c.docker }

// Run blocks until ctx is cancelled.
func (c *Collector) Run(ctx context.Context) {
	host, hostname, err := c.system.HostInfo(ctx, c.opts.AgentVersion)
	if err != nil {
		c.log.Warn("host info incomplete", "err", err)
	}
	c.host.Store(host)
	c.hostname.Store(&hostname)

	if c.docker != nil {
		go c.docker.Run(ctx)
	}

	// CPU and network are rates: prime the previous sample so the first
	// published sample already has real values instead of zeros.
	c.system.Sample(ctx) //nolint:errcheck // priming only
	select {
	case <-ctx.Done():
		return
	case <-time.After(500 * time.Millisecond):
	}

	var lastErr string
	sample := func() {
		m, err := c.system.Sample(ctx)
		if msg := errString(err); msg != lastErr {
			if msg != "" {
				c.log.Warn("system sample incomplete", "err", msg)
			}
			lastErr = msg
		}
		c.latest.Store(&systemSample{metrics: m, at: time.Now()})
	}

	sample()
	ticker := time.NewTicker(c.opts.SampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}

// Snapshot returns the local node's current state. Before the first sample
// completes, System is nil and LastSeen is unset.
func (c *Collector) Snapshot() *pulsev1.NodeSnapshot {
	ns := &pulsev1.NodeSnapshot{
		NodeId:      c.opts.NodeID,
		DisplayName: c.opts.DisplayName,
		Status:      pulsev1.NodeStatus_NODE_STATUS_ONLINE,
		Host:        c.host.Load(),
	}
	if h := c.hostname.Load(); h != nil {
		ns.Hostname = *h
	}
	if c.opts.Storage != nil {
		ns.Storage = c.opts.Storage()
	}
	if c.opts.HealthCheck != nil {
		ns.HealthCheck = c.opts.HealthCheck()
	}
	if s := c.latest.Load(); s != nil {
		ns.System = s.metrics
		ns.LastSeen = timestamppb.New(s.at)
	}
	if c.docker == nil {
		ns.DockerError = "docker collector disabled"
	} else {
		st := c.docker.State()
		ns.Containers = st.Containers
		ns.DockerError = st.Err
	}
	return ns
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
