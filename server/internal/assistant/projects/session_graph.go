package projects

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// graphSnapshotMaxAge bounds how stale a loaded handle snapshot may be. Writers outside the pass are not seen until
// the next reload, so a long pass reloads at this interval instead of trusting one listing for its whole run.
var graphSnapshotMaxAge = 2 * time.Second

// graphSnapshotNow is the snapshot clock; tests replace it.
var graphSnapshotNow = time.Now

// graphSessionSnapshot shares handle lookups within one projection or sort pass.
// A nil nodes slice means the full graph has not been loaded. A zero loadedAt marks a listing seeded by the caller
// for a single projection call, which is never reloaded.
type graphSessionSnapshot struct {
	graph    nodegraph.Reader
	nodes    []proto.SessionTreeNode
	loadedAt time.Time
	byKey    map[sessiontree.NodeKey]proto.SessionTreeNode
	byHandle map[sessiontree.NodeKey]*proto.SessionTreeNode
	// byID answers exact lookups when the snapshot was seeded with a complete listing by the display-only project
	// decorator (graphTreeListing); nil keeps them on GetNode.
	byID map[sessiontree.NodeKey]proto.SessionTreeNode
}

func (s *graphSessionSnapshot) invalidate() {
	*s = graphSessionSnapshot{graph: s.graph}
}

func (s *graphSessionSnapshot) lookup(ctx context.Context, key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
	// Exact lookups stay on GetNode, which reads by graph node ID and sees rows written during this call, unless the
	// display-only decorator seeded a complete listing indexed by that same ID. Handle lookups use the snapshot.
	if !byHandle {
		if s.byID != nil {
			id := sessiontree.NodeKey{MachineID: strings.TrimSpace(key.MachineID), SessionID: strings.TrimSpace(key.SessionID)}
			if n, ok := s.byID[id]; ok {
				return &n, nil
			}
			return nil, nil
		}
		return getGraphTreeNode(ctx, s.graph, key.MachineID, key.SessionID)
	}
	if key.SessionID == "" {
		return nil, nil
	}
	if err := s.load(ctx); err != nil {
		return nil, err
	}
	s.indexNodes()
	return s.byHandle[key], nil
}

func (s *graphSessionSnapshot) load(ctx context.Context) error {
	if s.nodes != nil && (s.loadedAt.IsZero() || graphSnapshotNow().Sub(s.loadedAt) < graphSnapshotMaxAge) {
		return nil
	}
	// Age the listing from when it started: rows written while it ran may be missing from it.
	started := graphSnapshotNow()
	nodes, err := listGraphTreeNodes(ctx, s.graph)
	if err != nil {
		return err
	}
	*s = graphSessionSnapshot{graph: s.graph, nodes: nodes, loadedAt: started}
	return nil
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
