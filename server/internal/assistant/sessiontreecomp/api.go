package sessiontreecomp

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// CodeSessionReferenceDenied is the wire error code returned when a session reference violates tree visibility rules.
const CodeSessionReferenceDenied = codeSessionReferenceDenied

// Store returns the active session tree store (Postgres when available, otherwise the in-memory fallback book).
func (c *Component) Store() Store {
	return c.sessionTreeStore()
}

// FallbackTree returns a FallbackTree adapter over the component's in-memory fallback book.
func (c *Component) FallbackTree() FallbackTree {
	return fallbackTree{b: &c.book}
}

// FallbackNodes returns a snapshot of nodes in the in-memory fallback book when the component is using it.
func (c *Component) FallbackNodes() ([]proto.SessionTreeNode, bool) {
	if c.sessionTreeStore() != &c.book {
		return nil, false
	}
	c.book.mu.Lock()
	defer c.book.mu.Unlock()
	return slices.Collect(maps.Values(c.book.nodes)), true
}

// WithLifecycle executes fn while holding the session tree lifecycle mutex.
func (c *Component) WithLifecycle(fn func() error) error {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	return fn()
}

// BroadcastChanged emits a session_tree_changed event through the host.
func (c *Component) BroadcastChanged(ctx context.Context) {
	c.broadcastSessionTreeChanged(ctx)
}

// RuntimeConfig returns the effective session-tree runtime thresholds.
func (c *Component) RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	return c.sessionTreeRuntimeConfig(ctx)
}

// UpdateRuntimeConfig persists updated session-tree runtime thresholds.
func (c *Component) UpdateRuntimeConfig(ctx context.Context, next proto.SessionTreeRuntimeConfig) (proto.SessionTreeRuntimeConfig, error) {
	return c.updateSessionTreeRuntimeConfig(ctx, next)
}

// UpsertRoot registers or updates a depth-0 root Session node, optionally creating or binding a Todo.
func (c *Component) UpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	return c.sessionTreeUpsertRoot(ctx, req)
}

// SpawnChild enforces all capability gates and spawns a session tree child node.
func (c *Component) SpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
	return c.spawnSessionTreeChild(ctx, req, "")
}

// Get returns the server-projected SessionTreeView rooted at (machine, session).
func (c *Component) Get(ctx context.Context, machine, session string) (proto.SessionTreeView, error) {
	return c.sessionTreeGet(ctx, machine, session)
}

// Project returns the server-projected forest for the given query options.
func (c *Component) Project(ctx context.Context, opts proto.SessionTreeQuery) (proto.SessionTreeListResponse, error) {
	return c.sessionTreeProject(ctx, opts)
}

// ListRoots returns recent root trees with their full recursive views, rollups, and projections.
func (c *Component) ListRoots(ctx context.Context, limit int) ([]proto.SessionTreeView, error) {
	return c.sessionTreeListRoots(ctx, limit)
}

// ListByTodoProjected returns all SessionTree nodes bound to todoID with their projected breadcrumbs.
func (c *Component) ListByTodoProjected(ctx context.Context, todoID string) (proto.SessionTreeTodoResponse, error) {
	return c.sessionTreeListByTodoProjected(ctx, todoID)
}

// UpdateState updates a node's state, worktree dirty flag, and artifact summary.
func (c *Component) UpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	return c.sessionTreeUpdateState(ctx, req)
}

// UpdateConfig updates a node's metadata and todo binding.
func (c *Component) UpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	return c.sessionTreeUpdateConfig(ctx, req)
}

// Reparent moves a Session subtree under a new parent, or detaches it back to a depth-0 root.
func (c *Component) Reparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	return c.sessionTreeReparent(ctx, req)
}

// CancelSubtree cancels target and all active descendants while preserving uncommitted worktrees.
func (c *Component) CancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	return c.sessionTreeCancelSubtree(ctx, req)
}

// Resume relaunches a hibernated session tree node with its runtime resume handle.
func (c *Component) Resume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	return c.sessionTreeResume(ctx, req)
}

// CompleteHandover stores the handover snapshot and launches a continuation session.
func (c *Component) CompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest) (proto.SessionTreeNode, error) {
	return c.completeSessionTreeHandover(ctx, req, time.Time{})
}

// Events returns stored session tree events for a parent or node.
func (c *Component) Events(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	return c.sessionTreeEvents(parentRef, nodeRef)
}

// PendingBrief returns the queued brief text for (machine, session), if not yet delivered.
func (c *Component) PendingBrief(machine, session string) (string, bool) {
	return c.sessionTreePendingBrief(machine, session)
}

// DrainBriefs delivers queued startup briefs using stable node message IDs.
func (c *Component) DrainBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	return c.drainSessionTreeBriefsLocked(ctx, machine, sessions)
}

// RunHibernatePass runs one per-machine hibernation pass.
func (c *Component) RunHibernatePass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
	return c.runSessionTreeHibernatePass(ctx, now)
}

// RunRetryPass dispatches due bounded retries for nodes in state='retrying'.
func (c *Component) RunRetryPass(ctx context.Context, now time.Time) int {
	return c.runSessionTreeRetryPass(ctx, now)
}

// RunHandoverPass checks long-lived parent nodes whose context usage has passed HandoverContextPct.
func (c *Component) RunHandoverPass(ctx context.Context) int {
	return c.runSessionTreeHandoverPass(ctx)
}

// ReconcileHibernations reconciles in-flight hibernations and handovers.
func (c *Component) ReconcileHibernations(ctx context.Context) int {
	return c.reconcileSessionTreeHibernations(ctx)
}

// RuntimeLoop runs the periodic background session-tree maintenance loop until ctx is canceled.
func (c *Component) RuntimeLoop(ctx context.Context) {
	c.sessionTreeRuntimeLoop(ctx)
}

// TurnSettled observes a settled turn on any session tree node.
func (c *Component) TurnSettled(ctx context.Context, machine, sid string) {
	c.sessionTreeTurnSettled(ctx, machine, sid)
}

// SessionsChanged processes a device session publication for the session tree.
func (c *Component) SessionsChanged(ctx context.Context, d assistantwire.DeviceSessions) {
	c.sessionTreeSessionsChanged(ctx, d)
}

// SyncFromTodoDone propagates Todo completion/reopen transitions to any bound SessionTree nodes.
func (c *Component) SyncFromTodoDone(ctx context.Context, todoID string, done bool) {
	c.syncSessionTreeFromTodoDone(ctx, todoID, done)
}

// BackfillOnStartup backfills observed session tree rows once at startup.
func (c *Component) BackfillOnStartup(ctx context.Context) {
	c.backfillSessionTreeOnStartup(ctx)
}

// RegisterRows registers observed session rows into the session tree, parents before children.
func (c *Component) RegisterRows(ctx context.Context, rows []proto.Session) error {
	return c.registerSessionTreeRows(ctx, rows)
}

// ResolveNode resolves a session tree node across the given machine IDs and aliases.
func (c *Component) ResolveNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	return c.resolveSessionTreeNode(ctx, session, machines...)
}

// Device returns the device record for machine when hub or devices are configured.
func (c *Component) Device(ctx context.Context, machine string) (assistantwire.Device, bool) {
	return c.sessionTreeDevice(ctx, machine)
}

// LiveSession returns the live session row for (machine, sid).
func (c *Component) LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return c.sessionTreeLiveSession(ctx, machine, sid)
}

// ResumeLauncher resolves the launcher for resuming handle on machine.
func (c *Component) ResumeLauncher(ctx context.Context, machine, handle string) (string, error) {
	return c.sessionTreeResumeLauncher(ctx, machine, handle)
}

// PrepareRegularResume applies session tree worktree and handover guards to an ordinary resume request.
func (c *Component) PrepareRegularResume(ctx context.Context, machine, id string, params map[string]any) error {
	return c.prepareRegularTreeResume(ctx, machine, id, params)
}

// RecordEvent assigns defaults if needed and persists a session tree event.
func (c *Component) RecordEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	return c.recordSessionTreeEvent(ctx, ev)
}

// ReferenceKey canonicalizes (machine, session) into a sessiontree.NodeKey.
func (c *Component) ReferenceKey(machine, session string) sessiontree.NodeKey {
	return c.referenceKey(machine, session)
}

// ReferenceRules resolves the session reference governance rules for (machine, session).
func (c *Component) ReferenceRules(ctx context.Context, machine, session string) (ReferenceRules, error) {
	return c.sessionReferenceRules(ctx, machine, session)
}

// ToolReferenceRules resolves the session reference governance rules for the MCP tool caller in ctx.
func (c *Component) ToolReferenceRules(ctx context.Context) (ReferenceRules, error) {
	return c.toolSessionReferenceRules(ctx)
}

// ReferenceError formats a ReferenceDecision refusal as a localized ReferenceDenial (or nil when allowed).
func (c *Component) ReferenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error {
	return c.referenceError(ctx, decision)
}

// CheckReference checks whether (fromMachine, fromSession) may perform action on (toMachine, toSession).
func (c *Component) CheckReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	return c.checkSessionReference(ctx, fromMachine, fromSession, toMachine, toSession, action)
}

// CheckToolReference checks whether the MCP tool caller in ctx may perform action on (toMachine, toSession).
func (c *Component) CheckToolReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	return c.checkToolSessionReference(ctx, toMachine, toSession, action)
}

// CheckTreeReportParent checks whether from may report to to as its tree parent.
func (c *Component) CheckTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	return c.checkTreeReportParent(ctx, from, to)
}

// RequireUngoverned denies a session that is governed by a session tree (unless it is the Main root).
func (c *Component) RequireUngoverned(ctx context.Context, machine, session string, decision sessiontree.ReferenceDecision) error {
	return c.requireUngovernedSession(ctx, machine, session, decision)
}

// LeadsProjectNode reports whether caller is the live Assistant conversation managing project node.
func (c *Component) LeadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	return c.leadsProjectNode(ctx, caller, node)
}

// RecordUserMentions records user-authored @session mentions as session tree reference grants.
func (c *Component) RecordUserMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	return c.recordUserSessionMentions(ctx, p)
}

// ToolTreeSpawn handles the agent-callable MCP tool `tree_spawn`.
func (c *Component) ToolTreeSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	return c.toolTreeSpawn(ctx, machine, session, args)
}

// ToolTreeReport handles the agent-callable MCP tool `tree_report`.
func (c *Component) ToolTreeReport(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (string, error) {
	return c.toolTreeReport(ctx, machine, session, args, now)
}

// ToolTreeAllowSiblings handles the agent-callable MCP tool `tree_allow_siblings`.
func (c *Component) ToolTreeAllowSiblings(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	return c.toolTreeAllowSiblings(ctx, machine, session, args)
}
