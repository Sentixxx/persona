// Package sessiontreecomp owns Persona's session tree runtime, in-memory fallback store,
// HTTP routes, launch/resume/hibernation/retry/handover orchestration, session reference
// governance, observed-session registration, and tree MCP tools.
// It is an application component of the assistant built on platform.Base and registered
// with the assistant's kernel through Module (kernel/seam).
//
//persona:layer application
package sessiontreecomp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Store is the persistence contract for the session tree (satisfied by Postgres *db.Store and the in-memory fallback).
type Store interface {
	SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error)
	SessionTreeSetReferenceAllowlist(context.Context, sessiontree.NodeKey, sessiontree.NodeKey, []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error)
	SessionTreeRecordUserReferences(context.Context, sessiontree.NodeKey, string, []sessiontree.NodeKey) error
	SessionTreeUpsertRoot(context.Context, proto.SessionTreeRootRequest, ...bool) (proto.SessionTreeNode, error)
	SessionTreeSpawnChild(context.Context, proto.SessionTreeSpawnRequest, ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error)
	SessionTreeClaimResume(context.Context, proto.SessionTreeNode, int, ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error)
	SessionTreeLaunches(context.Context, assistantwire.SessionTreeOperationID) ([]assistantwire.SessionTreeLaunchOperation, error)
	SessionTreeDispatchLaunch(context.Context, assistantwire.SessionTreeLaunchOperation, time.Time, proto.SessionWorkspaceBinding, ...json.RawMessage) error
	SessionTreeFinishLaunch(context.Context, assistantwire.SessionTreeLaunchOperation, string, string) (proto.SessionTreeNode, error)
	SessionTreeBriefs(context.Context, string) ([]assistantwire.SessionTreeBrief, error)
	SessionTreeDeleteBrief(context.Context, string, string) error
	SessionTreeAddEvent(context.Context, proto.SessionTreeEvent) error
	SessionTreeReadEvents(context.Context, proto.EntityRef, proto.EntityRef, ...assistantwire.SessionTreeEventPage) ([]proto.SessionTreeEvent, int64, bool, error)
	SessionTreeGet(context.Context, string, string) (*proto.SessionTreeNode, error)
	SessionTreeGetByHandle(context.Context, string, string) (*proto.SessionTreeNode, error)
	SessionTreeObserveRegisteredSessions(context.Context, string, []string) error
	SessionTreeListByRoot(context.Context, string, string) ([]proto.SessionTreeNode, error)
	SessionTreeListRoots(context.Context, int) ([]proto.SessionTreeNode, error)
	SessionTreeListAll(context.Context, int) ([]proto.SessionTreeNode, error)
	SessionTreeListByTodo(context.Context, string) ([]proto.SessionTreeNode, error)
	SessionTreeUpdateState(context.Context, proto.SessionTreeStateRequest) (proto.SessionTreeNode, error)
	SessionTreePatchRuntime(context.Context, proto.SessionTreeRuntimePatch, time.Time, ...proto.SessionTreeEvent) (proto.SessionTreeNode, error)
	SessionTreeContinueNode(context.Context, string, string, time.Time, assistantwire.SessionTreeLaunchReservation, ...string) (proto.SessionTreeNode, error)
	SessionTreeUpdateConfig(context.Context, proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error)
	SessionTreeReparent(context.Context, proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error)
	SessionTreeCancelSubtree(context.Context, proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error)
}

// FallbackTree exposes the component's in-memory session tree fallback store so the in-memory
// project fallback store can execute atomic filing updates while preserving the
// ProjectBook.mu -> sessionTreeBook.mu lock ordering.
type FallbackTree interface {
	WithLock(fn func(tx FallbackTreeTx) error) error
}

// FallbackTreeTx is the mutable view of a locked FallbackTree passed to WithLock.
type FallbackTreeTx interface {
	Nodes() map[sessiontree.NodeKey]proto.SessionTreeNode
	SetNodes(nodes map[sessiontree.NodeKey]proto.SessionTreeNode)
	SetProjectRoot(root sessiontree.NodeKey)
	Ensure()
	RegisterFilingNode(key sessiontree.NodeKey, dormant bool) proto.SessionTreeNode
	Reparent(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error)
	NodeByHandle(machine, handle string) *proto.SessionTreeNode
	Below(key, parent sessiontree.NodeKey) bool
	AppendEvent(ev proto.SessionTreeEvent)
	FailPendingLaunches(key sessiontree.NodeKey)
	NewStaged(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) FallbackTree
}

// Host is what the sessiontreecomp component takes from the assistant Service: platform.Base
// plus narrow ports for settings, fleet/machines, projects, execution pools, worktrees, todos,
// supervision signals, and tool guards.
type Host interface {
	platform.Base

	HasHub() bool
	HasDevs() bool
	HasStoreFn() bool

	// Broadcast, settings, and caller context
	BroadcastSessionTreeChanged(ctx context.Context)
	SessionTreeRuntimeSetting(ctx context.Context) *proto.SessionTreeRuntimeConfig
	SaveSessionTreeRuntimeSetting(ctx context.Context, cfg proto.SessionTreeRuntimeConfig) error
	IsMainRootSession(ctx context.Context, machine, session string) bool
	ToolLanguage(ctx context.Context) string
	ToolCaller(ctx context.Context) (machine, conversation string)

	// Machines, fleet, subagents, archives, and directions
	Canonical(machine string) string
	ReferenceMachine(machine string) string
	PhysicalAliases(machine string) []string
	ResolvePhysicalMachine(machine string) (string, []string)
	FleetMachineIDs() []string
	DecoratedSessions(machine string) []proto.Session
	DecoratedSession(machine, sid string) (proto.Session, bool)
	NodeSession(machine, id string) (proto.Session, bool)
	NodeSessions(machine string) []proto.Session
	FleetShownSessions() map[string][]proto.Session
	SyncFoldLink(node proto.SessionTreeNode)
	EnsureSubagentsChecked(ctx context.Context, machine string, sessions []string)
	SubagentParentLinks(keys []sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey
	ExcludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool
	ArchiveSessions(ctx context.Context) ([]proto.Session, error)
	DirectionMachines(ctx context.Context) map[string]string

	// Projects (bridged through root so sibling components stay decoupled)
	InitializeProjectTree(ctx context.Context) error
	ProjectTreeRoot(ctx context.Context) (sessiontree.NodeKey, error)
	ProjectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error)
	ProjectLiveSessions(sessions []proto.Session, complete bool) []proto.Session
	KnownProjectSessions(ctx context.Context) ([]proto.Session, error)
	RegisterObservedSession(ctx context.Context, row proto.Session, parent sessiontree.NodeKey) (bool, error)
	SessionWorkerSupervisors(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error)
	ProjectManagerNodeKeys(ctx context.Context) (map[string]sessiontree.NodeKey, error)
	ReparentFiling(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error)
	ResumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error)
	DeliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool
	RoutedPoolForWork(ctx context.Context, machine, cwd, explicitPool string) string
	WithHideSessionTreeProjects(ctx context.Context) context.Context
	SessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject
	SessionTreeVisibleInputs(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session)
	SessionTreeVisibleAncestors(ancestors []proto.SessionTreeNode, root sessiontree.NodeKey) []proto.SessionTreeNode
	IsLeader(ctx context.Context, sessionID string) bool

	// Execution pools, models, worktree, and agent runtime helpers
	LookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool)
	ResolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error)
	ApplyModel(ctx context.Context, op string, params map[string]any) error
	AgentStartedHost(ctx context.Context, m assistantwire.Device, params map[string]any) error
	NewWorktreeOn(ctx context.Context, machine, base, branch, engineKind string, isolated bool) (path, outBranch string, err error)
	LauncherScopeErr(ctx context.Context, machine, launcher string) error
	StartTimeout() time.Duration
	StartResultUnknown(err error) bool
	SendUnknown(err error) bool
	RefusedWith(err error, code string) bool
	IsNoTerminalStopError(err error) bool
	LocalTabName(prompt string) string
	LatestTurnError(sess proto.Session) (errText, errKind, errCode string)
	RuntimeSessionBusy(sess proto.Session) bool

	// Tools, guards, mentions, and compact recovery
	CheckTreeSpawnGuards(ctx context.Context, machine, handle, session string) error
	AllowUpReport(machine, session string, now time.Time) (ok bool, limit int, windowMinutes int)
	ResolveA2ARef(ctx context.Context, machine, session string) (outMachine, outSession string)
	RecheckRoutedQuestions(ctx context.Context, now time.Time)
	CompactRecoveryExtra(ctx context.Context, machine, session string, remaining int) string

	// Todos, supervision signals, feed, and relay wakeups
	CreateTodoForNode(ctx context.Context, title, description, fallbackID string) (string, error)
	BindNodeTodo(ctx context.Context, node proto.SessionTreeNode)
	UnbindNodeTodo(ctx context.Context, todoID, mid, sid string)
	SyncTodoFromNodeState(ctx context.Context, node proto.SessionTreeNode)
	IsTodoActivelySupervised(todoID string) bool
	EmitTreeSuperviseSignal(ctx context.Context, child proto.SessionTreeNode, parent sessiontree.NodeKey, ev proto.SessionTreeEvent, reportKind, detail string)
	AppendReportFeed(ctx context.Context, parentSessionID, ref, kind, text string, evidence []string) error
	WakeFailureTargets(ctx context.Context, child proto.SessionTreeNode, detail string)
}

// Component owns all session tree fallback storage, runtime tracking, lifecycle orchestration,
// reference governance, registration, and MCP tool handlers.
type Component struct {
	host Host
	book sessionTreeBook
	rt   sessionTreeRuntimeBook
}

// New constructs a session tree Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("sessiontreecomp.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers all session-tree HTTP routes through the assistant's kernel (kernel/seam).
// The zero Module has no component; only NewModule makes one.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a kernel seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("sessiontreecomp.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the session tree module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("sessiontree") }

// Register adds all session-tree and session-reference HTTP routes through k. A zero Module is a defect.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("sessiontreecomp.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerSessionTreeRoutes(k)
}
