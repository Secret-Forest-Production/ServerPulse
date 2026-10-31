package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
)

// directory knows where to send node-scoped requests: a configured endpoint
// by name (the master proxies to its workers), or, in direct mode, a worker's
// own address under a "home→stb-2" name. The fallback controller updates the
// worker lists from another goroutine, hence the mutex.
type directory struct {
	mu      sync.Mutex
	targets map[string]client.Target
	workers map[string][]client.Worker // endpoint → known workers
	pinned  map[string]bool            // endpoint has a config fallback list; ignore learned ones
}

func newDirectory(ts []client.Target) *directory {
	d := &directory{targets: map[string]client.Target{}, workers: map[string][]client.Worker{}, pinned: map[string]bool{}}
	for _, t := range ts {
		d.targets[t.Name] = t
	}
	return d
}

// seed sets the starting worker list: the config override wins over the
// cache, as in the fallback controller.
func (d *directory) seed(endpoint string, override, cached []client.Worker) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(override) > 0 {
		d.workers[endpoint], d.pinned[endpoint] = slices.Clone(override), true
		return
	}
	d.workers[endpoint] = slices.Clone(cached)
}

// learn records workers reported by a master's ListNodes.
func (d *directory) learn(endpoint string, ws []client.Worker) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.pinned[endpoint] {
		d.workers[endpoint] = slices.Clone(ws)
	}
}

func (d *directory) target(name string) (client.Target, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.targets[name]; ok {
		return t, nil
	}
	ep, node, ok := client.ParseDirectName(name)
	if !ok {
		return client.Target{}, fmt.Errorf("unknown endpoint %q", name)
	}
	base, ok := d.targets[ep]
	if !ok {
		return client.Target{}, fmt.Errorf("unknown endpoint %q", ep)
	}
	for _, w := range d.workers[ep] {
		if w.NodeID == node {
			base.Name, base.Address = name, w.Address
			return base, nil
		}
	}
	return client.Target{}, fmt.Errorf("no address known for %s", node)
}

// actFunc sends a container action to wherever the node's data came from.
func actFunc(dir *directory) tui.ActFunc {
	return func(ctx context.Context, req tui.ActionRequest) (*pulsev1.ContainerActionResponse, error) {
		t, err := dir.target(req.Endpoint)
		if err != nil {
			return nil, err
		}
		conn, c, err := client.Dial(t)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return c.ContainerAction(ctx, &pulsev1.ContainerActionRequest{
			NodeId:      req.NodeID,
			ContainerId: req.ContainerID,
			Action:      req.Action,
			RequestId:   newRequestID(),
		})
	}
}

// newRequestID returns a random ID that ties the CLI request to the audit
// records on the master and the worker.
func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
