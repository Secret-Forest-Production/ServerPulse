package collector

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// fakeController is a DockerSource that can also change container state.
type fakeController struct {
	fakeDocker
	calls    []string
	actErr   error
	newState container.ContainerState
}

func (f *fakeController) ContainerStart(_ context.Context, id string) error {
	f.calls = append(f.calls, "start "+id)
	return f.actErr
}

func (f *fakeController) ContainerStop(_ context.Context, id string, t time.Duration) error {
	f.calls = append(f.calls, fmt.Sprintf("stop %s %s", id, t))
	return f.actErr
}

func (f *fakeController) ContainerRestart(_ context.Context, id string, t time.Duration) error {
	f.calls = append(f.calls, fmt.Sprintf("restart %s %s", id, t))
	return f.actErr
}

func (f *fakeController) ContainerState(context.Context, string) (container.ContainerState, error) {
	return f.newState, nil
}

func newActionDocker(t *testing.T) (*Docker, *fakeController) {
	t.Helper()
	src := &fakeController{newState: container.StateRunning}
	src.events = make(chan events.Message)
	src.set([]container.Summary{
		{ID: "aaaa1111", Names: []string{"/immich-postgres"}, State: container.StateRunning},
		{ID: "aaaa2222", Names: []string{"/immich-redis"}, State: container.StateRunning},
		{ID: "bbbb3333", Names: []string{"/tailscale"}, State: container.StateRunning},
	}, nil)
	d := NewDocker(src, DockerOptions{Protected: func(n string) bool { return n == "tailscale" }}, nil)
	d.list(context.Background())
	return d, src
}

func TestResolve(t *testing.T) {
	d, _ := newActionDocker(t)
	for ref, want := range map[string]string{
		"immich-redis":  "immich-redis",
		"/immich-redis": "immich-redis",
		"aaaa1111":      "immich-postgres",
		"bbbb":          "tailscale",
	} {
		c, err := d.Resolve(ref)
		if err != nil || c.GetName() != want {
			t.Errorf("Resolve(%q) = %v, %v; want %s", ref, c.GetName(), err, want)
		}
	}
	if _, err := d.Resolve("aaaa"); !errors.Is(err, ErrAmbiguous) {
		t.Errorf("aaaa should be ambiguous, got %v", err)
	}
	if _, err := d.Resolve("abc"); !errors.Is(err, ErrContainerNotFound) {
		t.Errorf("short unknown ref: %v", err)
	}
	if _, err := d.Resolve("nope-nope"); !errors.Is(err, ErrContainerNotFound) {
		t.Errorf("unknown ref: %v", err)
	}
}

func TestActRunsActionAndRefreshes(t *testing.T) {
	d, src := newActionDocker(t)
	c, st, err := d.Act(context.Background(), "immich-postgres", pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c.GetName() != "immich-postgres" || st != pulsev1.ContainerState_CONTAINER_STATE_RUNNING {
		t.Fatalf("got %v %v", c.GetName(), st)
	}
	if len(src.calls) != 1 || src.calls[0] != "restart aaaa1111 10s" {
		t.Fatalf("calls = %v", src.calls)
	}
	select {
	case <-d.refresh:
	default:
		t.Error("Act should request an immediate list refresh")
	}
}

func TestActRefusesProtected(t *testing.T) {
	d, src := newActionDocker(t)
	_, _, err := d.Act(context.Background(), "tailscale", pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP, time.Second)
	if !errors.Is(err, ErrProtected) || len(src.calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, src.calls)
	}
}

func TestActWithoutController(t *testing.T) {
	src := &fakeDocker{events: make(chan events.Message)}
	d := NewDocker(src, DockerOptions{}, nil)
	if _, _, err := d.Act(context.Background(), "x", pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START, time.Second); !errors.Is(err, ErrNoController) {
		t.Fatalf("got %v", err)
	}
}
