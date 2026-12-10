package treehibernate

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// graphHandleSnapshot shares one lazy listing across a publication batch.
type graphHandleSnapshot struct {
	graph    nodegraph.Reader
	byHandle map[string][]proto.SessionTreeNode
	loadedAt time.Time
}

// graphSnapshotMaxAge bounds how stale a loaded handle snapshot may be; writers outside the batch are seen after it.
var graphSnapshotMaxAge = 2 * time.Second

// graphSnapshotNow is the snapshot clock; tests replace it.
var graphSnapshotNow = time.Now

func (s *graphHandleSnapshot) lookup(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	if handle == "" {
		return nil, nil
	}
	if s.byHandle == nil || graphSnapshotNow().Sub(s.loadedAt) >= graphSnapshotMaxAge {
		started := graphSnapshotNow() // age the listing from when it started
		nodes, err := listGraphTreeNodes(ctx, s.graph)
		if err != nil {
			return nil, err
		}
		s.byHandle = make(map[string][]proto.SessionTreeNode)
		s.loadedAt = started
		for _, n := range nodes {
			if n.ResumeHandle != "" {
				s.byHandle[n.ResumeHandle] = append(s.byHandle[n.ResumeHandle], n)
			}
		}
	}
	return graphHandleMatch(s.byHandle[handle], machine, handle), nil
}

func graphHandleMatch(nodes []proto.SessionTreeNode, machine, handle string) *proto.SessionTreeNode {
	var latest *proto.SessionTreeNode
	for i := range nodes {
		n := &nodes[i]
		if n.ResumeHandle == handle && (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(*n) == machine) &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			latest = n
		}
	}
	if latest == nil {
		return nil
	}
	n := *latest
	return &n
}
