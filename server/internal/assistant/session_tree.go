package assistant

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
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type sessionTreeStore interface {
	SessionTreeUpsertRoot(context.Context, proto.SessionTreeRootRequest) (proto.SessionTreeNode, error)
	SessionTreeSpawnChild(context.Context, proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error)
	SessionTreeGet(context.Context, string, string) (*proto.SessionTreeNode, error)
	SessionTreeListByRoot(context.Context, string, string) ([]proto.SessionTreeNode, error)
	SessionTreeListRoots(context.Context, int) ([]proto.SessionTreeNode, error)
	SessionTreeUpdateState(context.Context, proto.SessionTreeStateRequest) (proto.SessionTreeNode, error)
	SessionTreeCancelSubtree(context.Context, proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error)
}

// sessionTreeBook holds the in-memory fallback store used when the service runs without Postgres
// (unit tests and lightweight headless instances).
type sessionTreeBook struct {
	mu    sync.Mutex
	nodes map[sessiontree.NodeKey]proto.SessionTreeNode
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

func (b *sessionTreeBook) SessionTreeUpsertRoot(_ context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	node, err := sessiontree.ValidateRoot(req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureLocked()
	k := sessiontree.KeyOf(node)
	if prev, ok := b.nodes[k]; ok {
		if prev.Depth != 0 {
			return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s already exists at depth %d",
				sessiontree.ErrDuplicateNode, node.MachineID, node.SessionID, prev.Depth)
		}
		node.State = prev.State
		node.ArtifactSummary = prev.ArtifactSummary
		node.CreatedAt = prev.CreatedAt
	}
	b.nodes[k] = node
	return node, nil
}

func (b *sessionTreeBook) SessionTreeSpawnChild(_ context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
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
		if n.Depth == 0 {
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
	n.State = req.State
	if req.Dirty != nil {
		n.Workspace.Dirty = *req.Dirty
	}
	if req.ArtifactSummary != nil {
		n.ArtifactSummary = strings.TrimSpace(*req.ArtifactSummary)
	}
	if req.ProjectID != nil {
		n.ProjectID = strings.TrimSpace(*req.ProjectID)
	}
	n.UpdatedAt = time.Now().UTC()
	b.nodes[k] = n
	return n, nil
}

func (b *sessionTreeBook) unlinkProject(projectID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UTC()
	for k, n := range b.nodes {
		if n.ProjectID == projectID {
			n.ProjectID = ""
			n.UpdatedAt = now
			b.nodes[k] = n
		}
	}
}

func (b *sessionTreeBook) SessionTreeCancelSubtree(_ context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	target, ok := b.nodes[sessiontree.NodeKey{MachineID: mid, SessionID: sid}]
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
		if n.State.Terminal() {
			continue
		}
		n.State = proto.SessionTreeStateCanceled
		n.UpdatedAt = now
		b.nodes[k] = n
		res.Canceled = append(res.Canceled, n.EntityRef())
	}
	return res, nil
}

func (s *Service) sessionTreeStore() sessionTreeStore {
	if st, ok := s.store().(sessionTreeStore); ok && st != nil {
		return st
	}
	return &s.sessionTree
}

// SessionTreeUpsertRoot registers or updates a depth-0 root Session node.
func (s *Service) SessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	return s.sessionTreeStore().SessionTreeUpsertRoot(ctx, req)
}

// SessionTreeSpawnChild enforces all capability gates before optionally allocating an isolated
// engine-managed git worktree (with auto_commit strictly disabled) and persisting the child node.
func (s *Service) SessionTreeSpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	if strings.TrimSpace(req.SessionID) == "" {
		req.SessionID = "st_" + randomHex(8)
	}
	if strings.TrimSpace(req.MachineID) == "" {
		req.MachineID = strings.TrimSpace(req.ParentMachineID)
	}

	// Pre-validate against the current root tree before performing any side-effecting worktree creation.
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

	// Only write-enabled child workers with CreateWorktree requested allocate an engine-managed worktree.
	// Read-only nodes stay on shared_ro, and created worktrees never auto-commit.
	if req.CreateWorktree && planned.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && planned.Workspace.Path == "" {
		baseCWD := planned.Workspace.BaseCWD
		if baseCWD == "" {
			return proto.SessionTreeNode{}, fmt.Errorf("%w: base_cwd is required to allocate an isolated worktree", sessiontree.ErrWorkspaceViolation)
		}
		branch := planned.Workspace.Branch
		if branch == "" {
			branch = "worker/" + planned.SessionID
		}
		wt, err := s.newWorktreeOn(ctx, planned.MachineID, baseCWD, branch, planned.Workspace.EngineKind, true)
		if err != nil {
			return proto.SessionTreeNode{}, fmt.Errorf("allocate isolated worktree: %w", err)
		}
		req.Workspace.Mode = proto.WorkspaceModeIsolatedWorktree
		req.Workspace.BaseCWD = baseCWD
		req.Workspace.Branch = cmp.Or(wt.Branch, branch)
		req.Workspace.Path = wt.Path
		req.Workspace.AutoCommit = false
	}

	child, err := st.SessionTreeSpawnChild(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	// Record durable parent link in the fleet subagent index so existing session lists stay consistent.
	s.fleet.subagentsMu.Lock()
	s.putSubagentLinkLocked(child.MachineID, child.SessionID, subagentLink{
		ParentMachine: child.ParentMachineID,
		ParentSession: child.ParentSessionID,
		Origin:        proto.SubagentOriginSpawned,
	})
	s.fleet.subagentsMu.Unlock()

	return child, nil
}

// SessionTreeGet returns the recursive SessionTreeView rooted at (machine, session).
func (s *Service) SessionTreeGet(ctx context.Context, machine, session string) (proto.SessionTreeView, error) {
	st := s.sessionTreeStore()
	node, err := st.SessionTreeGet(ctx, machine, session)
	if err != nil {
		return proto.SessionTreeView{}, err
	}
	if node == nil {
		return proto.SessionTreeView{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, machine, session)
	}
	nodes, err := st.SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID)
	if err != nil {
		return proto.SessionTreeView{}, err
	}
	return sessiontree.BuildSubtree(nodes, sessiontree.NodeKey{MachineID: node.MachineID, SessionID: node.SessionID})
}

// SessionTreeListRoots returns recent root trees with their full recursive views and rollups.
func (s *Service) SessionTreeListRoots(ctx context.Context, limit int) ([]proto.SessionTreeView, error) {
	st := s.sessionTreeStore()
	roots, err := st.SessionTreeListRoots(ctx, limit)
	if err != nil {
		return nil, err
	}
	views := make([]proto.SessionTreeView, 0, len(roots))
	for _, r := range roots {
		nodes, err := st.SessionTreeListByRoot(ctx, r.RootMachineID, r.RootSessionID)
		if err != nil {
			return nil, err
		}
		v, err := sessiontree.BuildSubtree(nodes, sessiontree.KeyOf(r))
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// SessionTreeUpdateState updates a node's state, worktree dirty flag, and artifact summary.
func (s *Service) SessionTreeUpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	return s.sessionTreeStore().SessionTreeUpdateState(ctx, req)
}

// SessionTreeCancelSubtree cancels target and all active descendants while preserving uncommitted worktrees.
func (s *Service) SessionTreeCancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	return s.sessionTreeStore().SessionTreeCancelSubtree(ctx, req)
}

func sessionTreeHTTPStatus(err error) int {
	switch {
	case errors.Is(err, sessiontree.ErrNodeNotFound), errors.Is(err, sessiontree.ErrParentNotFound):
		return http.StatusNotFound
	case errors.Is(err, sessiontree.ErrDuplicateNode), errors.Is(err, sessiontree.ErrParentTerminal),
		errors.Is(err, sessiontree.ErrConcurrencyExceeded):
		return http.StatusConflict
	case errors.Is(err, sessiontree.ErrPolicyEscalation), errors.Is(err, sessiontree.ErrMaxDepthExceeded),
		errors.Is(err, sessiontree.ErrWorkspaceViolation), errors.Is(err, sessiontree.ErrAutoCommitForbidden):
		return http.StatusForbidden
	case errors.Is(err, sessiontree.ErrInvalidRef), errors.Is(err, sessiontree.ErrInvalidKind),
		errors.Is(err, sessiontree.ErrInvalidState):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func (s *Service) sessionTreeRoutes() {
	s.handle("GET /api/v1/sessions/tree", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mid := strings.TrimSpace(q.Get("machine_id"))
		sid := strings.TrimSpace(q.Get("session_id"))
		if mid != "" || sid != "" {
			if mid == "" || sid == "" {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("%w: both machine_id and session_id are required", sessiontree.ErrInvalidRef))
				return
			}
			view, err := s.SessionTreeGet(r.Context(), mid, sid)
			if err != nil {
				apierr.Write(w, sessionTreeHTTPStatus(err), err)
				return
			}
			apierr.WriteJSON(w, view)
			return
		}
		limit := 50
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
				return
			}
			limit = n
		}
		trees, err := s.SessionTreeListRoots(r.Context(), limit)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		if filterProject := strings.TrimSpace(q.Get("project_id")); filterProject != "" {
			filtered := make([]proto.SessionTreeView, 0, len(trees))
			for _, tree := range trees {
				if filterProject == "_none" {
					if tree.Node.ProjectID == "" {
						filtered = append(filtered, tree)
					}
				} else if tree.Node.ProjectID == filterProject {
					filtered = append(filtered, tree)
				}
			}
			trees = filtered
		}
		apierr.WriteJSON(w, map[string]any{"trees": trees})
	})

	s.handle("POST /api/v1/sessions/tree/roots", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeRootRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := s.SessionTreeUpsertRoot(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	})

	s.handle("POST /api/v1/sessions/tree/spawn", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeSpawnRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		child, err := s.SessionTreeSpawnChild(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": child})
	})

	s.handle("POST /api/v1/sessions/tree/state", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeStateRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		node, err := s.SessionTreeUpdateState(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	})

	s.handle("POST /api/v1/sessions/tree/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeCancelRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		res, err := s.SessionTreeCancelSubtree(r.Context(), req)
		if err != nil {
			apierr.Write(w, sessionTreeHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, res)
	})
}
