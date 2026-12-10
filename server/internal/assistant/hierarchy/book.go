package hierarchy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sessionTreeBook holds the in-memory fallback store used when the service runs without Postgres.
// Graph topology/nodes live in b.graph; mu only protects launches, briefs, and events
// (never held across b.graph calls).
type sessionTreeBook struct {
	opMu         sync.Mutex
	mu           sync.Mutex
	graph        nodegraph.Port
	fallbackOnce sync.Once
	fallback     *nodegraph.MemGraph
	launches     map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation
	launchBriefs map[assistantwire.SessionTreeOperationID]string
	briefs       map[sessiontree.NodeKey]assistantwire.SessionTreeBrief
	events       []proto.SessionTreeEvent
}

func (b *sessionTreeBook) nodeGraph() nodegraph.Port {
	if b.graph != nil {
		return b.graph
	}
	b.fallbackOnce.Do(func() {
		b.fallback = nodegraph.NewMemGraph()
	})
	return b.fallback
}

func listGraphTreeNodes(ctx context.Context, g nodegraph.Reader) ([]proto.SessionTreeNode, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]proto.SessionTreeNode, 0, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

func graphTreeNodesMap(ctx context.Context, g nodegraph.Reader) (map[sessiontree.NodeKey]proto.SessionTreeNode, error) {
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(nodes))
	for _, n := range nodes {
		out[sessiontree.KeyOf(n)] = n
	}
	return out, nil
}

func getGraphTreeNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, session))
	if err != nil || gn == nil {
		return nil, err
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return nil, nil
	}
	return &n, nil
}

func getGraphTreeNodeByHandle(ctx context.Context, g nodegraph.Reader, machine, handle string) (*proto.SessionTreeNode, error) {
	if handle == "" {
		return nil, nil
	}
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	var latest *proto.SessionTreeNode
	for _, n := range nodes {
		if (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			cp := n
			latest = &cp
		}
	}
	return latest, nil
}

func getGraphProjectRoot(ctx context.Context, g nodegraph.Reader) (sessiontree.NodeKey, error) {
	roots, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
	for _, r := range roots {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(r); ok {
			return sessiontree.KeyOf(n), nil
		}
	}
	return sessiontree.NodeKey{}, nil
}

func (b *sessionTreeBook) SessionTreeReferenceRules(ctx context.Context, caller sessiontree.NodeKey, aliases ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error) {
	allNodes, err := graphTreeNodesMap(ctx, b.nodeGraph())
	if err != nil {
		return nil, nil, nil, err
	}
	if !slices.Contains(aliases, caller.MachineID) {
		aliases = append(slices.Clone(aliases), caller.MachineID)
	}
	key := sessiontree.NodeKey{SessionID: caller.SessionID}
	var node proto.SessionTreeNode
	for _, machine := range aliases {
		key.MachineID = machine
		if exact, ok := allNodes[key]; ok {
			if node.SessionID != "" {
				return nil, nil, nil, sessiontree.ErrInvalidRef
			}
			node = exact
		}
	}
	if node.SessionID == "" {
		for _, n := range allNodes {
			if n.ResumeHandle == caller.SessionID &&
				(slices.Contains(aliases, n.MachineID) || slices.Contains(aliases, sessiontree.RuntimeMachine(n))) &&
				(node.SessionID == "" || n.SuccessorRef == "" && node.SuccessorRef != "" || n.SuccessorRef == node.SuccessorRef && n.UpdatedAt.After(node.UpdatedAt)) {
				node = n
			}
		}
	}
	if node.SessionID == "" {
		return nil, nil, nil, nil
	}
	g := b.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	shareConns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare})
	if err != nil {
		return nil, nil, nil, err
	}
	allowlist := make([]sessiontree.NodeKey, 0, len(shareConns))
	for _, conn := range shareConns {
		if conn.Dst.Kind == nodegraphwire.KindSession {
			k := sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
			if !slices.Contains(allowlist, k) {
				allowlist = append(allowlist, k)
			}
		}
	}
	grantConns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnQuoteGrant})
	if err != nil {
		return nil, nil, nil, err
	}
	grantMachines := append(slices.Clone(aliases), node.MachineID, sessiontree.RuntimeMachine(node))
	slices.Sort(grantMachines)
	grantMachines = slices.Compact(grantMachines)
	grantSessions := []string{node.SessionID, caller.SessionID, node.ResumeHandle}
	slices.Sort(grantSessions)
	grantSessions = slices.Compact(grantSessions)
	var grants []sessiontree.NodeKey
	for _, conn := range grantConns {
		if conn.Src.Kind != nodegraphwire.KindSession || conn.Dst.Kind != nodegraphwire.KindSession {
			continue
		}
		if slices.Contains(grantMachines, string(conn.Src.Scope)) && slices.Contains(grantSessions, string(conn.Src.Entity)) {
			k := sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
			if !slices.Contains(grants, k) {
				grants = append(grants, k)
			}
		}
	}
	return sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), node.RootMachineID, node.RootSessionID), allowlist, grants, nil
}

func (b *sessionTreeBook) SessionTreeSetReferenceAllowlist(ctx context.Context, actor, child sessiontree.NodeKey, targets []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error) {
	g := b.nodeGraph()
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return sessiontree.ReferenceAllowed, err
	}
	node := allNodes[child]
	tree := sessiontree.NewReferenceTree(sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), node.RootMachineID, node.RootSessionID))
	decision := sessiontree.ValidateReferenceAllowlist(tree, actor, child, targets)
	if decision != sessiontree.ReferenceAllowed {
		return decision, nil
	}
	srcID := nodegraphwire.SessionNodeID(child.MachineID, child.SessionID)
	if err := g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare}); err != nil {
		return sessiontree.ReferenceAllowed, err
	}
	for _, target := range targets {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnSiblingShare,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceExplicitBinding,
		}); err != nil {
			return sessiontree.ReferenceAllowed, err
		}
	}
	return decision, nil
}

func (b *sessionTreeBook) SessionTreeRecordUserReferences(ctx context.Context, to sessiontree.NodeKey, _ string, targets []sessiontree.NodeKey) error {
	g := b.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(to.MachineID, to.SessionID)
	for _, target := range targets {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnQuoteGrant,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceUser,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (b *sessionTreeBook) SessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest, createOnly ...bool) (proto.SessionTreeNode, error) {
	return b.sessionTreeUpsertRoot(ctx, req, len(createOnly) != 0 && createOnly[0], false)
}

func (b *sessionTreeBook) SessionTreeCreateRoot(ctx context.Context, req proto.SessionTreeRootRequest, resident bool) (proto.SessionTreeNode, error) {
	return b.sessionTreeUpsertRoot(ctx, req, true, resident)
}

func (b *sessionTreeBook) sessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest, createOnly, resident bool) (proto.SessionTreeNode, error) {
	node, err := sessiontree.ValidateRoot(req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	node.Resident = resident
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(node.MachineID, node.SessionID))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	isRoot := false
	if gn != nil {
		isRoot = gn.Labels["role"] == "project_root"
		if prev, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn); ok {
			if createOnly {
				return prev, nil
			}
			if prev.Depth != 0 {
				return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s already exists at depth %d",
					sessiontree.ErrDuplicateNode, node.MachineID, node.SessionID, prev.Depth)
			}
			prev.Kind, prev.Title, prev.Description = node.Kind, node.Title, node.Description
			prev.Repo, prev.Directories, prev.DefaultPool = node.Repo, node.Directories, node.DefaultPool
			prev.Zone, prev.Instructions, prev.TodoID = node.Zone, node.Instructions, node.TodoID
			prev.ProfileArtifact, prev.Workspace, prev.Policy = node.ProfileArtifact, node.Workspace, node.Policy
			prev.UpdatedAt = node.UpdatedAt
			node = prev
		}
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, isRoot)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := syncGraphWorkspace(ctx, g, node); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return node, nil
}

func (b *sessionTreeBook) SessionTreeUpdatePolicy(ctx context.Context, key sessiontree.NodeKey, policy *proto.SessionTreePolicy, resident bool, expected time.Time) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(key.MachineID, key.SessionID))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if gn == nil {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	cur, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	if err := sessiontree.CheckRuntimeVersion(cur, expected); err != nil {
		return proto.SessionTreeNode{}, err
	}
	next, err := sessiontree.ApplyPolicyUpdate(cur, policy, resident)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if next.Policy == cur.Policy && next.Resident == cur.Resident {
		return cur, nil
	}
	next.UpdatedAt = time.Now().UTC()
	_, err = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, gn.Labels["role"] == "project_root"))
	return next, err
}

func (b *sessionTreeBook) SessionTreeSpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest, reservations ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	pk := sessiontree.NodeKey{MachineID: strings.TrimSpace(req.ParentMachineID), SessionID: strings.TrimSpace(req.ParentSessionID)}
	parent, ok := allNodes[pk]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrParentNotFound, pk.MachineID, pk.SessionID)
	}
	treeNodes := sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), parent.RootMachineID, parent.RootSessionID)
	child, err := sessiontree.ValidateSpawn(treeNodes, req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	ck := sessiontree.KeyOf(child)
	if _, exists := allNodes[ck]; exists {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrDuplicateNode, ck.MachineID, ck.SessionID)
	}
	var reservedOp assistantwire.SessionTreeOperationID
	if len(reservations) != 0 {
		res := reservations[0]
		if sessiontree.MachineLiveCount(slices.Collect(maps.Values(allNodes)), child.MachineID) >= res.MachineCap {
			return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
		}
		b.mu.Lock()
		if _, exists := b.launches[res.OperationID]; exists {
			b.mu.Unlock()
			return proto.SessionTreeNode{}, sessiontree.ErrDuplicateNode
		}
		if b.launches == nil {
			b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
			b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
		}
		child.ResumeHandle = res.Target.String()
		b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
			OperationID: res.OperationID, MachineID: wireids.MachineID(ck.MachineID), SessionID: wireids.SessionID(ck.SessionID), Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: child.CreatedAt,
		}
		b.launchBriefs[res.OperationID] = res.Brief
		reservedOp = res.OperationID
		b.mu.Unlock()
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(child, false)); err != nil {
		if reservedOp != "" {
			b.mu.Lock()
			delete(b.launches, reservedOp)
			delete(b.launchBriefs, reservedOp)
			b.mu.Unlock()
		}
		return proto.SessionTreeNode{}, err
	}
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID(ck.MachineID, ck.SessionID),
		Dst:    nodegraphwire.SessionNodeID(pk.MachineID, pk.SessionID),
		Kind:   nodegraphwire.ConnParent,
		Source: nodegraphwire.SourceRuntime,
	}); err != nil {
		if reservedOp != "" {
			b.mu.Lock()
			delete(b.launches, reservedOp)
			delete(b.launchBriefs, reservedOp)
			b.mu.Unlock()
		}
		return proto.SessionTreeNode{}, err
	}
	if err := syncGraphWorkspace(ctx, g, child); err != nil {
		if reservedOp != "" {
			b.mu.Lock()
			delete(b.launches, reservedOp)
			delete(b.launchBriefs, reservedOp)
			b.mu.Unlock()
		}
		return proto.SessionTreeNode{}, err
	}
	return child, nil
}

func (b *sessionTreeBook) SessionTreeGet(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return getGraphTreeNode(ctx, b.nodeGraph(), strings.TrimSpace(machine), strings.TrimSpace(session))
}

func (b *sessionTreeBook) SessionTreeGetByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	return getGraphTreeNodeByHandle(ctx, b.nodeGraph(), machine, handle)
}

func (b *sessionTreeBook) SessionTreeObserveRegisteredSessions(ctx context.Context, machine string, live []string) error {
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}
	for _, session := range live {
		key := sessiontree.NodeKey{MachineID: machine, SessionID: session}
		cur, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
		if err != nil || cur == nil {
			continue
		}
		n := *cur
		if !n.Observed && n.Hibernated && !n.Hibernating && n.ResumeHandle == "" && !n.State.Terminal() && !sessiontree.IsProjectSessionID(n.SessionID) {
			n.Hibernated, n.ResumeHandle, n.UpdatedAt = false, session, time.Now().UTC()
			if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *sessionTreeBook) SessionTreeListByRoot(ctx context.Context, rootMachine, rootSession string) ([]proto.SessionTreeNode, error) {
	nodes, err := listGraphTreeNodes(ctx, b.nodeGraph())
	if err != nil {
		return nil, err
	}
	return sessiontree.FilterNodesByRoot(nodes, strings.TrimSpace(rootMachine), strings.TrimSpace(rootSession)), nil
}

func (b *sessionTreeBook) SessionTreeListRoots(ctx context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return nil, err
	}
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	var out []proto.SessionTreeNode
	for _, n := range nodes {
		if n.Depth == 0 && sessiontree.KeyOf(n) != rootKey {
			out = append(out, n)
		}
	}
	sessiontree.SortNodesDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeListAll(ctx context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	out, err := listGraphTreeNodes(ctx, b.nodeGraph())
	if err != nil {
		return nil, err
	}
	sessiontree.SortNodesDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeListByTodo(ctx context.Context, todoID string) ([]proto.SessionTreeNode, error) {
	tid := strings.TrimSpace(todoID)
	if tid == "" {
		return nil, nil
	}
	nodes, err := listGraphTreeNodes(ctx, b.nodeGraph())
	if err != nil {
		return nil, err
	}
	var out []proto.SessionTreeNode
	for _, n := range nodes {
		if n.TodoID == tid {
			out = append(out, n)
		}
	}
	sessiontree.SortNodesDesc(out)
	return out, nil
}

func (b *sessionTreeBook) SessionTreeUpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	if !req.State.Valid() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", sessiontree.ErrInvalidState, req.State)
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	cur, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(mid, sid))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if cur == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*cur)
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	if req.ExpectedState != "" && n.State != req.ExpectedState {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if (k == rootKey || sessiontree.IsProjectSessionID(sid)) && req.State.Terminal() {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	n.State = req.State
	if req.Dirty != nil {
		n.Workspace.Dirty = *req.Dirty
	}
	if req.ArtifactSummary != nil {
		n.ArtifactSummary = strings.TrimSpace(*req.ArtifactSummary)
	}
	n.UpdatedAt = time.Now().UTC()
	next := nodegraph.GraphNodeFromSessionTreeNode(n, k == rootKey)
	if req.ExpectedState != "" {
		commit, ok := g.(nodegraph.Committer)
		if !ok {
			return proto.SessionTreeNode{}, nodegraph.ErrUnsupported
		}
		_, err = commit.Commit(ctx, nodegraph.CommitRequest{
			CheckNodes: []nodegraph.NodeCheck{{ID: cur.ID, MustExist: true, ExpectedRevision: &cur.Revision}},
			PutNodes:   []nodegraph.Node{next},
		})
	} else {
		_, err = g.UpsertNode(ctx, next)
	}
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return n, nil
}

func (b *sessionTreeBook) SessionTreeUpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, _ := getGraphProjectRoot(ctx, g)
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	cur, err := getGraphTreeNode(ctx, g, mid, sid)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if cur == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	n := *cur
	if req.Title != nil {
		n.Title = strings.TrimSpace(*req.Title)
	}
	if req.Kind != nil {
		kind := *req.Kind
		if kind == "" {
			kind = proto.SessionTreeKindSession
		}
		if !kind.Valid() {
			return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", sessiontree.ErrInvalidKind, kind)
		}
		n.Kind = kind
	}
	if req.Description != nil {
		n.Description = strings.TrimSpace(*req.Description)
	}
	if req.Repo != nil {
		n.Repo = strings.TrimSpace(*req.Repo)
	}
	if req.Directories != nil {
		norm, err := sessiontree.NormalizeDirectories(*req.Directories)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		n.Directories = norm
	}
	if req.DefaultPool != nil {
		n.DefaultPool = strings.TrimSpace(*req.DefaultPool)
	}
	if req.Zone != nil {
		n.Zone = strings.TrimSpace(*req.Zone)
	}
	if req.Instructions != nil {
		n.Instructions = strings.TrimSpace(*req.Instructions)
	}
	if req.TodoID != nil {
		n.TodoID = strings.TrimSpace(*req.TodoID)
	}
	n.UpdatedAt = time.Now().UTC()
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, k == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return n, nil
}

func (b *sessionTreeBook) SessionTreeReparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	key, parentKey, err := sessiontree.ReparentKeys(req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur, ok := allNodes[key]
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	var parent *proto.SessionTreeNode
	if parentKey.SessionID != "" {
		p, ok := allNodes[parentKey]
		if !ok {
			return proto.SessionTreeNode{}, sessiontree.ErrParentNotFound
		}
		b.mu.Lock()
		pending := b.pendingHandoverEndpointLocked(p)
		b.mu.Unlock()
		if pending {
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
		parent = &p
	}
	if cur.ParentMachineID == parentKey.MachineID && cur.ParentSessionID == parentKey.SessionID {
		return cur, nil
	}
	updated, err := sessiontree.ReparentSubtree(sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), cur.RootMachineID, cur.RootSessionID), key, parent, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	for _, n := range updated {
		if b.pendingHandoverEndpointLocked(n) {
			b.mu.Unlock()
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
	}
	b.mu.Unlock()

	if parentKey.SessionID != "" {
		if _, err := g.PutConnection(nodegraph.WithAttenuatedReparent(ctx), nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(key.MachineID, key.SessionID),
			Dst:    nodegraphwire.SessionNodeID(parentKey.MachineID, parentKey.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceUser,
		}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	} else {
		srcID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
		if err := g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnParent}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}

	var moved proto.SessionTreeNode
	for _, n := range updated {
		nk := sessiontree.KeyOf(n)
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, nk == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if err := syncGraphWorkspace(ctx, g, n); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if nk == key {
			moved = n
		}
	}
	return moved, nil
}

func (b *sessionTreeBook) SessionTreeCancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	key := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	if key == rootKey || sessiontree.IsProjectSessionID(sid) {
		return proto.SessionTreeCancelResult{}, sessiontree.ErrInvalidState
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	target, ok := allNodes[key]
	if !ok {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	treeNodes := sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), target.RootMachineID, target.RootSessionID)
	keys, err := sessiontree.CollectSubtreeKeys(treeNodes, key)
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	now := time.Now().UTC()
	var res proto.SessionTreeCancelResult
	for _, k := range keys {
		n := allNodes[k]
		if n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && n.Workspace.Path != "" {
			res.PreservedWorktrees = append(res.PreservedWorktrees, n.Workspace)
		}
		if n.Observed || n.State.Terminal() {
			continue
		}
		n.State = proto.SessionTreeStateCanceled
		n.UpdatedAt = now
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, k == rootKey)); err != nil {
			return proto.SessionTreeCancelResult{}, err
		}
		res.Canceled = append(res.Canceled, n.EntityRef())
	}
	return res, nil
}

func (b *sessionTreeBook) SessionTreePatchRuntime(ctx context.Context, patch proto.SessionTreeRuntimePatch, expected time.Time, events ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(patch.Machine)
	sid := strings.TrimSpace(patch.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	cur, err := getGraphTreeNode(ctx, g, mid, sid)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if cur == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	if patch.ExpectedParent != "" && cur.ParentEntityRef() != patch.ExpectedParent {
		return proto.SessionTreeNode{}, sessiontree.ErrParentChanged
	}
	if err := sessiontree.CheckRuntimeVersion(*cur, expected); err != nil {
		return proto.SessionTreeNode{}, err
	}
	next, err := sessiontree.ApplyRuntimePatch(*cur, patch, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, k == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	b.moveBriefLocked(*cur, next.ResumeHandle)
	b.events = append(b.events, events...)
	b.mu.Unlock()
	return next, nil
}

func (b *sessionTreeBook) SessionTreeContinueNode(ctx context.Context, machine, oldSession string, expected time.Time, reservation assistantwire.SessionTreeLaunchReservation, _ ...string) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(machine)
	oldSID := strings.TrimSpace(oldSession)
	newSID := reservation.Target.String()
	if mid == "" || oldSID == "" || newSID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id, old session_id, and new session_id are required", sessiontree.ErrInvalidRef)
	}
	if oldSID == newSID {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: continuation session_id must differ from predecessor", sessiontree.ErrDuplicateNode)
	}
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	oldKey := sessiontree.NodeKey{MachineID: mid, SessionID: oldSID}
	cur, ok := allNodes[oldKey]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, oldSID)
	}
	if err := sessiontree.CheckContinuation(cur, expected); err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	for _, op := range b.launches {
		if op.MachineID.String() == mid && op.SessionID.String() == oldSID &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			b.mu.Unlock()
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
	}
	b.mu.Unlock()

	nodesList := slices.Collect(maps.Values(allNodes))
	if cur.Depth > 0 && sessiontree.MachineLiveCount(nodesList, mid) >= reservation.MachineCap {
		return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
	}
	if err := sessiontree.CheckResumeBudget(sessiontree.FilterNodesByRoot(nodesList, cur.RootMachineID, cur.RootSessionID), cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	newKey := sessiontree.NodeKey{MachineID: mid, SessionID: newSID}
	if _, exists := allNodes[newKey]; exists {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrDuplicateNode, mid, newSID)
	}
	now := time.Now().UTC()
	artifact := cur.HandoverArtifact
	oldRef := proto.SessionEntityRef(mid, oldSID)
	newRef := proto.SessionEntityRef(mid, newSID)

	next := cur
	next.SessionID = newSID
	next.State = proto.SessionTreeStateActive
	next.Hibernated = false
	next.Hibernating = false
	next.HibernatedAt = time.Time{}
	next.ResumeHandle = newSID
	next.RetryCount = 0
	next.RetryAfter = time.Time{}
	next.RetryAnchor = ""
	next.LastError = ""
	next.LastErrorKind = ""
	next.FinalFailureNotified = false
	next.HandoverArtifact = artifact
	next.HandoverPending = false
	next.HandoverCount = cur.HandoverCount + 1
	next.PredecessorRef = oldRef
	next.SuccessorRef = ""
	next.CreatedAt = now
	next.UpdatedAt = now

	cur.SuccessorRef = newRef
	cur.UpdatedAt = now
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(cur, oldKey == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, newKey == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if next.ParentSessionID != "" {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(next.MachineID, next.SessionID),
			Dst:    nodegraphwire.SessionNodeID(next.ParentMachineID, next.ParentSessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	if err := syncGraphWorkspace(ctx, g, next); err != nil {
		return proto.SessionTreeNode{}, err
	}

	b.mu.Lock()
	if b.launches == nil {
		b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
		b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
	}
	b.launches[reservation.OperationID] = assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(mid), SessionID: wireids.SessionID(newSID), Target: wireids.SessionID(newSID), Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: now,
	}
	b.launchBriefs[reservation.OperationID] = reservation.Brief
	b.mu.Unlock()

	continuesConn := nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID(cur.MachineID, cur.SessionID),
		Dst:    nodegraphwire.SessionNodeID(next.MachineID, next.SessionID),
		Kind:   nodegraphwire.ConnContinues,
		Source: nodegraphwire.SourceRuntime,
	}
	if savedConn, cerr := g.PutConnection(ctx, continuesConn); cerr == nil && savedConn.ID != "" {
		continuesConn = savedConn
	}
	g.Emit(ctx, nodegraphwire.Event{
		Kind:   nodegraphwire.HandoverCompleted,
		NodeID: continuesConn.Dst,
		Conn:   &continuesConn,
	})

	return next, nil
}

func (b *sessionTreeBook) failPendingLaunches(machine, session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, op := range b.launches {
		if op.MachineID.String() == machine && op.SessionID.String() == session &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			op.Phase = assistantwire.SessionTreeLaunchFailed
			b.launches[id] = op
		}
	}
}

func (b *sessionTreeBook) SessionTreeClaimResume(ctx context.Context, node proto.SessionTreeNode, cap int, launch ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key := sessiontree.KeyOf(node)
	cur := allNodes[key]
	if err := sessiontree.CheckResume(cur, node.UpdatedAt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	nodesList := slices.Collect(maps.Values(allNodes))
	if cur.Depth > 0 && sessiontree.MachineLiveCount(nodesList, sessiontree.RuntimeMachine(node)) >= cap {
		return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
	}
	if err := sessiontree.CheckResumeBudget(sessiontree.FilterNodesByRoot(nodesList, cur.RootMachineID, cur.RootSessionID), cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur.Hibernated, cur.Hibernating, cur.UpdatedAt = false, true, time.Now().UTC()
	if cur.Kind == proto.SessionTreeKindProject && cur.ResumeHandle == "" {
		cur.RuntimeMachine = wireids.MachineID(sessiontree.RuntimeMachine(node))
	}
	if len(launch) != 0 {
		res := launch[0]
		b.mu.Lock()
		if b.launches == nil {
			b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
			b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
		}
		if res.Resume {
			b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
				OperationID: res.OperationID, MachineID: wireids.MachineID(cur.MachineID), SessionID: wireids.SessionID(cur.SessionID),
				Target: res.Target, Phase: assistantwire.SessionTreeLaunchDispatched, CreatedAt: cur.UpdatedAt,
				StartParams: res.StartParams, Resume: true,
			}
		} else {
			if cur.Kind != proto.SessionTreeKindProject || cur.ResumeHandle != "" {
				b.mu.Unlock()
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			if _, exists := b.launches[res.OperationID]; exists {
				b.mu.Unlock()
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			cur.Hibernating, cur.ResumeHandle = false, res.Target.String()
			b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
				OperationID: res.OperationID, MachineID: wireids.MachineID(cur.MachineID), SessionID: wireids.SessionID(cur.SessionID),
				Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: cur.UpdatedAt,
			}
			b.launchBriefs[res.OperationID] = res.Brief
		}
		b.mu.Unlock()
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(cur, key == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return cur, nil
}

func (b *sessionTreeBook) SessionTreeLaunches(_ context.Context, operationID assistantwire.SessionTreeOperationID) ([]assistantwire.SessionTreeLaunchOperation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.SessionTreeLaunchOperation
	for _, op := range b.launches {
		if operationID == op.OperationID || operationID == "" && (op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			out = append(out, op)
		}
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeDispatchLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, expected time.Time, ws proto.SessionWorkspaceBinding, params ...json.RawMessage) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}
	key := sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}
	cur, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	if err != nil {
		return err
	}
	var n proto.SessionTreeNode
	if cur != nil {
		n = *cur
	}
	b.mu.Lock()
	stored := b.launches[op.OperationID]
	if stored.Phase != assistantwire.SessionTreeLaunchReserved || n.State.Terminal() || sessiontree.CheckRuntimeVersion(n, expected) != nil {
		b.mu.Unlock()
		return sessiontree.ErrInvalidState
	}
	if len(params) != 0 {
		stored.StartParams = params[0]
	} else if len(op.StartParams) != 0 {
		stored.StartParams = op.StartParams
	}
	stored.Phase = assistantwire.SessionTreeLaunchDispatched
	b.launches[op.OperationID] = stored
	b.mu.Unlock()

	n.Workspace.Path, n.Workspace.Branch = ws.Path, ws.Branch
	n.UpdatedAt = time.Now().UTC()
	if _, err = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
		return err
	}
	return syncGraphWorkspace(ctx, g, n)
}

func syncGraphWorkspace(ctx context.Context, g nodegraph.Port, n proto.SessionTreeNode) error {
	if g == nil {
		return nil
	}
	src := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
	wtNode, wsConn, ok := nodegraph.WorktreeNodeFromSession(n)
	if !ok {
		return g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnWorkspace})
	}
	if _, err := g.UpsertNode(ctx, wtNode); err != nil {
		return err
	}
	if existing, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnWorkspace}); err == nil {
		for _, c := range existing {
			if c.Dst != wsConn.Dst {
				if rerr := g.RemoveConnection(ctx, c.ID); rerr != nil {
					return rerr
				}
			}
		}
	}
	_, err := g.PutConnection(ctx, wsConn)
	return err
}

func (b *sessionTreeBook) SessionTreeFinishLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle, failure string) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key := sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}
	n := allNodes[key]

	b.mu.Lock()
	stored := b.launches[op.OperationID]
	if stored.Phase == assistantwire.SessionTreeLaunchStarted || stored.Phase == assistantwire.SessionTreeLaunchFailed {
		b.mu.Unlock()
		return n, nil
	}
	if stored.Phase != op.Phase || stored.OperationID == "" || handle != "" && stored.Phase != assistantwire.SessionTreeLaunchDispatched {
		b.mu.Unlock()
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	stored.Phase = assistantwire.SessionTreeLaunchStarted
	if stored.Resume {
		n.Hibernating = false
		n.Hibernated = handle == ""
		if handle == "" {
			stored.Phase = assistantwire.SessionTreeLaunchFailed
		} else {
			b.moveBriefLocked(n, handle)
			n.ResumeHandle = handle
			n.HibernatedAt = time.Time{}
			if !n.State.Terminal() {
				n.State = proto.SessionTreeStateActive
			}
		}
		n.UpdatedAt = time.Now().UTC()
		stored.StartParams = nil
		b.launches[op.OperationID] = stored
		b.mu.Unlock()
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		return n, nil
	}
	if handle == "" {
		stored.Phase = assistantwire.SessionTreeLaunchFailed
	} else if !n.State.Terminal() {
		b.putBriefLocked(sessiontree.RuntimeMachine(n), handle, n.SessionID, b.launchBriefs[op.OperationID])
	}
	delete(b.launchBriefs, op.OperationID)
	stored.StartParams = nil
	b.launches[op.OperationID] = stored
	b.mu.Unlock()

	var contUpdates []proto.SessionTreeNode
	if n.PredecessorRef != "" {
		n, contUpdates = planSessionTreeContinuation(allNodes, n, handle != "")
	}
	if handle == "" {
		if !n.State.Terminal() {
			if sessiontree.IsProjectSessionID(n.SessionID) {
				n.Hibernated = true
			} else {
				n.State = proto.SessionTreeStateFailed
			}
		}
	}
	n.ResumeHandle, n.LastError, n.UpdatedAt = handle, failure, time.Now().UTC()
	for _, upd := range contUpdates {
		uk := sessiontree.KeyOf(upd)
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(upd, uk == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if upd.ParentSessionID != "" {
			_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
				Src:    nodegraphwire.SessionNodeID(upd.MachineID, upd.SessionID),
				Dst:    nodegraphwire.SessionNodeID(upd.ParentMachineID, upd.ParentSessionID),
				Kind:   nodegraphwire.ConnParent,
				Source: nodegraphwire.SourceRuntime,
			})
		}
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return n, nil
}

func planSessionTreeContinuation(allNodes map[sessiontree.NodeKey]proto.SessionTreeNode, next proto.SessionTreeNode, started bool) (proto.SessionTreeNode, []proto.SessionTreeNode) {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	key := sessiontree.NodeKey{MachineID: next.MachineID, SessionID: oldID}
	old := allNodes[key]
	if old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted {
		return next, nil
	}
	if old.SuccessorRef != next.EntityRef() || !old.HandoverPending {
		return next, nil
	}
	samePosition := old.RootEntityRef() == next.RootEntityRef() && old.Depth == next.Depth &&
		old.ParentMachineID == next.ParentMachineID && old.ParentSessionID == next.ParentSessionID
	if old.Depth == 0 && samePosition {
		next.RootSessionID = next.SessionID
	}
	old.UpdatedAt = time.Now().UTC()
	old.HandoverPending = false
	if !started || !samePosition || old.State.Terminal() || next.State.Terminal() {
		old.SuccessorRef = ""
		next.PredecessorRef = ""
		if started && (!samePosition || old.State.Terminal()) && !next.State.Terminal() {
			next.State = proto.SessionTreeStateCanceled
		}
		return next, []proto.SessionTreeNode{old}
	}
	old.State = proto.SessionTreeStateCompleted
	updates := []proto.SessionTreeNode{old}
	for k, child := range allNodes {
		if k == key || k == sessiontree.KeyOf(next) {
			continue
		}
		changed := false
		if child.ParentMachineID == old.MachineID && child.ParentSessionID == old.SessionID {
			child.ParentSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
			changed = true
		}
		if old.Depth == 0 && child.RootMachineID == old.MachineID && child.RootSessionID == old.SessionID {
			child.RootSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
			changed = true
		}
		if changed {
			updates = append(updates, child)
		}
	}
	return next, updates
}

func (b *sessionTreeBook) pendingHandoverEndpointLocked(n proto.SessionTreeNode) bool {
	if n.HandoverPending {
		return true
	}
	if n.PredecessorRef != "" {
		for _, op := range b.launches {
			if op.MachineID.String() == n.MachineID && op.SessionID.String() == n.SessionID &&
				(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
				return true
			}
		}
	}
	return false
}

func (b *sessionTreeBook) moveBriefLocked(node proto.SessionTreeNode, handle string) {
	if handle == "" || handle == node.ResumeHandle {
		return
	}
	machine := sessiontree.RuntimeMachine(node)
	key := sessiontree.NodeKey{MachineID: machine, SessionID: node.ResumeHandle}
	if brief, ok := b.briefs[key]; ok && brief.Node.String() == node.SessionID {
		delete(b.briefs, key)
		brief.Target = wireids.SessionID(handle)
		b.briefs[sessiontree.NodeKey{MachineID: machine, SessionID: handle}] = brief
	}
}

func (b *sessionTreeBook) putBriefLocked(machine, target, node, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if b.briefs == nil {
		b.briefs = make(map[sessiontree.NodeKey]assistantwire.SessionTreeBrief)
	}
	b.briefs[sessiontree.NodeKey{MachineID: machine, SessionID: target}] = assistantwire.SessionTreeBrief{Machine: wireids.MachineID(machine), Target: wireids.SessionID(target), Node: wireids.SessionID(node), Text: text}
}

func (b *sessionTreeBook) SessionTreeBriefs(_ context.Context, machine string) ([]assistantwire.SessionTreeBrief, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.SessionTreeBrief
	for k, brief := range b.briefs {
		if k.MachineID == machine {
			out = append(out, brief)
		}
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeDeleteBrief(_ context.Context, machine, target string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.briefs, sessiontree.NodeKey{MachineID: machine, SessionID: target})
	return nil
}

func (b *sessionTreeBook) SessionTreeAddEvent(_ context.Context, event proto.SessionTreeEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, event)
	return nil
}

func (b *sessionTreeBook) SessionTreeReadEvents(_ context.Context, parent, node proto.EntityRef, pages ...assistantwire.SessionTreeEventPage) ([]proto.SessionTreeEvent, int64, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var page assistantwire.SessionTreeEventPage
	if len(pages) > 0 {
		page = pages[0]
	}
	page = page.Normalize()
	out := []proto.SessionTreeEvent{}
	var lastID int64
	hasMore := false
	for i, event := range b.events {
		id := int64(i + 1)
		if id <= page.AfterID {
			continue
		}
		if (parent == "" || event.ParentRef == parent) && (node == "" || event.NodeRef == node) {
			if len(out) == page.Limit {
				hasMore = true
				break
			}
			out = append(out, event)
			lastID = id
		}
	}
	return out, lastID, hasMore, nil
}
