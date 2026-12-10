package projects

import (
	"context"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// graphSessionSnapshot resolves sessions for one membership projection. A nil nodes slice means the full graph has not been loaded.
type graphSessionSnapshot struct {
	graph    nodegraph.Reader
	nodes    []proto.SessionTreeNode
	byKey    map[sessiontree.NodeKey]proto.SessionTreeNode
	byHandle map[sessiontree.NodeKey]*proto.SessionTreeNode
}

func (s *graphSessionSnapshot) lookup(ctx context.Context, key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
	// Exact lookups stay on GetNode: it reads by graph node ID, sees rows written during this call, and is not bound by
	// any listing cap. Only handle lookups, which otherwise list the whole graph per call, use the snapshot.
	if !byHandle {
		return getGraphTreeNode(ctx, s.graph, key.MachineID, key.SessionID)
	}
	if key.SessionID == "" {
		return nil, nil
	}
	if s.nodes == nil {
		nodes, err := listGraphTreeNodes(ctx, s.graph)
		if err != nil {
			return nil, err
		}
		s.nodes = nodes
	}
	s.indexNodes()
	return s.byHandle[key], nil
}

func (s *graphSessionSnapshot) indexNodes() {
	if s.byKey != nil {
		return
	}
	s.byKey = make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(s.nodes))
	s.byHandle = make(map[sessiontree.NodeKey]*proto.SessionTreeNode)
	for i := range s.nodes {
		n := &s.nodes[i]
		s.byKey[sessiontree.KeyOf(*n)] = *n
		if n.ResumeHandle == "" {
			continue
		}
		// Keep listing order on a complete tie, just as the direct handle lookup does.
		for _, machine := range [...]string{n.MachineID, sessiontree.RuntimeMachine(*n), ""} {
			key := sessiontree.NodeKey{MachineID: machine, SessionID: n.ResumeHandle}
			if preferGraphHandleMatch(n, s.byHandle[key]) {
				s.byHandle[key] = n
			}
		}
	}
}
