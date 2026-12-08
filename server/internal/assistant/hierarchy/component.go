package hierarchy

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Store is the persistence contract for the session tree (satisfied by Postgres *db.Store and the in-memory fallback).
type Store interface {
	SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error)
	SessionTreeSetReferenceAllowlist(context.Context, sessiontree.NodeKey, sessiontree.NodeKey, []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error)
	SessionTreeRecordUserReferences(context.Context, sessiontree.NodeKey, string, []sessiontree.NodeKey) error
	SessionTreeUpsertRoot(context.Context, proto.SessionTreeRootRequest, ...bool) (proto.SessionTreeNode, error)
	SessionTreeCreateRoot(context.Context, proto.SessionTreeRootRequest, bool) (proto.SessionTreeNode, error)
	SessionTreeUpdatePolicy(context.Context, sessiontree.NodeKey, *proto.SessionTreePolicy, bool, time.Time) (proto.SessionTreeNode, error)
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

// Host is what the hierarchy component takes from the assistant Service: platform.Base
// plus narrow ports for nodegraph, settings, fleet, execution pools, worktrees, todos,
// supervision signals, and tool/reference/diff delegations.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	HasRuntime() bool

	// Broadcast, settings, and caller context
	BroadcastSessionTreeChanged(ctx context.Context)
	SessionTreeRuntimeSetting(ctx context.Context) *proto.SessionTreeRuntimeConfig
	SaveSessionTreeRuntimeSetting(ctx context.Context, cfg proto.SessionTreeRuntimeConfig) error
	ToolCaller(ctx context.Context) (machine, conversation string)
	IsAgentToolSurface(ctx context.Context) bool
	ToolClock(ctx context.Context) time.Time

	// Machines, fleet, and context filter
	Canonical(machine string) string
	ReferenceMachine(machine string) string
	PhysicalAliases(machine string) []string
	ResolvePhysicalMachine(machine string) (string, []string)
	FleetMachineIDs() []string
	DecoratedSessions(machine string) []proto.Session
	DecoratedSession(machine, sid string) (proto.Session, bool)
	NodeSession(machine, id string) (proto.Session, bool)
	FleetShownSessions() map[string][]proto.Session
	SyncFoldLink(node proto.SessionTreeNode)
	ExcludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool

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
	LocalTabName(prompt string) string

	// Tools, guards, references, diff, continuation, and startup tracking
	CheckTreeSpawnGuards(ctx context.Context, machine, handle, session string) error
	AllowUpReport(machine, session string, now time.Time) (ok bool, limit int, windowMinutes int)
	RecheckRoutedQuestions(ctx context.Context, now time.Time)
	CheckSpawnParent(ctx context.Context, callerMachine, callerSession, parentMachine, parentSession string) (inTree bool, err error)
	CheckTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error
	ReferenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error
	ComputeWorktreeDiff(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeDiffSummary, error)
	EnsureContinuationFence(ctx context.Context, next proto.SessionTreeNode) error
	IsLegacyCommittedContinuation(ctx context.Context, next proto.SessionTreeNode) bool
	DispatchContinuation(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error)
	ContinuationStartParams(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error)
	RecordSessionStarted(machine, session string, at time.Time)

	// Todos, supervision signals, feed, and relay wakeups
	CreateTodoForNode(ctx context.Context, title, description, fallbackID string) (string, error)
	BindNodeTodo(ctx context.Context, node proto.SessionTreeNode)
	UpdateNodeTodo(context.Context, string, func() (proto.SessionTreeNode, error)) (proto.SessionTreeNode, error)
	UnbindNodeTodo(ctx context.Context, todoID, mid, sid string)
	SyncTodoFromNodeState(ctx context.Context, node proto.SessionTreeNode)
	IsTodoActivelySupervised(todoID string) bool
	EmitTreeSuperviseSignal(ctx context.Context, child proto.SessionTreeNode, parent sessiontree.NodeKey, ev proto.SessionTreeEvent, reportKind, detail string)
	AppendReportFeed(ctx context.Context, parentSessionID, ref, kind, text string, evidence []string) error
	WakeFailureTargets(ctx context.Context, child proto.SessionTreeNode, detail string)
}

// Component owns session tree topology, fallback storage, lifecycle lock, HTTP routes, and tree_spawn/tree_report.
type Component struct {
	host           Host
	book           sessionTreeBook
	mu             sync.Mutex
	lifecycle      sync.Mutex
	configOverride *proto.SessionTreeRuntimeConfig
}

// New constructs a hierarchy Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("hierarchy.New", "the host is nil")
	}
	return &Component{
		host: host,
		book: sessionTreeBook{graph: host.Graph()},
	}
}

// Module registers session tree HTTP routes, tree_spawn/tree_report tools, ConnParent constraint, and graph subscriber.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("hierarchy.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the hierarchy module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("hierarchy") }

// Register adds session tree HTTP routes, tree_spawn/tree_report tools, ConnParent constraint, and graph subscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("hierarchy.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerRoutes(k)
	m.comp.registerTools(k)
	k.GraphConstraint(parentGraphConstraint{})
	k.GraphSubscriber(hierarchyGraphSubscriber{comp: m.comp})
}

// BindGraphHooks installs the component's ConnParent constraint and GraphSubscriber directly on sink.
func (c *Component) BindGraphHooks(sink nodegraph.HookSink) {
	if sink == nil {
		return
	}
	sink.RegisterConstraint(parentGraphConstraint{})
	sink.RegisterSubscriber(hierarchyGraphSubscriber{comp: c})
}
