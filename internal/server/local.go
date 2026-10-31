package server

import (
	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// LocalCluster is the Cluster of a worker: just the local node.
type LocalCluster struct {
	Ref   *pulsev1.NodeRef
	Local func() *pulsev1.NodeSnapshot
}

func (l LocalCluster) Nodes() []*pulsev1.NodeRef { return []*pulsev1.NodeRef{l.Ref} }

func (l LocalCluster) Snapshot() []*pulsev1.NodeSnapshot {
	return []*pulsev1.NodeSnapshot{l.Local()}
}
