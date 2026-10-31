package collector

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// DockerSource is the subset of the Docker API the collector uses.
type DockerSource interface {
	ContainerList(ctx context.Context) ([]container.Summary, error)
	// ContainerEvents streams container events until ctx is cancelled or an
	// error is sent on the error channel.
	ContainerEvents(ctx context.Context) (<-chan events.Message, <-chan error)
}

// MobyDockerSource talks to the Docker daemon through the moby client.
type MobyDockerSource struct {
	cli *client.Client
}

// NewMobyDockerSource connects lazily: no request is made until the first
// call, so a missing daemon surfaces as a list error, not a startup failure.
// An empty host uses DOCKER_HOST or the platform default socket.
func NewMobyDockerSource(host string) (*MobyDockerSource, error) {
	opts := []client.Opt{client.FromEnv}
	if host != "" {
		opts = append(opts, client.WithHost(host))
	}
	cli, err := client.New(opts...)
	if err != nil {
		return nil, err
	}
	return &MobyDockerSource{cli: cli}, nil
}

func (d *MobyDockerSource) ContainerList(ctx context.Context) ([]container.Summary, error) {
	res, err := d.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	return res.Items, err
}

func (d *MobyDockerSource) ContainerEvents(ctx context.Context) (<-chan events.Message, <-chan error) {
	res := d.cli.Events(ctx, client.EventsListOptions{
		Filters: make(client.Filters).Add("type", string(events.ContainerEventType)),
	})
	return res.Messages, res.Err
}

func (d *MobyDockerSource) Close() error { return d.cli.Close() }

// DockerOptions configures the Docker collector.
type DockerOptions struct {
	ListInterval time.Duration
	// Debounce delays the refresh after an event so a burst (e.g. compose
	// restarting several containers) triggers a single list call.
	Debounce time.Duration
	// Protected reports whether actions are blocked for a container name.
	Protected func(name string) bool
}

// DockerState is the latest container list or the error that prevented it.
type DockerState struct {
	Containers []*pulsev1.Container
	Err        string
	UpdatedAt  time.Time
}

// Docker keeps an up-to-date container list: it lists on an interval and
// immediately (debounced) after any container event.
type Docker struct {
	src  DockerSource
	opts DockerOptions
	log  *slog.Logger

	mu    sync.RWMutex
	state DockerState

	refresh chan struct{}
}

func NewDocker(src DockerSource, opts DockerOptions, log *slog.Logger) *Docker {
	if opts.ListInterval <= 0 {
		opts.ListInterval = 5 * time.Second
	}
	if opts.Debounce <= 0 {
		opts.Debounce = 300 * time.Millisecond
	}
	if log == nil {
		log = slog.Default()
	}
	return &Docker{src: src, opts: opts, log: log, refresh: make(chan struct{}, 1)}
}

// State returns the latest container list. The returned slice and messages
// must be treated as read-only.
func (d *Docker) State() DockerState {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.state
}

// Refresh requests an immediate list (e.g. after a container action).
func (d *Docker) Refresh() {
	select {
	case d.refresh <- struct{}{}:
	default:
	}
}

// Run blocks until ctx is cancelled.
func (d *Docker) Run(ctx context.Context) {
	go d.watchEvents(ctx)

	d.list(ctx)
	ticker := time.NewTicker(d.opts.ListInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-d.refresh:
			// Coalesce the rest of the burst.
			select {
			case <-ctx.Done():
				return
			case <-time.After(d.opts.Debounce):
			}
			select {
			case <-d.refresh:
			default:
			}
		}
		d.list(ctx)
	}
}

func (d *Docker) list(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	items, err := d.src.ContainerList(ctx)

	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		if d.state.Err != err.Error() {
			d.log.Warn("docker list failed", "err", err)
		}
		// Keep the last good list; the error tells the UI it may be stale.
		d.state.Err = err.Error()
		return
	}
	if d.state.Err != "" {
		d.log.Info("docker list recovered")
	}
	d.state = DockerState{Containers: convertContainers(items, d.opts.Protected), UpdatedAt: time.Now()}
}

// watchEvents re-subscribes with exponential backoff whenever the event
// stream ends, e.g. when the Docker daemon restarts.
func (d *Docker) watchEvents(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		msgs, errs := d.src.ContainerEvents(ctx)
		err := d.consumeEvents(ctx, msgs, errs)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		d.log.Debug("docker event stream ended", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (d *Docker) consumeEvents(ctx context.Context, msgs <-chan events.Message, errs <-chan error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errs:
			return err
		case _, ok := <-msgs:
			if !ok {
				return nil
			}
			d.Refresh()
		}
	}
}

func convertContainers(items []container.Summary, protected func(string) bool) []*pulsev1.Container {
	out := make([]*pulsev1.Container, 0, len(items))
	for _, it := range items {
		name := containerName(it.Names)
		c := &pulsev1.Container{
			Id:         it.ID,
			Name:       name,
			Image:      it.Image,
			State:      convertState(it.State),
			StatusText: it.Status,
			CreatedAt:  timestamppb.New(time.Unix(it.Created, 0)),
			Ports:      formatPorts(it.Ports),
			Protected:  protected != nil && protected(name),
		}
		if it.Health != nil && it.Health.Status != container.NoHealthcheck {
			c.Health = string(it.Health.Status)
		} else if it.Health == nil {
			// Older daemons (API < 1.52) omit Health from the list response.
			c.Health = healthFromStatus(it.Status)
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b *pulsev1.Container) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// healthFromStatus reads the health suffix Docker appends to the status text,
// e.g. "Up 3 hours (healthy)" or "Up 5 seconds (health: starting)".
func healthFromStatus(status string) string {
	switch {
	case strings.HasSuffix(status, "(unhealthy)"):
		return string(container.Unhealthy)
	case strings.HasSuffix(status, "(healthy)"):
		return string(container.Healthy)
	case strings.HasSuffix(status, "(health: starting)"):
		return string(container.Starting)
	default:
		return ""
	}
}

// containerName strips the leading slash Docker puts on names.
func containerName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}

func convertState(s container.ContainerState) pulsev1.ContainerState {
	switch s {
	case container.StateCreated:
		return pulsev1.ContainerState_CONTAINER_STATE_CREATED
	case container.StateRunning:
		return pulsev1.ContainerState_CONTAINER_STATE_RUNNING
	case container.StatePaused:
		return pulsev1.ContainerState_CONTAINER_STATE_PAUSED
	case container.StateRestarting:
		return pulsev1.ContainerState_CONTAINER_STATE_RESTARTING
	case container.StateRemoving:
		return pulsev1.ContainerState_CONTAINER_STATE_REMOVING
	case container.StateExited:
		return pulsev1.ContainerState_CONTAINER_STATE_EXITED
	case container.StateDead:
		return pulsev1.ContainerState_CONTAINER_STATE_DEAD
	default:
		return pulsev1.ContainerState_CONTAINER_STATE_UNSPECIFIED
	}
}

// formatPorts renders ports like the docker CLI: "0.0.0.0:8080->80/tcp" for
// published ports, "80/tcp" for exposed-only ones.
func formatPorts(ports []container.PortSummary) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ports {
		var s string
		if p.PublicPort != 0 {
			s = fmt.Sprintf("%s->%d/%s", hostPort(p.IP, p.PublicPort), p.PrivatePort, p.Type)
		} else {
			s = fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

func hostPort(ip netip.Addr, port uint16) string {
	if !ip.IsValid() {
		return fmt.Sprintf("%d", port)
	}
	return netip.AddrPortFrom(ip, port).String()
}
