package collector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// ContainerController changes container state. MobyDockerSource implements
// it; it is separate from DockerSource so read-only fakes stay small.
type ContainerController interface {
	ContainerStart(ctx context.Context, id string) error
	ContainerStop(ctx context.Context, id string, timeout time.Duration) error
	ContainerRestart(ctx context.Context, id string, timeout time.Duration) error
	ContainerState(ctx context.Context, id string) (container.ContainerState, error)
}

var (
	ErrContainerNotFound = errors.New("container not found")
	ErrAmbiguous         = errors.New("container reference is ambiguous")
	ErrProtected         = errors.New("container is protected")
	ErrNoController      = errors.New("container actions are not available (Docker disabled)")
)

func (d *MobyDockerSource) ContainerStart(ctx context.Context, id string) error {
	_, err := d.cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return mapDockerErr(err)
}

func (d *MobyDockerSource) ContainerStop(ctx context.Context, id string, timeout time.Duration) error {
	secs := int(timeout.Seconds())
	_, err := d.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &secs})
	return mapDockerErr(err)
}

func (d *MobyDockerSource) ContainerRestart(ctx context.Context, id string, timeout time.Duration) error {
	secs := int(timeout.Seconds())
	_, err := d.cli.ContainerRestart(ctx, id, client.ContainerRestartOptions{Timeout: &secs})
	return mapDockerErr(err)
}

func (d *MobyDockerSource) ContainerState(ctx context.Context, id string) (container.ContainerState, error) {
	res, err := d.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return "", mapDockerErr(err)
	}
	if res.Container.State == nil {
		return "", nil
	}
	return res.Container.State.Status, nil
}

func mapDockerErr(err error) error {
	if err != nil && errdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %v", ErrContainerNotFound, err)
	}
	return err
}

// Resolve finds a container in the latest list by exact ID, exact name, or
// an ID prefix of at least 4 characters (PRD §4.D "container reference").
func (d *Docker) Resolve(ref string) (*pulsev1.Container, error) {
	list := d.State().Containers
	ref = strings.TrimPrefix(ref, "/")
	for _, c := range list {
		if c.GetId() == ref || c.GetName() == ref {
			return c, nil
		}
	}
	if len(ref) < 4 {
		return nil, fmt.Errorf("%w: %q", ErrContainerNotFound, ref)
	}
	var matches []*pulsev1.Container
	for _, c := range list {
		if strings.HasPrefix(c.GetId(), ref) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("%w: %q", ErrContainerNotFound, ref)
	case 1:
		return matches[0], nil
	default:
		var names []string
		for _, c := range matches {
			names = append(names, c.GetName())
		}
		return nil, fmt.Errorf("%w: %q matches %s", ErrAmbiguous, ref, strings.Join(names, ", "))
	}
}

// Act runs a start/stop/restart and returns the container and its state
// afterwards. It refreshes the list so the next snapshot already shows the
// change instead of waiting for the next poll or Docker event.
func (d *Docker) Act(ctx context.Context, ref string, action pulsev1.ContainerActionType, stopTimeout time.Duration) (*pulsev1.Container, pulsev1.ContainerState, error) {
	ctl, ok := d.src.(ContainerController)
	if !ok {
		return nil, 0, ErrNoController
	}
	c, err := d.Resolve(ref)
	if err != nil {
		return nil, 0, err
	}
	if c.GetProtected() {
		return c, c.GetState(), fmt.Errorf("%w: %s (actions.protected_containers)", ErrProtected, c.GetName())
	}

	switch action {
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START:
		err = ctl.ContainerStart(ctx, c.GetId())
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP:
		err = ctl.ContainerStop(ctx, c.GetId(), stopTimeout)
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART:
		err = ctl.ContainerRestart(ctx, c.GetId(), stopTimeout)
	default:
		return c, c.GetState(), fmt.Errorf("unsupported action %v", action)
	}
	defer d.Refresh()
	if err != nil {
		return c, c.GetState(), err
	}

	st, err := ctl.ContainerState(ctx, c.GetId())
	if err != nil {
		// The action itself succeeded; only the follow-up inspect failed.
		return c, pulsev1.ContainerState_CONTAINER_STATE_UNSPECIFIED, nil
	}
	return c, convertState(st), nil
}
