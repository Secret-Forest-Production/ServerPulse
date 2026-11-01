package collector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/moby/moby/client"

	"github.com/Secret-Forest-Production/serverpulse/internal/logs"
)

// ErrNoLogs means this node cannot read container logs (Docker disabled).
var ErrNoLogs = errors.New("container logs are not available (Docker disabled)")

// ContainerLogs implements logs.Source: it inspects the container for its
// TTY setting, then opens the log stream with timestamps.
func (d *MobyDockerSource) ContainerLogs(ctx context.Context, id string, o logs.Options) (io.ReadCloser, bool, error) {
	ins, err := d.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return nil, false, mapDockerErr(err)
	}
	tty := ins.Container.Config != nil && ins.Container.Config.Tty
	opts := client.ContainerLogsOptions{
		ShowStdout: o.Stdout,
		ShowStderr: o.Stderr,
		Timestamps: true,
		Follow:     o.Follow,
		Tail:       strconv.FormatUint(uint64(o.Tail), 10),
	}
	if !o.Since.IsZero() {
		opts.Since = fmt.Sprintf("%d.%09d", o.Since.Unix(), o.Since.Nanosecond())
	}
	rc, err := d.cli.ContainerLogs(ctx, id, opts)
	if err != nil {
		return nil, false, mapDockerErr(err)
	}
	return rc, tty, nil
}

// StreamLogs resolves ref like Act does (ID, name, or unique ID prefix) and
// streams that container's logs. It returns the container name for the
// metadata log record.
func (d *Docker) StreamLogs(ctx context.Context, ref string, o logs.Options, send logs.Sender) (string, logs.Stats, error) {
	src, ok := d.src.(logs.Source)
	if !ok {
		return "", logs.Stats{}, ErrNoLogs
	}
	c, err := d.Resolve(ref)
	if err != nil {
		return "", logs.Stats{}, err
	}
	st, err := logs.Stream(ctx, src, c.GetId(), o, send)
	return c.GetName(), st, err
}
