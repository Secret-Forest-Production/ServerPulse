package collector

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

type fakeDocker struct {
	mu     sync.Mutex
	items  []container.Summary
	err    error
	calls  int
	events chan events.Message
}

func (f *fakeDocker) ContainerList(context.Context) ([]container.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.items, f.err
}

func (f *fakeDocker) ContainerEvents(ctx context.Context) (<-chan events.Message, <-chan error) {
	return f.events, make(chan error)
}

func (f *fakeDocker) set(items []container.Summary, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items, f.err = items, err
}

func (f *fakeDocker) listCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestConvertContainers(t *testing.T) {
	items := []container.Summary{
		{
			ID:     "bbb",
			Names:  []string{"/web"},
			Image:  "nginx:1.27",
			State:  container.StateRunning,
			Status: "Up 3 hours (healthy)",
			Health: &container.HealthSummary{Status: container.Healthy},
			Ports: []container.PortSummary{
				{IP: netip.MustParseAddr("0.0.0.0"), PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
				{IP: netip.MustParseAddr("::"), PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
				{PrivatePort: 443, Type: "tcp"},
			},
		},
		{
			ID:     "aaa",
			Names:  []string{"/agent"},
			State:  container.StateExited,
			Health: &container.HealthSummary{Status: container.NoHealthcheck},
		},
	}
	got := convertContainers(items, func(name string) bool { return name == "agent" })

	if got[0].Name != "agent" || got[1].Name != "web" {
		t.Fatalf("expected sorted by name, got %s, %s", got[0].Name, got[1].Name)
	}
	agent, web := got[0], got[1]
	if !agent.Protected || web.Protected {
		t.Errorf("protected flags wrong: agent=%v web=%v", agent.Protected, web.Protected)
	}
	if agent.State != pulsev1.ContainerState_CONTAINER_STATE_EXITED || agent.Health != "" {
		t.Errorf("agent state/health = %v/%q", agent.State, agent.Health)
	}
	if web.State != pulsev1.ContainerState_CONTAINER_STATE_RUNNING || web.Health != "healthy" {
		t.Errorf("web state/health = %v/%q", web.State, web.Health)
	}
	wantPorts := []string{"0.0.0.0:8080->80/tcp", "443/tcp", "[::]:8080->80/tcp"}
	if !slices.Equal(web.Ports, wantPorts) {
		t.Errorf("ports = %v, want %v", web.Ports, wantPorts)
	}
}

func TestHealthFallbackForOldDaemons(t *testing.T) {
	items := []container.Summary{
		{ID: "1", Names: []string{"/a"}, Status: "Up 27 hours (healthy)"},
		{ID: "2", Names: []string{"/b"}, Status: "Up 27 hours (unhealthy)"},
		{ID: "3", Names: []string{"/c"}, Status: "Up 5 seconds (health: starting)"},
		{ID: "4", Names: []string{"/d"}, Status: "Exited (0) 4 months ago"},
	}
	got := convertContainers(items, nil)
	want := []string{"healthy", "unhealthy", "starting", ""}
	for i, c := range got {
		if c.Health != want[i] {
			t.Errorf("%s: health = %q, want %q", c.Name, c.Health, want[i])
		}
	}
}

func TestDockerKeepsLastListOnError(t *testing.T) {
	src := &fakeDocker{events: make(chan events.Message)}
	src.set([]container.Summary{{ID: "a", Names: []string{"/a"}, State: container.StateRunning}}, nil)
	d := NewDocker(src, DockerOptions{}, nil)

	d.list(context.Background())
	src.set(nil, errors.New("daemon down"))
	d.list(context.Background())

	st := d.State()
	if st.Err != "daemon down" || len(st.Containers) != 1 {
		t.Fatalf("state = %+v, want last list kept with error", st)
	}

	src.set([]container.Summary{}, nil)
	d.list(context.Background())
	if st := d.State(); st.Err != "" || len(st.Containers) != 0 {
		t.Fatalf("state after recovery = %+v", st)
	}
}

func TestDockerEventTriggersDebouncedRefresh(t *testing.T) {
	src := &fakeDocker{events: make(chan events.Message)}
	d := NewDocker(src, DockerOptions{ListInterval: time.Hour, Debounce: 20 * time.Millisecond}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)

	waitFor(t, func() bool { return src.listCalls() == 1 }) // initial list

	// A burst of events should collapse into one refresh.
	for range 5 {
		src.events <- events.Message{Type: events.ContainerEventType, Action: events.ActionStart}
	}
	waitFor(t, func() bool { return src.listCalls() == 2 })
	time.Sleep(100 * time.Millisecond)
	if n := src.listCalls(); n != 2 {
		t.Fatalf("list called %d times, want 2 (burst should be debounced)", n)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
