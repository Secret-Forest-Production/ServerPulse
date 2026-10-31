package aggregator

import (
	"io"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
)

// DialFunc opens a unary client to a worker for proxied calls.
type DialFunc func(t client.Target) (pulsev1.PulseServiceClient, io.Closer, error)

func defaultDial(t client.Target) (pulsev1.PulseServiceClient, io.Closer, error) {
	conn, c, err := client.Dial(t)
	if err != nil {
		return nil, nil, err
	}
	return c, conn, nil
}

// Route returns a client for a configured worker, authenticated with the
// cluster token, so the server can proxy ContainerAction and log streams to
// the node that owns the container (PRD §6.2). Connections are opened lazily
// (gRPC connects on first use) and reused; Close releases them.
func (a *Aggregator) Route(nodeID string) (pulsev1.PulseServiceClient, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.nodes {
		if w.cfg.NodeID != nodeID {
			continue
		}
		if w.rpc == nil {
			c, closer, err := a.opts.Dial(client.Target{Name: w.cfg.NodeID, Address: w.cfg.Address, Token: a.opts.Token})
			if err != nil {
				return nil, false
			}
			w.rpc, w.rpcCloser = c, closer
		}
		return w.rpc, true
	}
	return nil, false
}

// closeRoutes releases proxy connections when the aggregator stops.
func (a *Aggregator) closeRoutes() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.nodes {
		if w.rpcCloser != nil {
			w.rpcCloser.Close()
			w.rpc, w.rpcCloser = nil, nil
		}
	}
}
