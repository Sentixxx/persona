package sessiontreecomp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sessionTreeBook holds the in-memory fallback store used when the service runs without Postgres
// (unit tests and lightweight headless instances).
type sessionTreeBook struct {
	mu                 sync.Mutex
	nodes              map[sessiontree.NodeKey]proto.SessionTreeNode
	projectRoot        sessiontree.NodeKey
	launches           map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation
	launchBriefs       map[assistantwire.SessionTreeOperationID]string
	briefs             map[sessiontree.NodeKey]assistantwire.SessionTreeBrief
	events             []proto.SessionTreeEvent
	referenceAllowlist map[sessiontree.NodeKey][]sessiontree.NodeKey
	userReferences     map[sessiontree.NodeKey][]sessiontree.NodeKey
}

func (b *sessionTreeBook) ensureLocked() {
	if b.nodes == nil {
		b.nodes = make(map[sessiontree.NodeKey]proto.SessionTreeNode)
	}
}

func (b *sessionTreeBook) listByRootLocked(rootMachine, rootSession string) []proto.SessionTreeNode {
	var out []proto.SessionTreeNode
	for _, n := range b.nodes {
		if n.RootMachineID == rootMachine && n.RootSessionID == rootSession {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := cmp.Compare(a.Depth, b.Depth); c != 0 {
			return c
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out
}

func (b *sessionTreeBook) SessionTreeUpsertRoot(_ context.Context, req proto.SessionTreeRootRequest, createOnly ...bool) (proto.SessionTreeNode, error) {
	node, err := sessiontree.ValidateRoot(req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureLocked()
	k := sessiontree.KeyOf(node)
	if prev, ok := b.nodes[k]; ok {
		if len(createOnly) != 0 && createOnly[0] {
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
	b.nodes[k] = node
	return node, nil
}

func (b *sessionTreeBook) SessionTreeSpawnChild(_ context.Context, req proto.SessionTreeSpawnRequest, reservations ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureLocked()
	pk := sessiontree.NodeKey{MachineID: strings.TrimSpace(req.ParentMachineID), SessionID: strings.TrimSpace(req.ParentSessionID)}
	parent, ok := b.nodes[pk]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrParentNotFound, pk.MachineID, pk.SessionID)
	}
	treeNodes := b.listByRootLocked(parent.RootMachineID, parent.RootSessionID)
	child, err := sessiontree.ValidateSpawn(treeNodes, req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	ck := sessiontree.KeyOf(child)
	if _, exists := b.nodes[ck]; exists {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrDuplicateNode, ck.MachineID, ck.SessionID)
	}
	if len(reservations) != 0 {
		res := reservations[0]
		if b.machineLiveCountLocked(child.MachineID) >= res.MachineCap {
			return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
		}
		if _, exists := b.launches[res.OperationID]; exists {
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
	}
	b.nodes[ck] = child
	return child, nil
}

func (b *sessionTreeBook) SessionTreeGet(_ context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, ok := b.nodes[sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)}]
	if !ok {
		return nil, nil
	}
	cp := n
	return &cp, nil
}

func (b *sessionTreeBook) SessionTreeListByRoot(_ context.Context, rootMachine, rootSession string) ([]proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listByRootLocked(strings.TrimSpace(rootMachine), strings.TrimSpace(rootSession)), nil
}

func (b *sessionTreeBook) SessionTreeListRoots(_ context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.SessionTreeNode
	for _, n := range b.nodes {
		if n.Depth == 0 && sessiontree.KeyOf(n) != b.projectRoot {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeListByTodo(_ context.Context, todoID string) ([]proto.SessionTreeNode, error) {
	tid := strings.TrimSpace(todoID)
	if tid == "" {
		return nil, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.SessionTreeNode
	for _, n := range b.nodes {
		if n.TodoID == tid {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out, nil
}

func (b *sessionTreeBook) SessionTreeUpdateState(_ context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	if !req.State.Valid() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", sessiontree.ErrInvalidState, req.State)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	n, ok := b.nodes[k]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	if (k == b.projectRoot || sessiontree.IsProjectSessionID(sid)) && req.State.Terminal() {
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
	b.nodes[k] = n
	return n, nil
}

func (b *sessionTreeBook) SessionTreeUpdateConfig(_ context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	n, ok := b.nodes[k]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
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
	b.nodes[k] = n
	return n, nil
}

func (b *sessionTreeBook) SessionTreeReparent(_ context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	key, parent, err := sessiontree.ReparentKeys(req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reparentLocked(key, parent)
}

func (b *sessionTreeBook) reparentLocked(key, parentKey sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	cur, ok := b.nodes[key]
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	var parent *proto.SessionTreeNode
	if parentKey.SessionID != "" {
		p, ok := b.nodes[parentKey]
		if !ok {
			return proto.SessionTreeNode{}, sessiontree.ErrParentNotFound
		}
		if b.pendingHandoverEndpointLocked(p) {
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
		parent = &p
	}
	if cur.ParentMachineID == parentKey.MachineID && cur.ParentSessionID == parentKey.SessionID {
		return cur, nil
	}
	updated, err := sessiontree.ReparentSubtree(b.listByRootLocked(cur.RootMachineID, cur.RootSessionID), key, parent, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.clearReparentedReferencesLocked(key, cur)
	for _, n := range updated {
		if b.pendingHandoverEndpointLocked(n) {
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
	}
	for _, n := range updated {
		b.nodes[sessiontree.KeyOf(n)] = n
	}
	return b.nodes[key], nil
}

func (b *sessionTreeBook) SessionTreeCancelSubtree(_ context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	if key == b.projectRoot || sessiontree.IsProjectSessionID(sid) {
		return proto.SessionTreeCancelResult{}, sessiontree.ErrInvalidState
	}
	target, ok := b.nodes[key]
	if !ok {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	treeNodes := b.listByRootLocked(target.RootMachineID, target.RootSessionID)
	keys, err := sessiontree.CollectSubtreeKeys(treeNodes, sessiontree.NodeKey{MachineID: mid, SessionID: sid})
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	now := time.Now().UTC()
	var res proto.SessionTreeCancelResult
	for _, k := range keys {
		n := b.nodes[k]
		if n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && n.Workspace.Path != "" {
			res.PreservedWorktrees = append(res.PreservedWorktrees, n.Workspace)
		}
		if n.Observed || n.State.Terminal() {
			continue
		}
		n.State = proto.SessionTreeStateCanceled
		n.UpdatedAt = now
		b.nodes[k] = n
		res.Canceled = append(res.Canceled, n.EntityRef())
	}
	return res, nil
}

func (b *sessionTreeBook) SessionTreeListAll(_ context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]proto.SessionTreeNode, 0, len(b.nodes))
	for _, n := range b.nodes {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreePatchRuntime(_ context.Context, patch proto.SessionTreeRuntimePatch, expected time.Time, events ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(patch.Machine)
	sid := strings.TrimSpace(patch.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := sessiontree.NodeKey{MachineID: mid, SessionID: sid}
	cur, ok := b.nodes[k]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	if patch.ExpectedParent != "" && cur.ParentEntityRef() != patch.ExpectedParent {
		return proto.SessionTreeNode{}, sessiontree.ErrParentChanged
	}
	if err := sessiontree.CheckRuntimeVersion(cur, expected); err != nil {
		return proto.SessionTreeNode{}, err
	}
	next, err := sessiontree.ApplyRuntimePatch(cur, patch, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.moveBriefLocked(cur, next.ResumeHandle)
	b.nodes[k] = next
	b.events = append(b.events, events...)
	return next, nil
}

func (b *sessionTreeBook) SessionTreeContinueNode(_ context.Context, machine, oldSession string, expected time.Time, reservation assistantwire.SessionTreeLaunchReservation, machineAliases ...string) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(machine)
	oldSID := strings.TrimSpace(oldSession)
	newSID := reservation.Target.String()
	if mid == "" || oldSID == "" || newSID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id, old session_id, and new session_id are required", sessiontree.ErrInvalidRef)
	}
	if oldSID == newSID {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: continuation session_id must differ from predecessor", sessiontree.ErrDuplicateNode)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureLocked()
	oldKey := sessiontree.NodeKey{MachineID: mid, SessionID: oldSID}
	cur, ok := b.nodes[oldKey]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, oldSID)
	}
	if err := sessiontree.CheckContinuation(cur, expected); err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, op := range b.launches {
		if op.MachineID.String() == mid && op.SessionID.String() == oldSID &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
	}
	if cur.Depth > 0 && b.machineLiveCountLocked(mid) >= reservation.MachineCap {
		return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
	}
	if err := sessiontree.CheckResumeBudget(b.listByRootLocked(cur.RootMachineID, cur.RootSessionID), cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	newKey := sessiontree.NodeKey{MachineID: mid, SessionID: newSID}
	if _, exists := b.nodes[newKey]; exists {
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
	b.nodes[oldKey] = cur
	b.nodes[newKey] = next
	if b.referenceAllowlist != nil {
		if list, ok := b.referenceAllowlist[oldKey]; ok {
			b.referenceAllowlist[newKey] = slices.Clone(list)
		}
		if cur.ParentSessionID != "" {
			for sibling, targets := range b.referenceAllowlist {
				row := b.nodes[sibling]
				if row.ParentMachineID == cur.ParentMachineID && row.ParentSessionID == cur.ParentSessionID {
					for i, target := range targets {
						if target == oldKey {
							targets[i] = newKey
						}
					}
					b.referenceAllowlist[sibling] = targets
				}
			}
		}
	}
	if b.userReferences != nil {
		machines := append([]string{mid, sessiontree.RuntimeMachine(cur)}, machineAliases...)
		slices.Sort(machines)
		machines = slices.DeleteFunc(slices.Compact(machines), func(m string) bool { return m == "" })
		sessions := []string{oldSID, cur.ResumeHandle}
		slices.Sort(sessions)
		sessions = slices.DeleteFunc(slices.Compact(sessions), func(sid string) bool { return sid == "" })
		for _, m := range machines {
			for _, sid := range sessions {
				for _, target := range b.userReferences[sessiontree.NodeKey{MachineID: m, SessionID: sid}] {
					if !slices.Contains(b.userReferences[newKey], target) {
						b.userReferences[newKey] = append(b.userReferences[newKey], target)
					}
				}
			}
		}
	}
	if b.launches == nil {
		b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
		b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
	}
	b.launches[reservation.OperationID] = assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(mid), SessionID: wireids.SessionID(newSID), Target: wireids.SessionID(newSID), Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: now,
	}
	b.launchBriefs[reservation.OperationID] = reservation.Brief

	return next, nil
}

func (c *Component) sessionTreeStore() Store {
	if st, ok := c.host.Store().(Store); ok && st != nil {
		return st
	}
	return &c.book
}

func (c *Component) broadcastSessionTreeChanged(ctx context.Context) {
	c.host.BroadcastSessionTreeChanged(ctx)
}

func (c *Component) sessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	if req.CreateTodo && strings.TrimSpace(req.TodoID) == "" {
		tid, err := c.host.CreateTodoForNode(ctx, req.Title, req.Description, req.SessionID)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		req.TodoID = tid
	}
	node, err := c.sessionTreeStore().SessionTreeUpsertRoot(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.TodoID != "" {
		c.host.BindNodeTodo(ctx, node)
	}
	c.broadcastSessionTreeChanged(ctx)
	return node, nil
}

func (c *Component) spawnSessionTreeChild(ctx context.Context, req proto.SessionTreeSpawnRequest, operationID assistantwire.SessionTreeOperationID) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	target := newStartSessionID()
	req.SessionID = cmp.Or(strings.TrimSpace(req.SessionID), target)
	req.ParentMachineID = strings.TrimSpace(req.ParentMachineID)
	req.ParentSessionID = strings.TrimSpace(req.ParentSessionID)
	parentMachine := c.host.ReferenceMachine(req.ParentMachineID)
	req.MachineID = cmp.Or(c.host.ReferenceMachine(req.MachineID), parentMachine)
	req.DefaultPool = cmp.Or(strings.TrimSpace(req.DefaultPool), strings.TrimSpace(req.Pool))

	if key := strings.TrimSpace(req.IdempotencyKey); operationID == "" && key != "" {
		operationID = sessionTreeOperationID("web-spawn", req.ParentMachineID, req.ParentSessionID, key)
		// Unlaunched structural children also need a stable identity across retries.
		if req.SessionID == target {
			req.SessionID = sessionTreeSpawnID(operationID)
			target = req.SessionID
		}
	}
	if operationID == "" {
		operationID = sessionTreeOperationID(req.ParentMachineID, req.ParentSessionID, req.MachineID, req.SessionID)
	}
	if old, found, err := c.sessionTreeLaunchResult(ctx, operationID); found || err != nil {
		return old, err
	}

	// Pre-validate against the current root tree before performing any side-effecting worktree, launch, or todo creation.
	parent, err := st.SessionTreeGet(ctx, req.ParentMachineID, req.ParentSessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if parent == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrParentNotFound, req.ParentMachineID, req.ParentSessionID)
	}
	treeNodes, err := st.SessionTreeListByRoot(ctx, parent.RootMachineID, parent.RootSessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	planned, err := sessiontree.ValidateSpawn(treeNodes, req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	// Resolve effective execution pool (node -> parent -> ancestors -> Project Master directory route)
	// before worktree and launch so target machine matches.
	effectivePool := sessiontree.ResolveEffectivePool(treeNodes, sessiontree.NodeKey{
		MachineID: parent.MachineID,
		SessionID: parent.SessionID,
	}, planned.DefaultPool)
	if effectivePool == "" {
		effectivePool = c.host.RoutedPoolForWork(ctx, planned.MachineID, cmp.Or(planned.Workspace.BaseCWD, planned.Workspace.Path), "")
	}
	var poolRes *proto.ExecutionPoolResolveResult
	if effectivePool != "" && (c.host.HasHub() || c.host.HasStoreFn()) {
		if _, found := c.host.LookupEffectivePool(ctx, effectivePool); found {
			resolveReq := proto.ExecutionPoolResolveRequest{
				Pool:          effectivePool,
				Project:       cmp.Or(planned.Workspace.BaseCWD, planned.Workspace.Path),
				StickyMachine: planned.MachineID,
			}
			if req.MachineID != parentMachine {
				resolveReq.AllowedMachines = []string{req.MachineID}
			}
			res, err := c.host.ResolveExecutionPool(ctx, resolveReq, c.host.Lang(ctx))
			if err != nil {
				return proto.SessionTreeNode{}, fmt.Errorf("resolve execution pool %q: %w", effectivePool, err)
			}
			if res.Kind == proto.ExecutionPoolNode {
				if res.Saturated {
					return proto.SessionTreeNode{}, fmt.Errorf("%w: execution pool %q is saturated (%d/%d active)",
						sessiontree.ErrConcurrencyExceeded, effectivePool, res.ActiveTasks, res.MaxConcurrentTasks)
				}
				if res.Verdict.Level == proto.CombinationBlocked || res.Machine == "" {
					return proto.SessionTreeNode{}, fmt.Errorf("execution pool %q has no runnable machine/candidate (reason: %s)", effectivePool, cmp.Or(res.Reason, "blocked"))
				}
				planned.MachineID = res.Machine
				req.MachineID = res.Machine
				poolRes = &res
			}
		}
	}

	var child proto.SessionTreeNode
	m, reachable := c.sessionTreeDevice(ctx, planned.MachineID)
	launch := reachable && m.Reachable && cmp.Or(planned.Workspace.Path, planned.Workspace.BaseCWD) != ""
	if !launch && req.LaunchRequired {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s or its workspace is unavailable for spawn", planned.MachineID)
	}
	if planned.Policy.AllowWrite && launch {
		// The incoming path names a repository to branch from, never a prepared checkout.
		req.Workspace.BaseCWD = cmp.Or(planned.Workspace.BaseCWD, planned.Workspace.Path)
		req.Workspace.Path = ""
	}
	if !launch {
		existing, err := st.SessionTreeGet(ctx, planned.MachineID, req.SessionID)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if existing != nil && existing.ParentMachineID == req.ParentMachineID && existing.ParentSessionID == req.ParentSessionID {
			return *existing, nil
		}
	}
	if req.CreateTodo && strings.TrimSpace(req.TodoID) == "" {
		tid, err := c.host.CreateTodoForNode(ctx, req.Title, req.Description, req.SessionID)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		req.TodoID = tid
	}
	if !launch {
		child, err = st.SessionTreeSpawnChild(ctx, req)
	} else {
		child, err = c.reserveAndLaunchSessionTreeChild(ctx, req, poolRes, m, operationID, target)
	}
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	// Record durable parent link in the fleet subagent index so fleet_fold keeps session lists consistent.
	c.host.SyncFoldLink(child)

	if child.TodoID != "" {
		c.host.BindNodeTodo(ctx, child)
	}
	c.recordSessionTreeEvent(ctx, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventSpawned,
		RootRef:   child.RootEntityRef(),
		ParentRef: child.ParentEntityRef(),
		NodeRef:   child.EntityRef(),
		Text:      cmp.Or(child.Title, child.SessionID),
		CreatedAt: time.Now().UTC(),
	})
	c.broadcastSessionTreeChanged(ctx)

	return child, nil
}

// liveFleetSessions snapshots all non-assistant live sessions across connected machines.
func (c *Component) liveFleetSessions() []proto.Session {
	return c.treeFleetSessions(false)
}

func (c *Component) treeFleetSessions(includeAssistant bool) []proto.Session {
	var out []proto.Session
	seen := map[sessiontree.NodeKey]bool{}
	add := func(machine string, list []proto.Session) {
		for _, item := range list {
			if item.IsDeleted() || item.Assistant && !includeAssistant || item.SessionID == "" {
				continue
			}
			if item.MachineID == "" {
				item.MachineID = machine
			}
			k := sessiontree.NodeKey{MachineID: item.MachineID, SessionID: item.SessionID}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, item)
		}
	}
	for _, mid := range c.host.FleetMachineIDs() {
		add(mid, c.host.DecoratedSessions(mid))
	}
	if len(out) == 0 {
		for machine, list := range c.host.FleetShownSessions() {
			add(machine, list)
		}
	}
	return out
}

func (c *Component) sessionTreeGet(ctx context.Context, machine, session string) (proto.SessionTreeView, error) {
	st := c.sessionTreeStore()
	targetKey := sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)}
	root, err := c.host.ProjectTreeRoot(ctx)
	if err != nil {
		return proto.SessionTreeView{}, err
	}
	if targetKey == root && root.SessionID != "" {
		return proto.SessionTreeView{}, sessiontree.ErrNodeNotFound
	}
	node, err := c.findSessionTreeNode(ctx, targetKey.MachineID, targetKey.SessionID)
	if err != nil {
		return proto.SessionTreeView{}, err
	}
	var persisted []proto.SessionTreeNode
	if node != nil {
		if sessiontree.KeyOf(*node) == root {
			return proto.SessionTreeView{}, sessiontree.ErrNodeNotFound
		}
		persisted, err = st.SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID)
		if err != nil {
			return proto.SessionTreeView{}, err
		}
	}
	live := c.liveFleetSessions()
	memberships := c.host.SessionTreeProjects(ctx, persisted, live)
	persisted, live = c.host.SessionTreeVisibleInputs(ctx, persisted, live)
	view, err := sessiontree.ProjectSubtree(persisted, live, targetKey, memberships)
	view.Ancestors = c.host.SessionTreeVisibleAncestors(view.Ancestors, root)
	return view, err
}

func (c *Component) sessionTreeProject(ctx context.Context, opts proto.SessionTreeQuery) (proto.SessionTreeListResponse, error) {
	st := c.sessionTreeStore()
	rootLimit := opts.Limit
	if rootLimit <= 0 || rootLimit > 200 {
		rootLimit = 200
	}
	root, err := c.host.ProjectTreeRoot(ctx)
	if err != nil {
		return proto.SessionTreeListResponse{}, err
	}
	roots, err := st.SessionTreeListRoots(ctx, rootLimit)
	if err != nil {
		return proto.SessionTreeListResponse{}, err
	}
	var persisted []proto.SessionTreeNode
	if root.SessionID != "" {
		// Load Main's children even when its timestamp is outside the ordinary
		// root window. The invisible parent never takes an ordinary root slot.
		persisted, err = st.SessionTreeListByRoot(ctx, root.MachineID, root.SessionID)
		if err != nil {
			return proto.SessionTreeListResponse{}, err
		}
	}
	for _, r := range roots {
		nodes, err := st.SessionTreeListByRoot(ctx, r.RootMachineID, r.RootSessionID)
		if err != nil {
			return proto.SessionTreeListResponse{}, err
		}
		persisted = append(persisted, nodes...)
	}
	live := c.liveFleetSessions()
	memberships := c.host.SessionTreeProjects(ctx, persisted, live)
	persisted, live = c.host.SessionTreeVisibleInputs(ctx, persisted, live)
	return sessiontree.ProjectForestWithHiddenRoot(persisted, live, opts, root, memberships), nil
}

func (c *Component) sessionTreeListRoots(ctx context.Context, limit int) ([]proto.SessionTreeView, error) {
	res, err := c.sessionTreeProject(ctx, proto.SessionTreeQuery{
		Scope: sessiontree.ScopeTrees,
		Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return res.Trees, nil
}

func (c *Component) sessionTreeListByTodoProjected(ctx context.Context, todoID string) (proto.SessionTreeTodoResponse, error) {
	st := c.sessionTreeStore()
	root, err := c.host.ProjectTreeRoot(ctx)
	if err != nil {
		return proto.SessionTreeTodoResponse{}, err
	}
	bound, err := st.SessionTreeListByTodo(ctx, todoID)
	if err != nil {
		return proto.SessionTreeTodoResponse{}, err
	}
	seenRoot := make(map[sessiontree.NodeKey]bool, len(bound))
	var persisted []proto.SessionTreeNode
	for _, n := range bound {
		rk := sessiontree.NodeKey{MachineID: n.RootMachineID, SessionID: n.RootSessionID}
		if seenRoot[rk] {
			continue
		}
		seenRoot[rk] = true
		nodes, err := st.SessionTreeListByRoot(ctx, rk.MachineID, rk.SessionID)
		if err != nil {
			return proto.SessionTreeTodoResponse{}, err
		}
		persisted = append(persisted, nodes...)
	}
	live := c.liveFleetSessions()
	memberships := c.host.SessionTreeProjects(ctx, persisted, live)
	persisted, live = c.host.SessionTreeVisibleInputs(ctx, persisted, live)
	res := sessiontree.ProjectTodoMatches(persisted, live, todoID, memberships)
	if root.SessionID != "" {
		res.Nodes = slices.DeleteFunc(res.Nodes, func(n proto.SessionTreeNode) bool { return sessiontree.KeyOf(n) == root })
		res.Matches = slices.DeleteFunc(res.Matches, func(m proto.SessionTreeTodoMatch) bool { return sessiontree.KeyOf(m.Node) == root })
		for i := range res.Matches {
			m := &res.Matches[i]
			m.Ancestors = c.host.SessionTreeVisibleAncestors(m.Ancestors, root)
			m.Root = m.Ancestors[0]
		}
	}
	return res, nil
}

func (c *Component) sessionTreeUpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	c.rt.lifecycle.Lock()
	node, err := c.sessionTreeStore().SessionTreeUpdateState(ctx, req)
	c.rt.lifecycle.Unlock()
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.TodoID != "" {
		c.host.SyncTodoFromNodeState(ctx, node)
	}
	c.broadcastSessionTreeChanged(ctx)
	return node, nil
}

func (c *Component) sessionTreeRequestNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	if machine == "" || session == "" {
		return nil, sessiontree.ErrInvalidRef
	}
	node, err := c.host.ProjectSessionNode(ctx, machine, session)
	if err != nil || node == nil {
		return nil, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	return node, nil
}

func (c *Component) sessionTreeUpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	existing, err := c.sessionTreeRequestNode(ctx, req.MachineID, req.SessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	req.MachineID, req.SessionID = existing.MachineID, existing.SessionID
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	st := c.sessionTreeStore()
	prevTodoID := existing.TodoID
	node, err := st.SessionTreeUpdateConfig(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if req.TodoID != nil && prevTodoID != node.TodoID {
		if prevTodoID != "" {
			c.host.UnbindNodeTodo(ctx, prevTodoID, node.MachineID, node.SessionID)
		}
		if node.TodoID != "" {
			c.host.BindNodeTodo(ctx, node)
		}
	}
	c.broadcastSessionTreeChanged(ctx)
	return node, nil
}

func (c *Component) syncSessionTreeFromTodoDone(ctx context.Context, todoID string, done bool) {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	st := c.sessionTreeStore()
	nodes, err := st.SessionTreeListByTodo(ctx, todoID)
	if err != nil || len(nodes) == 0 {
		return
	}
	changed := false
	for _, n := range nodes {
		if done && !n.State.Terminal() {
			summary := "Completed with bound Todo"
			if _, err := st.SessionTreeUpdateState(ctx, proto.SessionTreeStateRequest{
				MachineID:       n.MachineID,
				SessionID:       n.SessionID,
				State:           proto.SessionTreeStateCompleted,
				ArtifactSummary: &summary,
			}); err == nil {
				changed = true
			}
		} else if !done && n.State == proto.SessionTreeStateCompleted {
			if _, err := st.SessionTreeUpdateState(ctx, proto.SessionTreeStateRequest{
				MachineID: n.MachineID,
				SessionID: n.SessionID,
				State:     proto.SessionTreeStateActive,
			}); err == nil {
				changed = true
			}
		}
	}
	if changed {
		c.broadcastSessionTreeChanged(ctx)
	}
}

func (c *Component) sessionTreeReparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	node, err := c.reparentSessionTree(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	c.host.SyncFoldLink(node)
	c.host.RecheckRoutedQuestions(ctx, time.Now())
	c.broadcastSessionTreeChanged(ctx)
	return node, nil
}

func (c *Component) reparentSessionTree(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	store := c.sessionTreeStore()
	key, parent, err := sessiontree.ReparentKeys(req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, k := range []*sessiontree.NodeKey{&key, &parent} {
		if k.SessionID == "" {
			continue
		}
		node, err := c.host.ProjectSessionNode(ctx, k.MachineID, k.SessionID)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if node != nil {
			*k = sessiontree.KeyOf(*node)
		}
	}
	if store != &c.book {
		req.MachineID, req.SessionID = key.MachineID, key.SessionID
		req.NewParentMachineID, req.NewParentSessionID = parent.MachineID, parent.SessionID
		return store.SessionTreeReparent(ctx, req)
	}
	return c.host.ReparentFiling(key, parent)
}

func (c *Component) sessionTreeCancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	res, err := c.sessionTreeStore().SessionTreeCancelSubtree(ctx, req)
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	c.broadcastSessionTreeChanged(ctx)
	return res, nil
}

func sessionTreeHTTPStatus(err error) int {
	switch {
	case errors.Is(err, sessiontree.ErrNodeNotFound), errors.Is(err, sessiontree.ErrParentNotFound):
		return http.StatusNotFound
	case errors.Is(err, db.ErrProjectConflict), errors.Is(err, sessiontree.ErrDuplicateNode), errors.Is(err, sessiontree.ErrParentTerminal),
		errors.Is(err, sessiontree.ErrConcurrencyExceeded), errors.Is(err, sessiontree.ErrMachineLiveCapExceeded),
		errors.Is(err, sessiontree.ErrCycleDetected), errors.Is(err, sessiontree.ErrInvalidState):
		return http.StatusConflict
	case errors.Is(err, sessiontree.ErrPolicyEscalation), errors.Is(err, sessiontree.ErrMaxDepthExceeded),
		errors.Is(err, sessiontree.ErrWorkspaceViolation), errors.Is(err, sessiontree.ErrAutoCommitForbidden):
		return http.StatusForbidden
	case errors.Is(err, sessiontree.ErrInvalidRef), errors.Is(err, sessiontree.ErrInvalidKind),
		errors.Is(err, sessiontree.ErrInvalidState), errors.Is(err, sessiontree.ErrInvalidDirectory):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func (c *Component) registerSessionTreeRoutes(k seam.Kernel) {
	c.registerSessionReferenceRoutes(k)
	k.Route(seam.NewRoute("GET /api/v1/sessions/tree", func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			r = r.WithContext(c.host.WithHideSessionTreeProjects(r.Context()))
		}
		q := r.URL.Query()
		mid := strings.TrimSpace(q.Get("machine_id"))
		sid := strings.TrimSpace(q.Get("session_id"))
		if mid != "" || sid != "" {
			if mid == "" || sid == "" {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("%w: both machine_id and session_id are required", sessiontree.ErrInvalidRef))
				return
			}
			view, err := c.sessionTreeGet(r.Context(), mid, sid)
			if err != nil {
				apierr.Write(w, sessionTreeHTTPStatus(err), err)
				return
			}
			apierr.WriteJSON(w, view)
			return
		}
		if tid := strings.TrimSpace(q.Get("todo_id")); tid != "" {
			res, err := c.sessionTreeListByTodoProjected(r.Context(), tid)
			if err != nil {
				apierr.Write(w, sessionTreeHTTPStatus(err), err)
				return
			}
			apierr.WriteJSON(w, res)
			return
		}
		scope := strings.ToLower(strings.TrimSpace(q.Get("scope")))
		if scope != "" && scope != sessiontree.ScopeTrees && scope != sessiontree.ScopeLive && scope != sessiontree.ScopeAll {
			apierr.Write(w, http.StatusBadRequest, errors.New("scope must be trees, live, or all"))
			return
		}
		limit := 50
		if scope == sessiontree.ScopeLive || scope == sessiontree.ScopeAll {
			limit = 500
		}
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
				return
			}
			if n > 500 {
				n = 500
			}
			limit = n
		}
		forest, err := c.sessionTreeProject(r.Context(), proto.SessionTreeQuery{
			Scope:          scope,
			View:           strings.TrimSpace(q.Get("view")),
			Machine:        strings.TrimSpace(q.Get("machine")),
			Query:          strings.TrimSpace(q.Get("q")),
			HasDirectories: strings.TrimSpace(q.Get("has_directories")) == "1",
			Limit:          limit,
		})
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, forest)
	}))

	k.Route(seam.NewRoute("PUT /api/v1/sessions/tree/config", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeConfigRequest
		if err := decodeBody(w, r, &req, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := c.sessionTreeUpdateConfig(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/reparent", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeReparentRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := c.sessionTreeReparent(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/roots", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeRootRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := c.sessionTreeUpsertRoot(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/spawn", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeSpawnRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		child, err := c.spawnSessionTreeChild(r.Context(), req, "")
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": child})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/state", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeStateRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := c.sessionTreeUpdateState(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeCancelRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		res, err := c.sessionTreeCancelSubtree(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, res)
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/resume", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeResumeRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		existing, err := c.sessionTreeRequestNode(r.Context(), req.Machine, req.Session)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		if sessiontree.IsProjectSessionID(existing.SessionID) && !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		node, err := c.resumeSessionTreeNode(r.Context(), sessiontree.KeyOf(*existing))
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/handover", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeHandoverRequest
		if err := decodeBody(w, r, &req, 1<<17); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := c.completeSessionTreeHandover(r.Context(), req, time.Time{})
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))

	k.Route(seam.NewRoute("GET /api/v1/sessions/tree/events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		parentRef := proto.EntityRef(strings.TrimSpace(q.Get("parent_ref")))
		nodeRef := proto.EntityRef(strings.TrimSpace(q.Get("node_ref")))
		var page assistantwire.SessionTreeEventPage
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
				return
			}
			page.Limit = v
		}
		if raw := strings.TrimSpace(q.Get("after_id")); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("after_id must be a non-negative integer"))
				return
			}
			page.AfterID = v
		}
		events, nextAfterID, hasMore, err := c.sessionTreeStore().SessionTreeReadEvents(r.Context(), parentRef, nodeRef, page)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if events == nil {
			events = []proto.SessionTreeEvent{}
		}
		resp := map[string]any{"events": events, "has_more": hasMore}
		if nextAfterID > 0 {
			resp["next_after_id"] = nextAfterID
		}
		apierr.WriteJSON(w, resp)
	}))

	k.Route(seam.NewRoute("GET /api/v1/sessions/tree/settings", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, c.sessionTreeRuntimeConfig(r.Context()))
	}))

	k.Route(seam.NewRoute("PUT /api/v1/sessions/tree/settings", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeRuntimeConfig
		if err := decodeBody(w, r, &req, 1<<15); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		cfg, err := c.updateSessionTreeRuntimeConfig(r.Context(), req)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, cfg)
	}))
}
