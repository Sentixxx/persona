package hierarchy

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	upReportProgress = "progress"
	upReportQuestion = "question"
	upReportBlocked  = "blocked"
	upReportDone     = "done"
)

type decodedProjectBadge struct {
	proto.SessionTreeProject
	RoutedReport    bool `json:"routed_report,omitempty"`
	HasReportTarget bool `json:"has_report_target,omitempty"`
}

// Graph returns the shared L0 node graph port wired into the component.
func (c *Component) Graph() nodegraph.Port { return c.book.nodeGraph() }

// Store returns the active session tree store (Postgres when available, otherwise the in-memory fallback book).
func (c *Component) Store() Store {
	if st, ok := c.host.Store().(Store); ok && st != nil {
		return st
	}
	return &c.book
}

// WithLifecycle executes fn while holding the session tree lifecycle mutex.
func (c *Component) WithLifecycle(fn func() error) error {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	return fn()
}

// TryWithLifecycle acquires the lifecycle mutex if uncontended and runs fn.
func (c *Component) TryWithLifecycle(fn func()) bool {
	if !c.lifecycle.TryLock() {
		return false
	}
	defer c.lifecycle.Unlock()
	fn()
	return true
}

// BroadcastChanged emits a session_tree_changed event through the host.
func (c *Component) BroadcastChanged(ctx context.Context) {
	c.host.BroadcastSessionTreeChanged(ctx)
}

// RuntimeConfig returns the effective session-tree runtime thresholds.
func (c *Component) RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	c.mu.Lock()
	override := c.configOverride
	c.mu.Unlock()
	if override != nil {
		return sessiontree.NormalizeRuntimeConfig(*override)
	}
	if !c.host.HasRuntime() && c.host.Store() == nil {
		return sessiontree.DefaultRuntimeConfig()
	}
	cfg := c.host.SessionTreeRuntimeSetting(ctx)
	if cfg == nil {
		return sessiontree.DefaultRuntimeConfig()
	}
	return sessiontree.NormalizeRuntimeConfig(*cfg)
}

// UpdateRuntimeConfig persists updated session-tree runtime thresholds.
func (c *Component) UpdateRuntimeConfig(ctx context.Context, next proto.SessionTreeRuntimeConfig) (proto.SessionTreeRuntimeConfig, error) {
	norm := sessiontree.NormalizeRuntimeConfig(next)
	if !c.host.HasRuntime() && c.host.Store() == nil {
		c.mu.Lock()
		cp := norm
		c.configOverride = &cp
		c.mu.Unlock()
		return norm, nil
	}
	if err := c.host.SaveSessionTreeRuntimeSetting(ctx, norm); err != nil {
		return proto.SessionTreeRuntimeConfig{}, err
	}
	return norm, nil
}

// UpsertRoot registers or updates a depth-0 root Session node, optionally creating or binding a Todo.
func (c *Component) UpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	if req.CreateTodo && strings.TrimSpace(req.TodoID) == "" {
		tid, err := c.host.CreateTodoForNode(ctx, req.Title, req.Description, req.SessionID)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		req.TodoID = tid
	}
	node, err := c.Store().SessionTreeUpsertRoot(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.TodoID != "" {
		c.host.BindNodeTodo(ctx, node)
	}
	c.BroadcastChanged(ctx)
	return node, nil
}

// SpawnChild enforces all capability gates and spawns a session tree child node.
func (c *Component) SpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
	return c.spawnChild(ctx, req, "")
}

// Get returns the server-projected SessionTreeView rooted at (machine, session).
func (c *Component) Get(ctx context.Context, machine, session string) (proto.SessionTreeView, error) {
	return c.GetWithOptions(ctx, machine, session, true)
}

// GetWithOptions returns the server-projected SessionTreeView rooted at (machine, session),
// optionally pruning dormant child subtrees when includeDormant is false.
func (c *Component) GetWithOptions(ctx context.Context, machine, session string, includeDormant bool) (proto.SessionTreeView, error) {
	st := c.Store()
	targetKey := sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)}
	root, err := getGraphProjectRoot(ctx, c.Graph())
	if err != nil {
		return proto.SessionTreeView{}, err
	}
	if targetKey == root && root.SessionID != "" {
		return proto.SessionTreeView{}, sessiontree.ErrNodeNotFound
	}
	node, err := c.FindNode(ctx, targetKey.MachineID, targetKey.SessionID)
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
	memberships := c.projectDecorations(ctx, persisted)
	persisted, live = visibleInputs(ctx, persisted, live)
	view, err := sessiontree.ProjectSubtreeWithOptions(persisted, live, targetKey, includeDormant, memberships)
	view.Ancestors = visibleAncestors(view.Ancestors, root)
	return view, err
}

// rootsLister lists many roots' nodes in one read (db.DB); stores without it are read root by root.
type rootsLister interface {
	SessionTreeListByRoots(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey][]proto.SessionTreeNode, error)
}

// listByRoots is the nodes of each root in roots, in that order, as SessionTreeListByRoot per root would give them.
func listByRoots(ctx context.Context, st Store, roots []sessiontree.NodeKey) ([]proto.SessionTreeNode, error) {
	var out []proto.SessionTreeNode
	if batch, ok := st.(rootsLister); ok {
		byRoot, err := batch.SessionTreeListByRoots(ctx, roots)
		if err != nil {
			return nil, err
		}
		for _, r := range roots {
			out = append(out, byRoot[sessiontree.NodeKey{MachineID: strings.TrimSpace(r.MachineID), SessionID: strings.TrimSpace(r.SessionID)}]...)
		}
		return out, nil
	}
	for _, r := range roots {
		nodes, err := st.SessionTreeListByRoot(ctx, r.MachineID, r.SessionID)
		if err != nil {
			return nil, err
		}
		out = append(out, nodes...)
	}
	return out, nil
}

// Project returns the server-projected forest for the given query options.
func (c *Component) Project(ctx context.Context, opts proto.SessionTreeQuery) (proto.SessionTreeListResponse, error) {
	st := c.Store()
	rootLimit := opts.Limit
	if rootLimit <= 0 || rootLimit > 200 {
		rootLimit = 200
	}
	root, err := getGraphProjectRoot(ctx, c.Graph())
	if err != nil {
		return proto.SessionTreeListResponse{}, err
	}
	roots, err := st.SessionTreeListRoots(ctx, rootLimit)
	if err != nil {
		return proto.SessionTreeListResponse{}, err
	}
	keys := make([]sessiontree.NodeKey, 0, len(roots)+1)
	if root.SessionID != "" {
		keys = append(keys, root)
	}
	for _, r := range roots {
		keys = append(keys, sessiontree.NodeKey{MachineID: r.RootMachineID, SessionID: r.RootSessionID})
	}
	persisted, err := listByRoots(ctx, st, keys)
	if err != nil {
		return proto.SessionTreeListResponse{}, err
	}
	live := c.liveFleetSessions()
	memberships := c.projectDecorations(ctx, persisted)
	persisted, live = visibleInputs(ctx, persisted, live)
	return sessiontree.ProjectForestWithHiddenRoot(persisted, live, opts, root, memberships), nil
}

// ListRoots returns recent root trees with their full recursive views, rollups, and projections.
func (c *Component) ListRoots(ctx context.Context, limit int) ([]proto.SessionTreeView, error) {
	res, err := c.Project(ctx, proto.SessionTreeQuery{
		Scope: sessiontree.ScopeTrees,
		Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return res.Trees, nil
}

// ListByTodoProjected returns all SessionTree nodes bound to todoID with their projected breadcrumbs.
func (c *Component) ListByTodoProjected(ctx context.Context, todoID string) (proto.SessionTreeTodoResponse, error) {
	return c.ListByTodoProjectedWithOptions(ctx, todoID, true)
}

// ListByTodoProjectedWithOptions returns SessionTree nodes bound to todoID, optionally omitting
// dormant nodes from Nodes/Matches while always reporting ActiveCount and DormantCount.
func (c *Component) ListByTodoProjectedWithOptions(ctx context.Context, todoID string, includeDormant bool) (proto.SessionTreeTodoResponse, error) {
	st := c.Store()
	root, err := getGraphProjectRoot(ctx, c.Graph())
	if err != nil {
		return proto.SessionTreeTodoResponse{}, err
	}
	bound, err := st.SessionTreeListByTodo(ctx, todoID)
	if err != nil {
		return proto.SessionTreeTodoResponse{}, err
	}
	seenRoot := make(map[sessiontree.NodeKey]bool, len(bound))
	var rootKeys []sessiontree.NodeKey
	for _, n := range bound {
		rk := sessiontree.NodeKey{MachineID: n.RootMachineID, SessionID: n.RootSessionID}
		if seenRoot[rk] {
			continue
		}
		seenRoot[rk] = true
		rootKeys = append(rootKeys, rk)
	}
	persisted, err := listByRoots(ctx, st, rootKeys)
	if err != nil {
		return proto.SessionTreeTodoResponse{}, err
	}
	live := c.liveFleetSessions()
	memberships := c.projectDecorations(ctx, persisted)
	persisted, live = visibleInputs(ctx, persisted, live)
	res := sessiontree.ProjectTodoMatchesWithOptions(persisted, live, todoID, includeDormant, memberships)
	if root.SessionID != "" {
		res.Nodes = slices.DeleteFunc(res.Nodes, func(n proto.SessionTreeNode) bool { return sessiontree.KeyOf(n) == root })
		res.Matches = slices.DeleteFunc(res.Matches, func(m proto.SessionTreeTodoMatch) bool { return sessiontree.KeyOf(m.Node) == root })
		for i := range res.Matches {
			m := &res.Matches[i]
			m.Ancestors = visibleAncestors(m.Ancestors, root)
			m.Root = m.Ancestors[0]
		}
	}
	return res, nil
}

// UpdateState updates a node's state, worktree dirty flag, and artifact summary.
func (c *Component) UpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	c.lifecycle.Lock()
	node, err := c.Store().SessionTreeUpdateState(ctx, req)
	c.lifecycle.Unlock()
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.TodoID != "" {
		c.host.SyncTodoFromNodeState(ctx, node)
	}
	c.BroadcastChanged(ctx)
	return node, nil
}

// UpdateConfig updates a node's metadata and todo binding.
func (c *Component) UpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	existing, err := c.RequestNode(ctx, req.MachineID, req.SessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	req.MachineID, req.SessionID = existing.MachineID, existing.SessionID
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	prevTodoID := existing.TodoID
	write := func() (proto.SessionTreeNode, error) { return c.Store().SessionTreeUpdateConfig(ctx, req) }
	var node proto.SessionTreeNode
	if req.TodoID != nil {
		node, err = c.host.UpdateNodeTodo(ctx, prevTodoID, write)
	} else {
		node, err = write()
	}
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	c.BroadcastChanged(ctx)
	return node, nil
}

// Reparent moves a Session subtree under a new parent, or detaches it back to a depth-0 root.
func (c *Component) Reparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	store := c.Store()
	key, parent, err := sessiontree.ReparentKeys(req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, k := range []*sessiontree.NodeKey{&key, &parent} {
		if k.SessionID == "" {
			continue
		}
		node, err := c.ResolveNode(ctx, k.SessionID, append([]string{k.MachineID}, c.host.PhysicalAliases(k.MachineID)...)...)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if node != nil {
			*k = sessiontree.KeyOf(*node)
		}
	}
	req.MachineID, req.SessionID = key.MachineID, key.SessionID
	req.NewParentMachineID, req.NewParentSessionID = parent.MachineID, parent.SessionID
	node, err := store.SessionTreeReparent(ctx, req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	c.host.SyncFoldLink(node)
	c.host.RecheckRoutedQuestions(ctx, time.Now())
	c.BroadcastChanged(ctx)
	return node, nil
}

// CancelSubtree cancels target and all active descendants while preserving uncommitted worktrees.
func (c *Component) CancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	if sessiontree.IsProjectSessionID(req.SessionID) {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	res, err := c.Store().SessionTreeCancelSubtree(ctx, req)
	if err != nil {
		return proto.SessionTreeCancelResult{}, err
	}
	c.BroadcastChanged(ctx)
	return res, nil
}

// Events returns stored session tree events for a parent or node.
func (c *Component) Events(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, _, _, _ := c.Store().SessionTreeReadEvents(ctx, parentRef, nodeRef)
	return events
}

// PendingBrief returns the queued brief text for (machine, session), if not yet delivered.
func (c *Component) PendingBrief(machine, session string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	briefs, err := c.Store().SessionTreeBriefs(ctx, machine)
	if err != nil {
		return "", false
	}
	for _, brief := range briefs {
		if brief.Target.String() == session {
			return brief.Text, true
		}
	}
	return "", false
}

// DrainBriefs delivers queued startup briefs using stable node message IDs (caller holds lifecycle lock or calls DrainBriefsLocked).
func (c *Component) DrainBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	st := c.Store()
	briefs, err := st.SessionTreeBriefs(ctx, machine)
	if err != nil {
		return 0
	}
	byID := make(map[string]proto.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.SessionID] = sess
	}
	delivered := 0
	idleDelivery := len(briefs) > 0 && c.LifecycleCapable(ctx, machine)
	for _, brief := range briefs {
		sess, ok := byID[brief.Target.String()]
		if !ok || !sessiontree.SessionReadyForBrief(sess) {
			continue
		}
		n, err := st.SessionTreeGet(ctx, brief.Machine.String(), brief.Node.String())
		if err == nil && n == nil {
			n, err = c.FindNode(ctx, brief.Machine.String(), brief.Target.String())
		}
		if err != nil || n == nil || n.SessionID != brief.Node.String() || n.Hibernated || n.Hibernating || n.ResumeHandle != brief.Target.String() {
			continue
		}
		if n.State.Terminal() || n.State == proto.SessionTreeStateInReview {
			_ = st.SessionTreeDeleteBrief(ctx, brief.Machine.String(), brief.Target.String())
			continue
		}
		method := assistantwire.DeviceSessionTreeIdleSend
		if !idleDelivery {
			if sess.Agent != "claude" || sess.PaneID == "" || sess.Assistant || sess.SourceKind == proto.SourceRuntime ||
				(sess.Status != proto.StatusIdle && sess.Status != proto.StatusDone) {
				continue
			}
			method = "session.a2a.send"
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var receipt struct {
			Session proto.Session `json:"session"`
		}
		err = c.host.Call(sctx, machine, method, map[string]any{
			"session_id": brief.Target.String(), "text": brief.Text, "client_msg_id": "tree-brief:" + brief.Node.String(),
		}, &receipt)
		cancel()
		if err != nil {
			continue
		}
		if st.SessionTreeDeleteBrief(ctx, machine, brief.Target.String()) == nil {
			delivered++
		}
		if handle := receipt.Session.SessionID; handle != "" && handle != n.ResumeHandle {
			if updated, perr := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine: n.MachineID, Session: n.SessionID, ResumeHandle: &handle,
			}, n.UpdatedAt); perr == nil {
				c.host.SyncFoldLink(updated)
				c.BroadcastChanged(ctx)
			}
		}
	}
	return delivered
}

// DrainBriefsLocked acquires the lifecycle lock and delivers queued startup briefs.
func (c *Component) DrainBriefsLocked(ctx context.Context, machine string, sessions []proto.Session) int {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	return c.DrainBriefs(ctx, machine, sessions)
}

// ObserveSessions records newly live registered sessions in the tree store.
func (c *Component) ObserveSessions(ctx context.Context, d assistantwire.DeviceSessions) {
	var live []string
	for _, session := range d.Sessions {
		if sessiontree.ReadyRegisteredSession(session) {
			live = append(live, session.SessionID)
		}
	}
	if err := c.Store().SessionTreeObserveRegisteredSessions(ctx, d.MachineID, live); err != nil {
		c.host.Logf("observe registered tree sessions: %v", err)
	}
}

// SyncFromTodoDone propagates Todo completion/reopen transitions to any bound SessionTree nodes.
func (c *Component) SyncFromTodoDone(ctx context.Context, todoID string, done bool) {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	st := c.Store()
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
		c.BroadcastChanged(ctx)
	}
}

// RequestNode resolves (machine, session) to an existing persisted node or returns ErrInvalidRef/ErrNodeNotFound.
func (c *Component) RequestNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	if machine == "" || session == "" {
		return nil, sessiontree.ErrInvalidRef
	}
	node, err := c.FindNode(ctx, machine, session)
	if err != nil || node == nil {
		return nil, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	return node, nil
}

// FindNode looks up a persisted node by (machine, session) across physical aliases and resume handles.
func (c *Component) FindNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	return c.ResolveNode(ctx, session, machines...)
}

// ResolveNode resolves a session tree node across the given machine IDs and aliases.
func (c *Component) ResolveNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	st := c.Store()
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, machine := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)})
	}
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return st.SessionTreeGetByHandle(ctx, key.MachineID, key.SessionID)
		}
		return st.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, machine := range machines {
		m := strings.TrimSpace(machine)
		if live, ok := c.LiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := st.SessionTreeGetByHandle(ctx, m, alias); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

// Device returns the device record for machine when hub or devices are configured.
func (c *Component) Device(ctx context.Context, machine string) (assistantwire.Device, bool) {
	if !c.host.HasRuntime() {
		return assistantwire.Device{}, false
	}
	return c.host.Device(ctx, machine)
}

// LifecycleCapable reports whether machine is reachable and supports session-tree lifecycle RPCs.
func (c *Component) LifecycleCapable(ctx context.Context, machine string) bool {
	m, ok := c.Device(ctx, machine)
	return ok && m.Reachable && m.SessionTreeLifecycle
}

// LiveSession returns the live session row for (machine, sid).
func (c *Component) LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := c.host.DecoratedSession(machine, sid); ok {
		return sess, true
	}
	if c.host.HasRuntime() {
		if sess, ok := c.host.Session(ctx, machine, sid); ok {
			return sess, true
		}
	}
	for _, item := range c.host.FleetShownSessions()[machine] {
		if item.SessionID == sid {
			return item, true
		}
	}
	return proto.Session{}, false
}

// ResumeLauncher resolves the launcher for resuming handle on machine.
func (c *Component) ResumeLauncher(ctx context.Context, machine, handle string) (string, error) {
	if row, ok := c.LiveSession(ctx, machine, handle); ok && row.Launcher != "" {
		return row.Launcher, nil
	}
	var info struct {
		Launcher string `json:"launcher"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, "session.info", map[string]string{"session_id": handle}, &info); err != nil {
		return "", err
	}
	return info.Launcher, nil
}

func (c *Component) checkWorkspaceWrite(ctx context.Context, n proto.SessionTreeNode) error {
	g := c.Graph()
	if g == nil {
		return nil
	}
	path := cmp.Or(strings.TrimSpace(n.Workspace.Path), strings.TrimSpace(n.Workspace.BaseCWD))
	var dst nodegraphwire.NodeID
	if path != "" {
		dst = nodegraphwire.WorktreeNodeID(cmp.Or(sessiontree.RuntimeMachine(n), n.MachineID), path)
	}
	dec, err := g.Can(ctx, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID), dst, nodegraphwire.ActionWorkspaceWrite)
	if err != nil {
		return err
	}
	if !dec.Allowed {
		switch dec.Code {
		case "auto_commit_forbidden":
			return sessiontree.ErrAutoCommitForbidden
		case "write_not_allowed":
			return sessiontree.ErrPolicyEscalation
		default:
			return sessiontree.ErrWorkspaceViolation
		}
	}
	return nil
}

// VerifiedWorktree checks ActionWorkspaceWrite via nodegraph.Can and that n's isolated worktree path exists on its runtime machine.
func (c *Component) VerifiedWorktree(ctx context.Context, n proto.SessionTreeNode) (string, error) {
	if err := c.checkWorkspaceWrite(ctx, n); err != nil {
		return "", err
	}
	path := strings.TrimSpace(n.Workspace.Path)
	if path == "" || n.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return "", sessiontree.ErrWorkspaceViolation
	}
	var status proto.WorktreeStatus
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, sessiontree.RuntimeMachine(n), "worktree.status", map[string]any{"cwd": path, "kind": n.Workspace.EngineKind}, &status); err != nil {
		return "", fmt.Errorf("%w: %v", sessiontree.ErrWorkspaceViolation, err)
	}
	if !status.Worktree || !status.Ours || status.Path == "" || status.Root == "" || proto.NodeClean(status.Path) == proto.NodeClean(status.Root) {
		return "", sessiontree.ErrWorkspaceViolation
	}
	return status.Path, nil
}

// PrepareRegularResume applies session tree worktree and handover guards to an ordinary resume request.
func (c *Component) PrepareRegularResume(ctx context.Context, machine, id string, params map[string]any) error {
	n, err := c.FindNode(ctx, c.host.Canonical(machine), id)
	if err != nil || n == nil {
		return err
	}
	if n.Hibernating || n.SuccessorRef != "" || n.HandoverPending && n.Hibernated {
		return i18n.Err("rpc-errors.tree_handover_pending")
	}
	if token := sessiontree.HandoverFence(*n); token != "" {
		params["tree_handover_release"] = token
	}
	params["resume_session_id"] = cmp.Or(n.ResumeHandle, id)
	if n.Depth > 0 && n.Policy.AllowWrite {
		if !c.LifecycleCapable(ctx, n.MachineID) {
			return i18n.Err("rpc-errors.tree_writer_unsupported")
		}
		cwd, err := c.VerifiedWorktree(ctx, *n)
		if err != nil {
			return err
		}
		params["cwd"], params["tree_writer_path"], params["worktree_engine"] = cwd, cwd, n.Workspace.EngineKind
		delete(params, "launcher")
		delete(params, "model")
		delete(params, "effort")
		launcher, err := c.ResumeLauncher(ctx, n.MachineID, cmp.Or(n.ResumeHandle, id))
		if err != nil {
			return err
		}
		if err := c.host.LauncherScopeErr(ctx, n.MachineID, launcher); err != nil {
			return err
		}
		sessiontree.ApplyPermission(params, true)
	}
	return nil
}

// RecordEvent assigns defaults if needed and persists a session tree event.
func (c *Component) RecordEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	ev = MakeEvent(ev)
	if err := c.Store().SessionTreeAddEvent(ctx, ev); err != nil {
		c.host.Logf("session_tree record event: %v", err)
	}
	return ev
}

// DeliverEvent persists ev and publishes it to parent/supervision/project channels.
func (c *Component) DeliverEvent(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	c.PublishReport(ctx, child, c.RecordEvent(ctx, ev))
}

// PublishReport routes a structured report or error event to supervision/project/parent targets.
func (c *Component) PublishReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	if child.ParentSessionID == "" {
		return
	}
	parent := sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(child.ParentMachineID), SessionID: strings.TrimSpace(child.ParentSessionID)}
	childKey := sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(child.MachineID), SessionID: strings.TrimSpace(child.SessionID)}
	if ev.Kind == proto.SessionTreeEventReport && c.host.CheckTreeReportParent(ctx, childKey, parent) != nil {
		return
	}
	detail := strings.TrimSpace(cmp.Or(ev.Text, ev.Suggestion))
	if ev.Suggestion != "" && ev.Text != "" && !strings.Contains(ev.Text, ev.Suggestion) {
		detail = strings.TrimSpace(ev.Text + " — " + ev.Suggestion)
	}
	if ev.Diff != nil && ev.Diff.Summary != "" {
		detail = strings.TrimSpace(detail + "\nDiff: " + ev.Diff.Summary)
	}
	activelySupervised := child.TodoID != "" && c.host.IsTodoActivelySupervised(child.TodoID)
	if !activelySupervised && c.sessionTreeContextExcluded(ctx, child) {
		return
	}
	badge := c.projectReportDecoration(ctx, child)
	if g := c.Graph(); g != nil {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.ReportSubmitted,
			NodeID:  nodegraphwire.SessionNodeID(child.MachineID, child.SessionID),
			Payload: nodegraph.MarshalReportEventPayload(child, ev, detail),
		})
	}
	if badge.ID != "" {
		if !(ev.Kind == proto.SessionTreeEventReport && proto.EntityRef(badge.NodeKey) != child.ParentEntityRef()) {
			return
		}
	} else if (badge.RoutedReport || (ev.Kind == proto.SessionTreeEventReport && badge.HasReportTarget)) && child.TodoID == "" {
		return
	}
	if child.TodoID != "" {
		reportKind := ""
		switch ev.Kind {
		case proto.SessionTreeEventErrorFinal:
			reportKind = upReportBlocked
		case proto.SessionTreeEventReport:
			switch ev.ReportKind {
			case upReportBlocked, upReportQuestion, upReportDone:
				reportKind = ev.ReportKind
			}
		}
		if reportKind != "" {
			c.host.EmitTreeSuperviseSignal(ctx, child, parent, ev, reportKind, detail)
		}
	}
	if parentSess, ok := c.host.DecoratedSession(child.ParentMachineID, child.ParentSessionID); ok && parentSess.Assistant {
		if err := c.host.AppendReportFeed(ctx, child.ParentSessionID, cmp.Or(child.TodoID, string(child.EntityRef())), cmp.Or(ev.ReportKind, string(ev.Kind)), detail, ev.Evidence); err != nil {
			c.host.Logf("session_tree event feed %s -> %s: %v", child.EntityRef(), child.ParentEntityRef(), err)
		}
	}
	if child.TodoID == "" && ev.Kind == proto.SessionTreeEventErrorFinal {
		c.host.WakeFailureTargets(ctx, child, detail)
	}
}

// LaunchResult inspects the persisted launch status for operationID, reconciling if still dispatched.
func (c *Component) LaunchResult(ctx context.Context, operationID assistantwire.SessionTreeOperationID, fenced ...bool) (proto.SessionTreeNode, bool, error) {
	st := c.Store()
	ops, err := st.SessionTreeLaunches(ctx, operationID)
	if err != nil || len(ops) == 0 {
		return proto.SessionTreeNode{}, false, err
	}
	op := ops[0]
	held := len(fenced) > 0 && fenced[0]
	if op.Phase == assistantwire.SessionTreeLaunchDispatched && (held || c.lifecycle.TryLock()) {
		c.ReconcileLaunch(ctx, op)
		if !held {
			c.lifecycle.Unlock()
		}
		ops, err = st.SessionTreeLaunches(ctx, operationID)
		if err != nil || len(ops) == 0 {
			return proto.SessionTreeNode{}, true, err
		}
		op = ops[0]
	}
	n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
	if err != nil || n == nil {
		return proto.SessionTreeNode{}, true, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	if n.State.Terminal() && n.State != proto.SessionTreeStateCompleted || op.Phase == assistantwire.SessionTreeLaunchFailed {
		return *n, true, fmt.Errorf("%w: child launch ended in state %s", sessiontree.ErrInvalidState, n.State)
	}
	if op.Phase != assistantwire.SessionTreeLaunchStarted {
		return *n, true, fmt.Errorf("%w: child launch is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	return *n, true, nil
}

// StartParams constructs the node session start RPC payload for planned.
func (c *Component) StartParams(ctx context.Context, m assistantwire.Device, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	cwd := cmp.Or(strings.TrimSpace(planned.Workspace.Path), strings.TrimSpace(planned.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":             cwd,
		"op_id":           sessiontree.NodeOperation(string(op.OperationID), planned.Depth > 0 && planned.Policy.AllowWrite),
		"session_id":      op.Target,
		"tree_session_id": planned.SessionID,
		"tab_name":        cmp.Or(strings.TrimSpace(planned.Title), c.host.LocalTabName(req.Prompt)),
	}
	if poolRes != nil {
		if poolRes.Launcher != "" {
			params["launcher"] = poolRes.Launcher
		}
		if poolRes.Spec.Model != "" {
			params["model"] = poolRes.Spec.Model
		}
		if poolRes.Spec.Effort != "" {
			params["effort"] = poolRes.Spec.Effort
		}
		if poolRes.PermissionMode != "" {
			params["permission_mode"] = poolRes.PermissionMode
		}
		if poolRes.Speed != "" {
			params["speed"] = poolRes.Speed
		}
	}
	if l := strings.TrimSpace(req.Launcher); l != "" && params["launcher"] == nil {
		params["launcher"] = l
	}
	if params["launcher"] == nil {
		if err := c.host.ApplyModel(assistantwire.WithPoolMachine(ctx, m.ID), "agent.new", params); err != nil {
			c.host.Logf("session_tree spawn %s: applyModel fallback: %v", planned.EntityRef(), err)
		}
	}
	sessiontree.ApplyPermission(params, planned.Policy.AllowWrite)
	if err := c.host.AgentStartedHost(ctx, m, params); err != nil {
		return nil, err
	}
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		params["tree_writer"] = true
		params["prompt_language"] = c.host.Lang(ctx)
		params["worktree_engine"] = planned.Workspace.EngineKind
	}
	return json.Marshal(params)
}

// DispatchReservedLaunch verifies worktrees, builds start params, persists dispatch, and sends start RPC.
func (c *Component) DispatchReservedLaunch(ctx context.Context, m assistantwire.Device, reserved, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	st := c.Store()
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		_ = syncGraphWorkspace(ctx, c.Graph(), planned)
		path, err := c.VerifiedWorktree(ctx, planned)
		if err != nil {
			return c.FinishLaunch(ctx, op, "", err)
		}
		planned.Workspace.Path = path
	} else {
		_ = syncGraphWorkspace(ctx, c.Graph(), planned)
	}
	params, err := c.StartParams(ctx, m, planned, req, pool, op)
	if err != nil {
		return c.FinishLaunch(ctx, op, "", err)
	}
	if err := st.SessionTreeDispatchLaunch(ctx, op, reserved.UpdatedAt, planned.Workspace, params); err != nil {
		return c.FinishLaunch(ctx, op, "", err)
	}
	op.Phase, op.StartParams = assistantwire.SessionTreeLaunchDispatched, params
	return c.SendStart(ctx, m.ID, op)
}

// SendStart dispatches the committed start/resume parameters to machine.
func (c *Component) SendStart(ctx context.Context, machine string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	var request struct {
		Writer bool `json:"tree_writer"`
	}
	if err := json.Unmarshal(op.StartParams, &request); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := assistantwire.DeviceSessionStart
	if request.Writer {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.StartTimeout())
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := c.host.Call(sctx, machine, method, op.StartParams, &res)
	if c.host.StartResultUnknown(err) || c.host.SendUnknown(err) {
		return proto.SessionTreeNode{}, err
	}
	if err != nil {
		if request.Writer && (c.host.RefusedWith(err, "method_not_found") || strings.Contains(err.Error(), "unknown method "+method)) {
			err = errors.New(i18n.T(c.host.Lang(ctx), "rpc-errors.tree_writer_unsupported"))
		}
		return c.FinishLaunch(ctx, op, "", err)
	}
	if res.Session.SessionID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: child start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	c.host.RecordSessionStarted(machine, res.Session.SessionID, time.Now().UTC())
	return c.FinishLaunch(ctx, op, res.Session.SessionID, nil)
}

// FinishLaunch records launch completion or failure in Store and updates fold links/briefs.
func (c *Component) FinishLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle string, failure error) (proto.SessionTreeNode, error) {
	st := c.Store()
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var message string
	if failure != nil {
		message = textfmt.Clip(textfmt.OneLine(failure.Error()), 300)
	}
	n, err := st.SessionTreeFinishLaunch(keep, op, handle, message)
	if err != nil || failure != nil {
		return n, cmp.Or(err, failure)
	}
	if n.State.Terminal() {
		return n, sessiontree.ErrInvalidState
	}
	if !op.Resume && n.PredecessorRef != "" {
		c.host.SyncFoldLink(n)
		if nodes, err := st.SessionTreeListByRoot(keep, n.RootMachineID, n.RootSessionID); err == nil {
			for _, child := range nodes {
				if child.ParentMachineID == n.MachineID && child.ParentSessionID == n.SessionID {
					c.host.SyncFoldLink(child)
				}
			}
		}
		c.RecordEvent(keep, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventHandover, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
			Text: fmt.Sprintf("Handed over %s to %s.", n.PredecessorRef, n.EntityRef()),
		})
		c.BroadcastChanged(keep)
	}
	if op.Resume {
		c.host.SyncFoldLink(n)
		c.DeliverEvent(keep, n, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventResumed, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
		})
	} else if sess, ok := c.LiveSession(keep, sessiontree.RuntimeMachine(n), handle); ok {
		c.DrainBriefs(keep, sessiontree.RuntimeMachine(n), []proto.Session{sess})
	}
	return n, nil
}

// ReconcileLaunch reconciles one reserved or dispatched launch operation.
func (c *Component) ReconcileLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	if sessiontree.IsProjectSessionID(op.SessionID.String()) {
		return
	}
	st := c.Store()
	if op.Phase == assistantwire.SessionTreeLaunchReserved {
		n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if err != nil || n == nil {
			return
		}
		if n.PredecessorRef != "" && !n.State.Terminal() {
			if m, ok := c.Device(ctx, sessiontree.RuntimeMachine(*n)); ok && m.Reachable {
				legacy := c.host.IsLegacyCommittedContinuation(ctx, *n)
				if !m.SessionTreeLifecycle && !legacy {
					_, _ = c.FinishLaunch(ctx, op, "", sessiontree.ErrInvalidState)
					return
				}
				if m.SessionTreeLifecycle {
					if err := c.host.EnsureContinuationFence(ctx, *n); err != nil {
						if c.host.RefusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
							_, _ = c.FinishLaunch(ctx, op, "", err)
						}
						return
					}
				}
				_, _ = c.host.DispatchContinuation(ctx, m, *n, op)
			}
			return
		}
		if n.State.Terminal() || time.Since(op.CreatedAt) > c.host.StartTimeout() {
			_, _ = st.SessionTreeFinishLaunch(ctx, op, "", "Child launch stopped before dispatch.")
		}
		return
	}
	machine := op.MachineID.String()
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	var status proto.StartStatus
	var req struct {
		OperationID string `json:"op_id"`
	}
	_ = json.Unmarshal(op.StartParams, &req)
	callErr := c.host.Call(probe, machine, proto.MethodStartStatus, map[string]any{
		"op_id": cmp.Or(req.OperationID, string(op.OperationID)), "tree_target": op.Target,
	}, &status)
	cancel()
	if callErr != nil {
		return
	}
	var n proto.SessionTreeNode
	var err error
	switch status.State {
	case proto.StartStatusStarted:
		if status.SessionID == "" {
			return
		}
		n, err = c.FinishLaunch(ctx, op, string(status.SessionID), nil)
	case assistantwire.SessionTreeStartRefused:
		n, err = c.FinishLaunch(ctx, op, "", errors.New("The node refused the session start."))
	case assistantwire.SessionTreeStartAbsent:
		node, getErr := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if getErr != nil || node == nil {
			return
		}
		if node.PredecessorRef != "" {
			if err := c.host.EnsureContinuationFence(ctx, *node); err != nil {
				if c.host.RefusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
					_, _ = c.FinishLaunch(ctx, op, "", err)
				}
				return
			}
			if len(op.StartParams) == 0 && !node.State.Terminal() {
				if m, ok := c.Device(ctx, machine); ok && m.Reachable {
					params, perr := c.host.ContinuationStartParams(ctx, m, *node, op)
					if perr != nil {
						_, _ = c.FinishLaunch(ctx, op, "", perr)
						return
					}
					op.StartParams = params
				}
			}
		}
		if node.Depth > 0 && node.Policy.AllowWrite {
			if _, werr := c.VerifiedWorktree(ctx, *node); werr != nil {
				return
			}
		}
		if len(op.StartParams) == 0 || node.State.Terminal() {
			n, err = c.FinishLaunch(ctx, op, "", errors.New("The session start did not reach the node."))
		} else {
			n, err = c.SendStart(ctx, machine, op)
		}
	case proto.StartStatusUnknown:
		m, ok := c.Device(ctx, machine)
		if !ok || !m.Reachable || m.SessionTreeLifecycle {
			return
		}
		live, found := c.LiveSession(ctx, machine, op.Target.String())
		if found && live.Status != proto.StatusOffline && !sessiontree.StoppedAgent(live) && live.Status != proto.StatusUnknown && live.Status != "" {
			n, err = c.FinishLaunch(ctx, op, live.SessionID, nil)
		} else if time.Since(op.CreatedAt) < 2*c.host.StartTimeout() {
			return
		} else if op.Resume {
			if !found || live.Status != proto.StatusOffline && !sessiontree.StoppedAgent(live) {
				return
			}
			n, err = c.FinishLaunch(ctx, op, "", errors.New("The session is still stopped."))
		} else {
			node, fetchErr := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
			if fetchErr != nil || node == nil {
				return
			}
			if node.PredecessorRef != "" {
				return
			}
			if node.State.Terminal() || len(op.StartParams) == 0 {
				n, err = c.FinishLaunch(ctx, op, "", errors.New("The session start is no longer pending."))
			} else {
				n, err = c.SendStart(ctx, machine, op)
			}
		}
	default:
		return
	}
	if err == nil {
		c.host.SyncFoldLink(n)
	}
	c.BroadcastChanged(ctx)
}

// ReconcileLaunches reconciles all in-flight reserved or dispatched launch operations.
func (c *Component) ReconcileLaunches(ctx context.Context) {
	ops, err := c.Store().SessionTreeLaunches(ctx, "")
	if err != nil {
		return
	}
	for _, op := range ops {
		c.lifecycle.Lock()
		current, err := c.Store().SessionTreeLaunches(ctx, op.OperationID)
		if err == nil && len(current) != 0 && current[0].Phase == op.Phase {
			c.ReconcileLaunch(ctx, current[0])
		}
		c.lifecycle.Unlock()
	}
}

// LaunchSettled checks whether n has a settled handle and no pending launch operations.
func (c *Component) LaunchSettled(ctx context.Context, n proto.SessionTreeNode) bool {
	if n.Depth > 0 && n.ResumeHandle == "" {
		return false
	}
	ops, err := c.Store().SessionTreeLaunches(ctx, "")
	if err != nil {
		return false
	}
	for _, op := range ops {
		if op.MachineID.String() == n.MachineID && op.SessionID.String() == n.SessionID {
			return false
		}
	}
	return true
}

func (c *Component) spawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest, operationID assistantwire.SessionTreeOperationID) (proto.SessionTreeNode, error) {
	st := c.Store()
	target := newStartSessionID()
	req.SessionID = cmp.Or(strings.TrimSpace(req.SessionID), target)
	req.ParentMachineID = strings.TrimSpace(req.ParentMachineID)
	req.ParentSessionID = strings.TrimSpace(req.ParentSessionID)
	parentMachine := c.host.ReferenceMachine(req.ParentMachineID)
	req.MachineID = cmp.Or(c.host.ReferenceMachine(req.MachineID), parentMachine)
	req.DefaultPool = cmp.Or(strings.TrimSpace(req.DefaultPool), strings.TrimSpace(req.Pool))

	if key := strings.TrimSpace(req.IdempotencyKey); operationID == "" && key != "" {
		operationID = assistantwire.SessionTreeOperationID(sessiontree.OperationID("web-spawn", req.ParentMachineID, req.ParentSessionID, key))
		if req.SessionID == target {
			req.SessionID = sessiontree.SpawnID(string(operationID))
			target = req.SessionID
		}
	}
	if operationID == "" {
		operationID = assistantwire.SessionTreeOperationID(sessiontree.OperationID(req.ParentMachineID, req.ParentSessionID, req.MachineID, req.SessionID))
	}
	if old, found, err := c.LaunchResult(ctx, operationID); found || err != nil {
		return old, err
	}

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

	effectivePool := sessiontree.ResolveEffectivePool(treeNodes, sessiontree.NodeKey{
		MachineID: parent.MachineID,
		SessionID: parent.SessionID,
	}, planned.DefaultPool)
	if effectivePool == "" {
		effectivePool = c.routedPoolForWork(ctx, planned.MachineID, cmp.Or(planned.Workspace.BaseCWD, planned.Workspace.Path))
	}
	var poolRes *proto.ExecutionPoolResolveResult
	if effectivePool != "" && (c.host.HasRuntime() || c.host.Store() != nil) {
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
	m, reachable := c.Device(ctx, planned.MachineID)
	launch := reachable && m.Reachable && cmp.Or(planned.Workspace.Path, planned.Workspace.BaseCWD) != ""
	if !launch && req.LaunchRequired {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s or its workspace is unavailable for spawn", planned.MachineID)
	}
	if planned.Policy.AllowWrite && launch {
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
		child, err = c.reserveAndLaunchChild(ctx, req, poolRes, m, operationID, target)
	}
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	c.host.SyncFoldLink(child)
	if child.TodoID != "" {
		c.host.BindNodeTodo(ctx, child)
	}
	c.RecordEvent(ctx, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventSpawned,
		RootRef:   child.RootEntityRef(),
		ParentRef: child.ParentEntityRef(),
		NodeRef:   child.EntityRef(),
		Text:      cmp.Or(child.Title, child.SessionID),
		CreatedAt: time.Now().UTC(),
	})
	c.BroadcastChanged(ctx)
	return child, nil
}

func (c *Component) reserveAndLaunchChild(ctx context.Context, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, m assistantwire.Device, operationID assistantwire.SessionTreeOperationID, target string) (proto.SessionTreeNode, error) {
	st := c.Store()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: operationID, Target: wireids.SessionID(target), Brief: sessiontree.BuildBrief(req.Prompt, req.Instructions),
		MachineCap: c.RuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	reserved, err := st.SessionTreeSpawnChild(ctx, req, reservation)
	if err != nil {
		if existing, found, oldErr := c.LaunchResult(ctx, operationID); found {
			return existing, oldErr
		}
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{OperationID: operationID, MachineID: wireids.MachineID(reserved.MachineID), SessionID: wireids.SessionID(reserved.SessionID), Target: wireids.SessionID(target), Phase: assistantwire.SessionTreeLaunchReserved}

	planned := reserved
	if planned.Policy.AllowWrite {
		base := planned.Workspace.BaseCWD
		branch := cmp.Or(planned.Workspace.Branch, "worker/"+target)
		wtPath, wtBranch, err := c.host.NewWorktreeOn(ctx, planned.MachineID, base, branch, planned.Workspace.EngineKind, true)
		if err != nil {
			return c.FinishLaunch(ctx, op, "", fmt.Errorf("allocate isolated worktree: %w", err))
		}
		path := strings.TrimSpace(wtPath)
		if path == "" || path == proto.ExpandHome(base, m.Home) {
			return c.FinishLaunch(ctx, op, "", sessiontree.ErrWorkspaceViolation)
		}
		planned.Workspace.Path = path
		planned.Workspace.Branch = cmp.Or(wtBranch, branch)
	}
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	return c.DispatchReservedLaunch(ctx, m, reserved, planned, req, pool, op)
}

func (c *Component) routedPoolForWork(ctx context.Context, machine, cwd string) string {
	g := c.Graph()
	if g == nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnRunsOn})
	if err != nil || len(conns) == 0 {
		return ""
	}
	type candidate struct {
		machine  string
		pattern  string
		poolID   string
		priority int64
	}
	var rules []candidate
	for _, conn := range conns {
		if conn.Dst.Kind != nodegraphwire.KindPool || conn.Dst.Entity == "" {
			continue
		}
		rm, pat, _, _, prio, ok := nodegraph.UnmarshalRunsOnMeta(conn.Meta)
		if !ok {
			pat = string(conn.Src.Entity)
			rm = string(conn.Src.Scope)
		}
		if pat == "" {
			continue
		}
		rules = append(rules, candidate{machine: rm, pattern: pat, poolID: string(conn.Dst.Entity), priority: prio})
	}
	slices.SortFunc(rules, func(a, b candidate) int {
		if c := cmp.Compare(b.priority, a.priority); c != 0 {
			return c
		}
		return cmp.Compare(len(b.pattern), len(a.pattern))
	})
	canon := c.host.Canonical(strings.TrimSpace(machine))
	home, homeReal := "", ""
	if canon != "" {
		if d, ok := c.Device(ctx, canon); ok {
			home, homeReal = d.Home, d.HomeReal
		}
	}
	for _, r := range rules {
		if canon != "" && r.machine != "" && r.machine != "all" && c.host.Canonical(r.machine) != canon {
			continue
		}
		if proto.DirPatternMatchedOn(strings.TrimSpace(cwd), home, homeReal, []string{r.pattern}) != "" {
			if ep, ok := c.host.LookupEffectivePool(ctx, r.poolID); ok && ep.Kind == proto.ExecutionPoolNode {
				return ep.ID.String()
			}
		}
	}
	return ""
}

func (c *Component) liveFleetSessions() []proto.Session {
	var out []proto.Session
	seen := map[sessiontree.NodeKey]bool{}
	add := func(machine string, list []proto.Session) {
		for _, item := range list {
			if item.IsDeleted() || item.Assistant || item.SessionID == "" {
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

func (c *Component) projectDecorations(ctx context.Context, persisted []proto.SessionTreeNode) map[sessiontree.NodeKey]proto.SessionTreeProject {
	g := c.Graph()
	if g == nil || len(persisted) == 0 || nodegraph.ProjectsHidden(ctx) {
		return nil
	}
	ids := make([]nodegraphwire.NodeID, 0, len(persisted))
	for _, n := range persisted {
		ids = append(ids, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID))
	}
	decs, err := g.Decorate(ctx, ids)
	if err != nil || len(decs) == 0 {
		return nil
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeProject)
	for id, items := range decs {
		for _, item := range items {
			if item.Key != "project" {
				continue
			}
			var badge decodedProjectBadge
			if err := json.Unmarshal(item.Payload, &badge); err == nil && (badge.ID != "" || badge.Path != "") {
				out[sessiontree.NodeKey{MachineID: string(id.Scope), SessionID: string(id.Entity)}] = badge.SessionTreeProject
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *Component) projectReportDecoration(ctx context.Context, child proto.SessionTreeNode) decodedProjectBadge {
	g := c.Graph()
	if g == nil {
		return decodedProjectBadge{}
	}
	id := nodegraphwire.SessionNodeID(child.MachineID, child.SessionID)
	decs, err := g.Decorate(nodegraph.WithReportRouteCheck(ctx), []nodegraphwire.NodeID{id})
	if err != nil {
		return decodedProjectBadge{}
	}
	for _, item := range decs[id] {
		if item.Key == "project" {
			var badge decodedProjectBadge
			if json.Unmarshal(item.Payload, &badge) == nil {
				return badge
			}
		}
	}
	return decodedProjectBadge{}
}

func (c *Component) sessionTreeContextExcluded(ctx context.Context, child proto.SessionTreeNode) bool {
	handle := cmp.Or(child.ResumeHandle, child.SessionID)
	sess, ok := c.LiveSession(ctx, child.MachineID, handle)
	if !ok {
		sess = proto.Session{
			MachineID: child.MachineID,
			SessionID: handle,
			Cwd:       cmp.Or(strings.TrimSpace(child.Workspace.BaseCWD), strings.TrimSpace(child.Workspace.Path)),
		}
	} else if strings.TrimSpace(sess.Cwd) == "" {
		sess.Cwd = cmp.Or(strings.TrimSpace(child.Workspace.BaseCWD), strings.TrimSpace(child.Workspace.Path))
	}
	if strings.TrimSpace(sess.Cwd) == "" && child.RootSessionID != "" {
		if root, err := c.Store().SessionTreeGet(ctx, child.RootMachineID, child.RootSessionID); err == nil && root != nil {
			sess.Cwd = cmp.Or(strings.TrimSpace(root.Workspace.BaseCWD), strings.TrimSpace(root.Workspace.Path))
		}
	}
	return c.host.ExcludedByContextDirFilter(ctx, child.MachineID, sess)
}

func visibleAncestors(ancestors []proto.SessionTreeNode, root sessiontree.NodeKey) []proto.SessionTreeNode {
	if len(ancestors) > 0 && sessiontree.KeyOf(ancestors[0]) == root {
		return ancestors[1:]
	}
	return ancestors
}

func visibleInputs(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session) {
	if !nodegraph.ProjectsHidden(ctx) {
		return nodes, live
	}
	nodes = slices.Clone(nodes)
	managers := make(map[sessiontree.NodeKey]bool)
	for i := range nodes {
		n := &nodes[i]
		if sessiontree.IsProjectSessionID(n.SessionID) {
			managers[sessiontree.NodeKey{MachineID: sessiontree.RuntimeMachine(*n), SessionID: n.ResumeHandle}] = true
			n.Title, n.Description, n.DefaultPool, n.Instructions, n.ArtifactSummary = "", "", "", "", ""
			n.ResumeHandle = ""
		}
	}
	live = slices.DeleteFunc(slices.Clone(live), func(s proto.Session) bool {
		return managers[sessiontree.NodeKey{MachineID: s.MachineID, SessionID: s.SessionID}]
	})
	return nodes, live
}

// MakeEvent populates EventKey and CreatedAt if missing.
func MakeEvent(ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	if ev.EventKey == "" {
		ev.EventKey = "ste_" + randomHex(16)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	return ev
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newStartSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("assistant: cannot make a start session id: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

// HTTPStatus maps hierarchy domain errors to HTTP status codes.
func HTTPStatus(err error) int {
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
		errors.Is(err, sessiontree.ErrInvalidDirectory):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func parseOptionalBoolQuery(raw string) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return nil, nil
	case "1", "true":
		v := true
		return &v, nil
	case "0", "false":
		v := false
		return &v, nil
	default:
		return nil, errors.New("include_dormant must be 0, 1, true, or false")
	}
}

func (c *Component) registerRoutes(k seam.Kernel) {
	k.Route(seam.NewRoute("GET /api/v1/sessions/tree", func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			r = r.WithContext(nodegraph.WithHideProjects(r.Context()))
		}
		q := r.URL.Query()
		includeDormant, err := parseOptionalBoolQuery(q.Get("include_dormant"))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		mid := strings.TrimSpace(q.Get("machine_id"))
		sid := strings.TrimSpace(q.Get("session_id"))
		if mid != "" || sid != "" {
			if mid == "" || sid == "" {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("%w: both machine_id and session_id are required", sessiontree.ErrInvalidRef))
				return
			}
			inc := true
			if includeDormant != nil {
				inc = *includeDormant
			}
			view, err := c.GetWithOptions(r.Context(), mid, sid, inc)
			if err != nil {
				apierr.Write(w, HTTPStatus(err), err)
				return
			}
			apierr.WriteJSON(w, view)
			return
		}
		if tid := strings.TrimSpace(q.Get("todo_id")); tid != "" {
			inc := true
			if includeDormant != nil {
				inc = *includeDormant
			}
			res, err := c.ListByTodoProjectedWithOptions(r.Context(), tid, inc)
			if err != nil {
				apierr.Write(w, HTTPStatus(err), err)
				return
			}
			apierr.WriteJSON(w, res)
			return
		}
		scope := strings.ToLower(strings.TrimSpace(q.Get("scope")))
		if scope != "" && scope != sessiontree.ScopeTrees && scope != sessiontree.ScopeLive && scope != sessiontree.ScopeAll && scope != sessiontree.ScopeDormant {
			apierr.Write(w, http.StatusBadRequest, errors.New("scope must be trees, live, all, or dormant"))
			return
		}
		limit := 50
		if scope == sessiontree.ScopeLive || scope == sessiontree.ScopeAll || scope == sessiontree.ScopeDormant {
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
		// Only shown to the app: decorators may answer from one listing (nodegraph.WithDisplayRead).
		forest, err := c.Project(nodegraph.WithDisplayRead(r.Context()), proto.SessionTreeQuery{
			Scope:          scope,
			View:           strings.TrimSpace(q.Get("view")),
			Machine:        strings.TrimSpace(q.Get("machine")),
			Query:          strings.TrimSpace(q.Get("q")),
			HasDirectories: strings.TrimSpace(q.Get("has_directories")) == "1",
			IncludeDormant: includeDormant,
			Limit:          limit,
		})
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		node, err := c.UpdateConfig(r.Context(), req)
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		node, err := c.Reparent(r.Context(), req)
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		node, err := c.UpsertRoot(r.Context(), req)
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		child, err := c.spawnChild(r.Context(), req, "")
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		node, err := c.UpdateState(r.Context(), req)
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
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
		res, err := c.CancelSubtree(r.Context(), req)
		if err != nil {
			apierr.Write(w, HTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, res)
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
		events, nextAfterID, hasMore, err := c.Store().SessionTreeReadEvents(r.Context(), parentRef, nodeRef, page)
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
		apierr.WriteJSON(w, c.RuntimeConfig(r.Context()))
	}))

	k.Route(seam.NewRoute("PUT /api/v1/sessions/tree/settings", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeRuntimeConfig
		if err := decodeBody(w, r, &req, 1<<15); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		cfg, err := c.UpdateRuntimeConfig(r.Context(), req)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, cfg)
	}))
}

type parentGraphConstraint struct{}

func (parentGraphConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent}
}

func (parentGraphConstraint) ValidatePut(ctx context.Context, g nodegraph.Reader, next nodegraphwire.Connection) error {
	if next.Kind != nodegraphwire.ConnParent {
		return nil
	}
	if next.Src == next.Dst {
		return sessiontree.ErrCycleDetected
	}
	srcNode, err := getGraphTreeNode(ctx, g, string(next.Src.Scope), string(next.Src.Entity))
	if err != nil {
		return err
	}
	dstNode, err := getGraphTreeNode(ctx, g, string(next.Dst.Scope), string(next.Dst.Entity))
	if err != nil {
		return err
	}
	if srcNode != nil && srcNode.Workspace.AutoCommit {
		return sessiontree.ErrAutoCommitForbidden
	}
	if dstNode == nil {
		return nil
	}
	// Walk ancestors from dst to reject cycles and depth > HardMaxDepth.
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return err
	}
	curKey := sessiontree.KeyOf(*dstNode)
	srcKey := sessiontree.NodeKey{MachineID: string(next.Src.Scope), SessionID: string(next.Src.Entity)}
	for step := 0; step <= sessiontree.HardMaxDepth+1; step++ {
		if curKey == srcKey {
			return sessiontree.ErrCycleDetected
		}
		cur, ok := allNodes[curKey]
		if !ok || cur.ParentSessionID == "" {
			break
		}
		curKey = sessiontree.NodeKey{MachineID: cur.ParentMachineID, SessionID: cur.ParentSessionID}
	}
	if srcNode != nil && !srcNode.Observed {
		if dstNode.Depth+1 > sessiontree.HardMaxDepth || dstNode.Depth+1 > dstNode.Policy.MaxDepth {
			return sessiontree.ErrMaxDepthExceeded
		}
		if !nodegraph.IsAttenuatedReparent(ctx) && (srcNode.Policy.AllowWrite && !dstNode.Policy.AllowWrite ||
			srcNode.Policy.AllowOutbound && !dstNode.Policy.AllowOutbound ||
			srcNode.Policy.MaxDepth > dstNode.Policy.MaxDepth ||
			srcNode.Policy.MaxActiveChildren > dstNode.Policy.MaxActiveChildren ||
			srcNode.Policy.MaxTreeActive > dstNode.Policy.MaxTreeActive) {
			return sessiontree.ErrPolicyEscalation
		}
	}
	return nil
}

func (parentGraphConstraint) ValidateRemove(context.Context, nodegraph.Reader, nodegraphwire.Connection) error {
	return nil
}

type hierarchyGraphSubscriber struct {
	comp *Component
}

func (hierarchyGraphSubscriber) Name() string { return "hierarchy" }

func (s hierarchyGraphSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	c := s.comp
	switch ev.Kind {
	case nodegraphwire.TreeEventRecorded:
		if treeEv, ok := nodegraph.UnmarshalSessionTreeEventPayload(ev.Payload); ok {
			_ = c.Store().SessionTreeAddEvent(ctx, treeEv)
		}
	case nodegraphwire.FoldLinkSyncRequested:
		if ev.NodeID.Kind == nodegraphwire.KindSession {
			if n, err := c.Store().SessionTreeGet(ctx, string(ev.NodeID.Scope), string(ev.NodeID.Entity)); err == nil && n != nil {
				c.host.SyncFoldLink(*n)
			}
		}
	case nodegraphwire.TreeChanged:
		c.BroadcastChanged(ctx)
	case nodegraphwire.LaunchesFailRequested:
		if ev.NodeID.Kind == nodegraphwire.KindSession {
			c.book.failPendingLaunches(string(ev.NodeID.Scope), string(ev.NodeID.Entity))
		}
	}
}
