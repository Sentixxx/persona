package nodegraph

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// BackingStore is the narrow Phase 1 persistence adapter over existing DB tables
// (session_tree_nodes, session_tree_projects, session_tree_project_root, session_tree_attachments,
// session_tree_user_references, task_links).
type BackingStore interface {
	GetSessionTreeNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error)
	ListSessionTreeNodes(ctx context.Context, limit int) ([]proto.SessionTreeNode, error)
	UpsertSessionTreeNode(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error)
	ReparentSessionTreeNode(ctx context.Context, machine, session, parentMachine, parentSession string) (proto.SessionTreeNode, error)
	GetProjectRoot(ctx context.Context) (machine, session string, err error)
	SetProjectRoot(ctx context.Context, machine, session string) error
	ListProjects(ctx context.Context) ([]assistantwire.ProjectRecord, error)
	ListProjectAssignments(ctx context.Context) ([]assistantwire.ProjectAssignment, error)
	ListLeaderIDs(ctx context.Context) ([]string, error)
	ListReferenceEdges(ctx context.Context, srcMachine, srcSession string) ([]nodegraphwire.Connection, error)
	ListWorkLinks(ctx context.Context) ([]nodegraphwire.Connection, error)
}

// HandleBacking is an optional BackingStore extension for indexed resume-handle lookups.
type HandleBacking interface {
	GetSessionTreeNodeByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error)
}

// GraphIndexBacking provides direct persistence against the unified nodes and connections index tables.
type GraphIndexBacking interface {
	GetGraphNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error)
	GetGraphNodeByHandle(ctx context.Context, machine, handle string) (*nodegraphwire.Node, error)
	ListGraphNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error)
	ListGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error)
	UpsertGraphNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error)
	PutGraphConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error)
	RemoveGraphConnection(ctx context.Context, id nodegraphwire.ConnectionID) error
	RemoveGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) error
}

// StoreAdapter implements Port and HookSink over a BackingStore when DB is available,
// or falls back to MemGraph when backing is nil.
type StoreAdapter struct {
	backing BackingStore
	mem     *MemGraph
	clock   clock.Clock
}

// NewStoreAdapter constructs a StoreAdapter. When backing is nil, all operations use MemGraph.
func NewStoreAdapter(backing BackingStore) *StoreAdapter {
	return NewStoreAdapterWithClock(backing, clock.System{})
}

// NewStoreAdapterWithClock uses c for commit timestamps and lease deadlines.
func NewStoreAdapterWithClock(backing BackingStore, c clock.Clock) *StoreAdapter {
	if c == nil {
		c = clock.System{}
	}
	mem := NewMemGraph()
	if setter, ok := any(mem).(interface{ SetClock(clock.Clock) }); ok {
		setter.SetClock(c)
	}
	return &StoreAdapter{clock: c, backing: backing, mem: mem}
}

func (s *StoreAdapter) Clock() clock.Clock { return s.clock }

func (s *StoreAdapter) now() time.Time { return clockTime(s.clock) }

type dynamicBacking interface {
	Active() bool
}

type graphIndexProvider interface {
	GraphIndex() GraphIndexBacking
}

type attenuatedReparentKey struct{}

// WithAttenuatedReparent marks ctx as an already-attenuated subtree reparent so ConnParent
// validation runs against the post-reparent policy rather than the pre-reparent snapshot.
func WithAttenuatedReparent(ctx context.Context) context.Context {
	return context.WithValue(ctx, attenuatedReparentKey{}, true)
}

// IsAttenuatedReparent reports whether ctx was tagged by WithAttenuatedReparent.
func IsAttenuatedReparent(ctx context.Context) bool {
	return ctx != nil && ctx.Value(attenuatedReparentKey{}) != nil
}

func (s *StoreAdapter) useBacking() bool {
	if s.backing == nil {
		return false
	}
	if d, ok := s.backing.(dynamicBacking); ok {
		return d.Active()
	}
	return true
}

func (s *StoreAdapter) indexBacking() GraphIndexBacking {
	if s.backing == nil {
		return nil
	}
	if p, ok := s.backing.(graphIndexProvider); ok {
		return p.GraphIndex()
	}
	if idx, ok := s.backing.(GraphIndexBacking); ok {
		return idx
	}
	return nil
}

func (s *StoreAdapter) hasTreeBacking() bool {
	if !s.useBacking() {
		return false
	}
	if db, ok := s.backing.(dbBacking); ok {
		return db.tree() != nil
	}
	return true
}

// Mem returns the fallback/hook-hosting MemGraph backing this adapter.
func (s *StoreAdapter) Mem() *MemGraph { return s.mem }

// RegisterConstraint registers c on the adapter's hook table.
func (s *StoreAdapter) RegisterConstraint(c Constraint) { s.mem.RegisterConstraint(c) }

// RegisterSubscriber registers sub on the adapter's hook table.
func (s *StoreAdapter) RegisterSubscriber(sub Subscriber) { s.mem.RegisterSubscriber(sub) }

// RegisterDecorator registers d on the adapter's hook table.
func (s *StoreAdapter) RegisterDecorator(d Decorator) { s.mem.RegisterDecorator(d) }

// RegisterPolicyHook registers p on the adapter's hook table.
func (s *StoreAdapter) RegisterPolicyHook(p PolicyHook) { s.mem.RegisterPolicyHook(p) }

// GetNode fetches a single node by ID from GraphIndexBacking / BackingStore (or MemGraph when nil).
func (s *StoreAdapter) GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	if idx := s.indexBacking(); idx != nil {
		n, err := idx.GetGraphNode(ctx, id)
		if err != nil || n != nil {
			return n, err
		}
		return s.mem.GetNode(ctx, id)
	}
	if !s.useBacking() {
		return s.mem.GetNode(ctx, id)
	}
	if id.Kind == nodegraphwire.KindSession {
		n, err := s.backing.GetSessionTreeNode(ctx, string(id.Scope), string(id.Entity))
		if err != nil {
			return nil, err
		}
		if n != nil {
			rm, rs, err := s.backing.GetProjectRoot(ctx)
			if err != nil {
				return nil, err
			}
			isRoot := rm != "" && rs != "" && n.MachineID == rm && n.SessionID == rs
			gn := GraphNodeFromSessionTreeNode(*n, isRoot)
			return &gn, nil
		}
	}
	if id.Kind == nodegraphwire.KindWorktree {
		rows, err := s.backing.ListSessionTreeNodes(ctx, 2000)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if wt, _, ok := WorktreeNodeFromSession(row); ok && wt.ID == id {
				cp := cloneNode(wt)
				return &cp, nil
			}
		}
	}
	if id.Kind == nodegraphwire.KindProject {
		projs, err := s.backing.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range projs {
			if string(p.ID) == string(id.Entity) {
				state := nodegraphwire.StateActive
				if p.Status == "archived" || p.Status == "merged" {
					state = nodegraphwire.StateTerminal
				} else if p.Status == "paused" {
					state = nodegraphwire.StateHibernated
				}
				return &nodegraphwire.Node{
					ID:        id,
					Kind:      nodegraphwire.KindProject,
					State:     state,
					Labels:    map[string]string{"node_key": p.NodeKey, "status": p.Status, "name": p.Name},
					CreatedAt: p.CreatedAt,
					UpdatedAt: p.UpdatedAt,
				}, nil
			}
		}
	}
	return s.mem.GetNode(ctx, id)
}

// GetNodeByHandle resolves a session-tree node by runtime resume handle.
func (s *StoreAdapter) GetNodeByHandle(ctx context.Context, machine, handle string) (*nodegraphwire.Node, error) {
	if idx := s.indexBacking(); idx != nil {
		n, err := idx.GetGraphNodeByHandle(ctx, machine, handle)
		if err != nil || n != nil {
			return n, err
		}
		return lookupNodeByHandle(ctx, s.mem, machine, handle)
	}
	if !s.useBacking() {
		return lookupNodeByHandle(ctx, s.mem, machine, handle)
	}
	if hb, ok := s.backing.(HandleBacking); ok {
		n, err := hb.GetSessionTreeNodeByHandle(ctx, machine, handle)
		if err != nil || n == nil {
			return nil, err
		}
		rm, rs, err := s.backing.GetProjectRoot(ctx)
		if err != nil {
			return nil, err
		}
		isRoot := rm != "" && rs != "" && n.MachineID == rm && n.SessionID == rs
		gn := GraphNodeFromSessionTreeNode(*n, isRoot)
		return &gn, nil
	}
	nodes, err := s.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	var best *nodegraphwire.Node
	var bestSession proto.SessionTreeNode
	for i := range nodes {
		gn := nodes[i]
		tn, ok := SessionTreeNodeFromGraphNode(gn)
		if !ok || tn.ResumeHandle != handle {
			continue
		}
		if machine != "" && tn.MachineID != machine && tn.RuntimeMachine.String() != machine &&
			!(tn.MachineID == "assistant" && tn.Kind == proto.SessionTreeKindProject && tn.RootMachineID == machine) {
			continue
		}
		if best == nil || tn.UpdatedAt.After(bestSession.UpdatedAt) || (tn.UpdatedAt.Equal(bestSession.UpdatedAt) && tn.SessionID < bestSession.SessionID) {
			cp := cloneNode(gn)
			best = &cp
			bestSession = tn
		}
	}
	return best, nil
}

// ListNodes returns all matching nodes from GraphIndexBacking / BackingStore and MemGraph.
// CompleteNodeListing reports whether ListNodes returns every node GetNode can find: true over the nodes index or
// memory alone; false over a session-tree backing, whose listing is capped.
func (s *StoreAdapter) CompleteNodeListing() bool {
	return s.indexBacking() != nil || !s.useBacking()
}

func (s *StoreAdapter) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	if idx := s.indexBacking(); idx != nil {
		rows, err := idx.ListGraphNodes(ctx, filter)
		if err != nil {
			return nil, err
		}
		byID := make(map[nodegraphwire.NodeID]nodegraphwire.Node, len(rows))
		for _, n := range rows {
			byID[n.ID] = n
		}
		memNodes, err := s.mem.ListNodes(ctx, filter)
		if err != nil {
			return nil, err
		}
		for _, n := range memNodes {
			if _, exists := byID[n.ID]; !exists {
				byID[n.ID] = n
			}
		}
		out := make([]nodegraphwire.Node, 0, len(byID))
		for _, n := range byID {
			out = append(out, n)
		}
		sortNodesByID(out)
		return out, nil
	}
	if !s.useBacking() {
		return s.mem.ListNodes(ctx, filter)
	}
	byID := make(map[nodegraphwire.NodeID]nodegraphwire.Node)
	if filter.Kind == "" || filter.Kind == nodegraphwire.KindSession || filter.Kind == nodegraphwire.KindProject || filter.Kind == nodegraphwire.KindWorktree {
		rm, rs, err := s.backing.GetProjectRoot(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := s.backing.ListSessionTreeNodes(ctx, 2000)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			isRoot := rm != "" && rs != "" && row.MachineID == rm && row.SessionID == rs
			gn := GraphNodeFromSessionTreeNode(row, isRoot)
			if matchesNodeFilter(gn, filter) {
				byID[gn.ID] = gn
			}
			if wt, _, ok := WorktreeNodeFromSession(row); ok && matchesNodeFilter(wt, filter) {
				byID[wt.ID] = wt
			}
		}
	}
	memNodes, err := s.mem.ListNodes(ctx, filter)
	if err != nil {
		return nil, err
	}
	for _, n := range memNodes {
		if _, exists := byID[n.ID]; !exists {
			byID[n.ID] = n
		}
	}
	out := make([]nodegraphwire.Node, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	sortNodesByID(out)
	return out, nil
}

// ListConnections returns all matching connections from GraphIndexBacking / BackingStore and MemGraph.
func (s *StoreAdapter) ListConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	// Apply visibility after merging: an expired index row still shadows its memory copy.
	rows, err := s.allConnections(ctx, nodegraphwire.ConnFilter{Src: filter.Src, Dst: filter.Dst, Kind: filter.Kind, IncludeExpired: true})
	if err != nil {
		return nil, err
	}
	now := s.now()
	return slices.DeleteFunc(rows, func(c Connection) bool {
		return c.Epoch < filter.MinEpoch || (!filter.IncludeExpired && !c.ExpiresAt.IsZero() && !c.ExpiresAt.After(now))
	}), nil
}

func (s *StoreAdapter) allConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	if idx := s.indexBacking(); idx != nil {
		rows, err := idx.ListGraphConnections(ctx, filter)
		if err != nil {
			return nil, err
		}
		byID := make(map[nodegraphwire.ConnectionID]nodegraphwire.Connection, len(rows))
		for _, c := range rows {
			byID[c.ID] = c
		}
		memConns, err := s.mem.ListConnections(ctx, filter)
		if err != nil {
			return nil, err
		}
		for _, c := range memConns {
			if _, exists := byID[c.ID]; !exists {
				byID[c.ID] = c
			}
		}
		out := make([]nodegraphwire.Connection, 0, len(byID))
		for _, c := range byID {
			out = append(out, c)
		}
		slices.SortFunc(out, func(a, b nodegraphwire.Connection) int {
			return cmp.Compare(a.ID, b.ID)
		})
		return out, nil
	}
	if !s.useBacking() {
		return s.mem.ListConnections(ctx, filter)
	}
	byID := make(map[nodegraphwire.ConnectionID]nodegraphwire.Connection)
	add := func(c nodegraphwire.Connection) {
		if matchesConnFilter(c, filter) {
			byID[c.ID] = c
		}
	}
	wantKind := func(k nodegraphwire.ConnectionKind) bool {
		return filter.Kind == "" || filter.Kind == k
	}
	if wantKind(nodegraphwire.ConnParent) || wantKind(nodegraphwire.ConnWorkspace) {
		rows, err := s.backing.ListSessionTreeNodes(ctx, 2000)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if wantKind(nodegraphwire.ConnParent) && row.ParentSessionID != "" {
				src := nodegraphwire.SessionNodeID(row.MachineID, row.SessionID)
				dst := nodegraphwire.SessionNodeID(row.ParentMachineID, row.ParentSessionID)
				add(nodegraphwire.Connection{
					ID:        defaultConnectionID(src, nodegraphwire.ConnParent, dst),
					Src:       src,
					Dst:       dst,
					Kind:      nodegraphwire.ConnParent,
					Source:    nodegraphwire.SourceRuntime,
					Revision:  1,
					CreatedAt: row.CreatedAt,
					UpdatedAt: row.UpdatedAt,
				})
			}
			if wantKind(nodegraphwire.ConnWorkspace) {
				if _, wsConn, ok := WorktreeNodeFromSession(row); ok {
					wsConn.ID = defaultConnectionID(wsConn.Src, nodegraphwire.ConnWorkspace, wsConn.Dst)
					add(wsConn)
				}
			}
		}
	}
	if wantKind(nodegraphwire.ConnBelongsTo) {
		projs, err := s.backing.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		projectNodeByID := make(map[assistantwire.ProjectID]nodegraphwire.NodeID, len(projs))
		for _, p := range projs {
			if m, sid, ok := parseSessionRef(p.NodeKey); ok {
				projectNodeByID[p.ID] = nodegraphwire.SessionNodeID(m, sid)
			}
		}
		assignments, err := s.backing.ListProjectAssignments(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range assignments {
			if a.SubjectKind != "session" || (a.State != "assigned" && a.State != "held_out") {
				continue
			}
			var src nodegraphwire.NodeID
			if m, sid, ok := parseSessionRef(a.NodeKey); ok {
				src = nodegraphwire.SessionNodeID(m, sid)
			} else {
				continue
			}
			dst := nodegraphwire.ExternalNodeID()
			if a.State == "assigned" {
				if pnode, ok := projectNodeByID[a.ProjectID]; ok {
					dst = pnode
				} else {
					dst = nodegraphwire.ProjectNodeID(string(a.ProjectID))
				}
			}
			srcKind := nodegraphwire.EdgeSource(a.Source)
			if a.Locked {
				srcKind = nodegraphwire.SourceOwnerLock
			}
			add(nodegraphwire.Connection{
				ID:        defaultConnectionID(src, nodegraphwire.ConnBelongsTo, dst),
				Src:       src,
				Dst:       dst,
				Kind:      nodegraphwire.ConnBelongsTo,
				Source:    srcKind,
				Locked:    a.Locked,
				Meta:      MarshalProjectFilingMeta(a),
				Revision:  1,
				UpdatedAt: a.UpdatedAt,
			})
		}
	}
	if wantKind(nodegraphwire.ConnManages) {
		projs, err := s.backing.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		nodes, err := s.backing.ListSessionTreeNodes(ctx, 2000)
		if err != nil {
			return nil, err
		}
		leaders, err := s.backing.ListLeaderIDs(ctx)
		if err != nil {
			return nil, err
		}
		leaderSet := make(map[string]bool, len(leaders))
		for _, id := range leaders {
			leaderSet[id] = true
		}
		nodeByKey := make(map[string]proto.SessionTreeNode, len(nodes))
		for _, n := range nodes {
			nodeByKey[string(n.EntityRef())] = n
		}
		for _, p := range projs {
			m, sid, ok := parseSessionRef(p.NodeKey)
			if !ok {
				continue
			}
			dst := nodegraphwire.SessionNodeID(m, sid)
			dirID := p.MasterDirectionID.String()
			n := nodeByKey[p.NodeKey]
			handle := n.ResumeHandle
			if handle == "" {
				handle = dirID
			}
			if handle == "" || (!leaderSet[dirID] && !leaderSet[handle]) {
				continue
			}
			runtimeMachine := n.RuntimeMachine.String()
			if runtimeMachine == "" {
				runtimeMachine = m
			}
			src := nodegraphwire.SessionNodeID(runtimeMachine, handle)
			add(nodegraphwire.Connection{
				ID:        defaultConnectionID(src, nodegraphwire.ConnManages, dst),
				Src:       src,
				Dst:       dst,
				Kind:      nodegraphwire.ConnManages,
				Perms:     []nodegraphwire.Perm{nodegraphwire.PermManage, nodegraphwire.PermRead, nodegraphwire.PermMessage},
				Source:    nodegraphwire.SourceExplicitBinding,
				Meta:      MarshalManagesMeta(string(p.ID), dirID),
				Revision:  max(1, p.Revision),
				CreatedAt: p.CreatedAt,
				UpdatedAt: p.UpdatedAt,
			})
		}
	}
	if wantKind(nodegraphwire.ConnSiblingShare) || wantKind(nodegraphwire.ConnQuoteGrant) {
		if filter.Src != nil && filter.Src.Kind == nodegraphwire.KindSession {
			edges, err := s.backing.ListReferenceEdges(ctx, string(filter.Src.Scope), string(filter.Src.Entity))
			if err != nil {
				return nil, err
			}
			for _, e := range edges {
				add(e)
			}
		}
	}
	if wantKind(nodegraphwire.ConnWorksOn) {
		links, err := s.backing.ListWorkLinks(ctx)
		if err != nil {
			return nil, err
		}
		for _, l := range links {
			add(l)
		}
	}
	memConns, err := s.mem.ListConnections(ctx, filter)
	if err != nil {
		return nil, err
	}
	for _, c := range memConns {
		if _, exists := byID[c.ID]; !exists {
			byID[c.ID] = c
		}
	}
	out := make([]nodegraphwire.Connection, 0, len(byID))
	for _, c := range byID {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b nodegraphwire.Connection) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Can evaluates action from src to dst over this StoreAdapter.
func (s *StoreAdapter) Can(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
	return evalPolicyHooks(ctx, s, s.mem.snapshotPolicyHooks(), src, dst, action)
}

// Decorate runs registered Decorators for ids.
func (s *StoreAdapter) Decorate(ctx context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration, error) {
	return runDecorators(ctx, s.mem.snapshotDecorators(), ids)
}

// UpsertNode persists node via BackingStore / GraphIndexBacking (when present) and notifies Subscribers.
func (s *StoreAdapter) UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	if !s.useBacking() {
		return s.mem.UpsertNode(ctx, node)
	}
	idx := s.indexBacking()
	if s.hasTreeBacking() {
		if treeNode, ok := SessionTreeNodeFromGraphNode(node); ok {
			saved, err := s.backing.UpsertSessionTreeNode(ctx, treeNode)
			if err != nil {
				return nodegraphwire.Node{}, err
			}
			isRoot := node.Labels["role"] == "project_root"
			if isRoot {
				if err := s.backing.SetProjectRoot(ctx, saved.MachineID, saved.SessionID); err != nil {
					return nodegraphwire.Node{}, err
				}
			}
			out := GraphNodeFromSessionTreeNode(saved, isRoot)
			if idx != nil {
				row, err := idx.GetGraphNode(ctx, out.ID)
				if err != nil {
					return Node{}, err
				}
				if row != nil {
					if len(row.Meta) == 0 {
						row.Meta = out.Meta
					}
					out = *row
				}
			}
			s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
				ID:        s.mem.nextEventID(),
				Kind:      nodegraphwire.NodeUpserted,
				Seq:       s.mem.seq.Add(1),
				Timestamp: s.now(),
				NodeID:    out.ID,
			})
			return out, nil
		}
	}
	if idx != nil {
		saved, err := idx.UpsertGraphNode(ctx, node)
		if err != nil {
			return nodegraphwire.Node{}, err
		}
		s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
			ID:        s.mem.nextEventID(),
			Kind:      nodegraphwire.NodeUpserted,
			Seq:       s.mem.seq.Add(1),
			Timestamp: s.now(),
			NodeID:    saved.ID,
		})
		return saved, nil
	}
	return s.mem.UpsertNode(ctx, node)
}

// PutConnection validates Constraints against s and commits conn.
func (s *StoreAdapter) PutConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	if !s.useBacking() {
		return s.mem.PutConnection(ctx, conn)
	}
	if err := CheckConnection(conn); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if err := s.mem.validatePutWithReader(ctx, s, conn); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if conn.Kind == nodegraphwire.ConnParent && s.hasTreeBacking() {
		updated, err := s.backing.ReparentSessionTreeNode(ctx,
			string(conn.Src.Scope), string(conn.Src.Entity),
			string(conn.Dst.Scope), string(conn.Dst.Entity),
		)
		if err != nil {
			return nodegraphwire.Connection{}, err
		}
		now := s.now()
		out := cloneConn(conn)
		if out.ID == "" {
			out.ID = defaultConnectionID(out.Src, out.Kind, out.Dst)
		}
		out.Revision = max(1, out.Revision)
		out.CreatedAt = updated.CreatedAt
		out.UpdatedAt = updated.UpdatedAt
		if idx := s.indexBacking(); idx != nil {
			rows, err := idx.ListGraphConnections(ctx, ConnFilter{Src: &conn.Src, Dst: &conn.Dst, Kind: conn.Kind, IncludeExpired: true})
			if err != nil {
				return Connection{}, err
			}
			if len(rows) == 1 {
				out = rows[0]
			}
		}
		cp := cloneConn(out)
		s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
			ID:        s.mem.nextEventID(),
			Kind:      nodegraphwire.ConnectionPut,
			Seq:       s.mem.seq.Add(1),
			Timestamp: now,
			NodeID:    cp.Src,
			Conn:      &cp,
		})
		return out, nil
	}
	if idx := s.indexBacking(); idx != nil {
		saved, err := idx.PutGraphConnection(ctx, conn)
		if err != nil {
			return nodegraphwire.Connection{}, err
		}
		cp := cloneConn(saved)
		s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
			ID:        s.mem.nextEventID(),
			Kind:      nodegraphwire.ConnectionPut,
			Seq:       s.mem.seq.Add(1),
			Timestamp: s.now(),
			NodeID:    cp.Src,
			Conn:      &cp,
		})
		return saved, nil
	}
	return s.mem.PutConnection(ctx, conn)
}

// RemoveConnection validates Constraints and deletes a connection by ID.
func (s *StoreAdapter) RemoveConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	if !s.useBacking() {
		return s.mem.RemoveConnection(ctx, id)
	}
	conns, err := s.ListConnections(ctx, nodegraphwire.ConnFilter{IncludeExpired: true})
	if err != nil {
		return err
	}
	idx := s.indexBacking()
	for _, c := range conns {
		if c.ID == id {
			if err := s.mem.validateRemoveWithReader(ctx, s, c); err != nil {
				return err
			}
			if c.Kind == nodegraphwire.ConnParent && s.hasTreeBacking() {
				if _, err := s.backing.ReparentSessionTreeNode(ctx, string(c.Src.Scope), string(c.Src.Entity), "", ""); err != nil {
					return err
				}
			} else if idx != nil {
				if err := idx.RemoveGraphConnection(ctx, id); err != nil {
					return err
				}
			} else {
				return s.mem.RemoveConnection(ctx, id)
			}
			cp := cloneConn(c)
			s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
				ID:        s.mem.nextEventID(),
				Kind:      nodegraphwire.ConnectionRemoved,
				Seq:       s.mem.seq.Add(1),
				Timestamp: s.now(),
				NodeID:    cp.Src,
				Conn:      &cp,
			})
			return nil
		}
	}
	return s.mem.RemoveConnection(ctx, id)
}

// RemoveConnections validates Constraints and deletes matching connections.
func (s *StoreAdapter) RemoveConnections(ctx context.Context, filter nodegraphwire.ConnFilter) error {
	if !s.useBacking() {
		return s.mem.RemoveConnections(ctx, filter)
	}
	idx := s.indexBacking()
	if idx != nil {
		conns, err := idx.ListGraphConnections(ctx, filter)
		if err != nil {
			return err
		}
		for _, c := range conns {
			if err := s.mem.validateRemoveWithReader(ctx, s, c); err != nil {
				return err
			}
		}
		for _, c := range conns {
			if c.Kind == nodegraphwire.ConnParent && s.hasTreeBacking() {
				if _, err := s.backing.ReparentSessionTreeNode(ctx, string(c.Src.Scope), string(c.Src.Entity), "", ""); err != nil {
					return err
				}
			} else {
				if err := idx.RemoveGraphConnection(ctx, c.ID); err != nil {
					return err
				}
			}
			cp := cloneConn(c)
			s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
				ID:        s.mem.nextEventID(),
				Kind:      nodegraphwire.ConnectionRemoved,
				Seq:       s.mem.seq.Add(1),
				Timestamp: s.now(),
				NodeID:    cp.Src,
				Conn:      &cp,
			})
		}
		return s.mem.RemoveConnections(ctx, filter)
	}
	if filter.Kind == "" || filter.Kind == nodegraphwire.ConnParent {
		conns, err := s.ListConnections(ctx, nodegraphwire.ConnFilter{Src: filter.Src, Dst: filter.Dst, Kind: nodegraphwire.ConnParent})
		if err != nil {
			return err
		}
		for _, c := range conns {
			if err := s.mem.validateRemoveWithReader(ctx, s, c); err != nil {
				return err
			}
			if _, err := s.backing.ReparentSessionTreeNode(ctx, string(c.Src.Scope), string(c.Src.Entity), "", ""); err != nil {
				return err
			}
			cp := cloneConn(c)
			s.mem.notifySubscribers(ctx, s.mem.snapshotSubscribers(), nodegraphwire.Event{
				ID:        s.mem.nextEventID(),
				Kind:      nodegraphwire.ConnectionRemoved,
				Seq:       s.mem.seq.Add(1),
				Timestamp: s.now(),
				NodeID:    cp.Src,
				Conn:      &cp,
			})
		}
	}
	return s.mem.RemoveConnections(ctx, filter)
}

// Emit forwards ev to all registered Subscribers.
func (s *StoreAdapter) Emit(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = s.now()
	}
	s.mem.Emit(ctx, ev)
}

func parseSessionRef(ref string) (machine, session string, ok bool) {
	raw, found := strings.CutPrefix(strings.TrimSpace(ref), "session:")
	if !found {
		return "", "", false
	}
	m, s, ok := strings.Cut(raw, "/")
	if !ok || m == "" || s == "" {
		return "", "", false
	}
	return m, s, true
}

var (
	_ Kernel   = (*StoreAdapter)(nil)
	_ HookSink = (*StoreAdapter)(nil)
)

func (s *StoreAdapter) kernelBacking() graphKernelBacking {
	backing, _ := s.indexBacking().(graphKernelBacking)
	return backing
}

func (s *StoreAdapter) memoryKernel() (Kernel, bool) {
	if s.useBacking() {
		return nil, false
	}
	return AsKernel(s.mem)
}

func (s *StoreAdapter) Commit(ctx context.Context, req CommitRequest) (CommitReceipt, error) {
	backing := s.kernelBacking()
	if backing == nil {
		if k, ok := s.memoryKernel(); ok {
			return k.Commit(ctx, req)
		}
		return CommitReceipt{}, ErrUnsupported
	}
	for _, edge := range req.PutEdges {
		if err := s.mem.validatePutWithReader(ctx, s, edge); err != nil {
			return CommitReceipt{}, err
		}
	}
	if len(req.RemoveEdges) > 0 {
		rows, err := s.ListConnections(ctx, ConnFilter{IncludeExpired: true})
		if err != nil {
			return CommitReceipt{}, err
		}
		for _, edge := range rows {
			if slices.Contains(req.RemoveEdges, edge.ID) {
				if err := s.mem.validateRemoveWithReader(ctx, s, edge); err != nil {
					return CommitReceipt{}, err
				}
			}
		}
	}
	receipt, err := backing.CommitGraph(ctx, req, s.now())
	if err != nil {
		return CommitReceipt{}, err
	}
	for _, event := range req.Events {
		if event.Timestamp.IsZero() {
			event.Timestamp = receipt.CommittedAt
		}
		s.Emit(ctx, event)
	}
	return receipt, nil
}

func (s *StoreAdapter) ClaimDue(ctx context.Context, kinds []SignalKind, owner LeaseOwner, limit int, ttl time.Duration) ([]Delivery, error) {
	if backing := s.kernelBacking(); backing != nil {
		return backing.ClaimDueSignals(ctx, kinds, owner, limit, ttl, s.now())
	}
	if k, ok := s.memoryKernel(); ok {
		return k.ClaimDue(ctx, kinds, owner, limit, ttl)
	}
	return nil, ErrUnsupported
}

func (s *StoreAdapter) RetryAfter(ctx context.Context, claim Claim, delay time.Duration, reason string) error {
	if backing := s.kernelBacking(); backing != nil {
		return backing.RetrySignalAfter(ctx, claim, delay, reason, s.now())
	}
	if k, ok := s.memoryKernel(); ok {
		return k.RetryAfter(ctx, claim, delay, reason)
	}
	return ErrUnsupported
}

func (s *StoreAdapter) Discard(ctx context.Context, claim Claim, state SignalState, reason string) error {
	if backing := s.kernelBacking(); backing != nil {
		return backing.DiscardSignal(ctx, claim, state, reason, s.now())
	}
	if k, ok := s.memoryKernel(); ok {
		return k.Discard(ctx, claim, state, reason)
	}
	return ErrUnsupported
}

func (s *StoreAdapter) ListSignals(ctx context.Context, filter SignalFilter) ([]Signal, error) {
	if backing := s.kernelBacking(); backing != nil {
		return backing.ListGraphSignals(ctx, filter)
	}
	if k, ok := s.memoryKernel(); ok {
		return k.ListSignals(ctx, filter)
	}
	return nil, ErrUnsupported
}

// Verify checks the directed delegation path and the permission bound at every hop.
func (s *StoreAdapter) Verify(ctx context.Context, auth Authority) (Decision, error) {
	now := s.now()
	if !auth.ExpiresAt.IsZero() && !auth.ExpiresAt.After(now) {
		return Decision{Code: "expired", Reason: "grant expired"}, ErrExpired
	}
	if auth.Principal.IsZero() || auth.Target.IsZero() || len(auth.Chain) == 0 {
		return Decision{Code: "invalid_chain"}, nil
	}
	var edges []Connection
	var err error
	if idx, ok := s.indexBacking().(interface {
		GraphGrantEdges(context.Context, []ConnectionID) ([]Connection, error)
	}); ok {
		ids := make([]ConnectionID, len(auth.Chain))
		for i, hop := range auth.Chain {
			ids[i] = hop.Edge
		}
		edges, err = idx.GraphGrantEdges(ctx, ids)
	} else {
		edges, err = s.allConnections(ctx, ConnFilter{IncludeExpired: true})
	}
	if err != nil {
		return Decision{}, err
	}
	byID := make(map[ConnectionID]Connection, len(edges))
	for _, edge := range edges {
		byID[edge.ID] = edge
	}
	current := auth.Principal
	var previous []Perm
	for i, hop := range auth.Chain {
		edge, ok := byID[hop.Edge]
		if !ok {
			return Decision{Code: "revoked", Reason: "grant edge was removed"}, ErrNotFound
		}
		if edge.Src != current {
			return Decision{Code: "invalid_chain"}, nil
		}
		if Epoch(edge.Epoch) != hop.Epoch {
			return Decision{Code: "fenced", Reason: "grant epoch changed"}, ErrFenced
		}
		if !edge.ExpiresAt.IsZero() && !edge.ExpiresAt.After(now) {
			return Decision{Code: "expired", Reason: "grant expired"}, ErrExpired
		}
		if i > 0 && !grantsAll(previous, edge.Perms) {
			return Decision{Code: "permission_escalation"}, nil
		}
		current, previous = edge.Dst, edge.Perms
	}
	if current != auth.Target {
		return Decision{Code: "invalid_chain"}, nil
	}
	if !grantsAll(previous, auth.Perms) {
		return Decision{Code: "permission_escalation"}, nil
	}
	required := grantActionPermission(auth.Action)
	if required == "" || !slices.Contains(auth.Perms, required) {
		return Decision{Code: "permission_denied"}, nil
	}
	return Decision{Allowed: true, Authority: &auth}, nil
}

func grantsAll(bound, requested []Perm) bool {
	for _, p := range requested {
		if !slices.Contains(bound, p) {
			return false
		}
	}
	return true
}

func grantActionPermission(action Action) Perm {
	switch action {
	case nodegraphwire.ActionRead:
		return nodegraphwire.PermRead
	case nodegraphwire.ActionReport, nodegraphwire.ActionMessage:
		return nodegraphwire.PermMessage
	case nodegraphwire.ActionWorkspaceWrite:
		return nodegraphwire.PermWrite
	case nodegraphwire.ActionOutboundWrite:
		return nodegraphwire.PermOutbound
	case nodegraphwire.ActionSpawn, nodegraphwire.ActionManage:
		return nodegraphwire.PermManage
	}
	return ""
}

// sortNodesByID orders nodes by ID.String() as a plain comparison sort would, building each ID string once instead
// of twice per comparison (listings hold thousands of nodes and are sorted on every call).
func sortNodesByID(nodes []nodegraphwire.Node) {
	keys := make([]string, len(nodes))
	order := make([]int, len(nodes))
	for i := range nodes {
		keys[i], order[i] = nodes[i].ID.String(), i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(keys[a], keys[b]) })
	sorted := make([]nodegraphwire.Node, len(nodes))
	for i, j := range order {
		sorted[i] = nodes[j]
	}
	copy(nodes, sorted)
}
