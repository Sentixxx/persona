// Package projects owns Persona's project catalog, project assignment rules and sorting,
// project manager lifecycle, and hierarchical session routing (including stateless triage).
// It is an application component of the assistant built on platform.Base and registered
// with the assistant's kernel through Module (kernel/seam).
//
//persona:layer application
package projects

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// FallbackTree exposes the in-memory session tree fallback store so the in-memory
// project fallback store can execute atomic filing updates while preserving the
// projectBook.mu -> sessionTreeBook.mu lock ordering.
type FallbackTree interface {
	// WithLock acquires the tree's mutex and invokes fn on its locked state.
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

// SessionTreeStore is the narrow subset of the session tree store that projects and routing call.
type SessionTreeStore interface {
	SessionTreeGet(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error)
	SessionTreeListAll(ctx context.Context, limit int) ([]proto.SessionTreeNode, error)
	SessionTreeAddEvent(ctx context.Context, ev proto.SessionTreeEvent) error
	SessionTreeObserveRegisteredSessions(ctx context.Context, machine string, sessions []string) error
	SessionTreePatchRuntime(ctx context.Context, patch proto.SessionTreeRuntimePatch, updatedAt time.Time, events ...proto.SessionTreeEvent) (proto.SessionTreeNode, error)
	SessionTreeClaimResume(ctx context.Context, node proto.SessionTreeNode, maxLive int, res ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error)
}

// SettingsView carries the subset of assistant settings that projects and session routing read.
type SettingsView struct {
	machineID            string
	mainMachineID        string
	mainRouteMachine     string
	main                 string
	backgroundSupervisor string
	leaders              []string
}

// NewSettingsView constructs a SettingsView from the assistant's settings fields.
func NewSettingsView(machineID, mainMachineID, mainRouteMachine, main, backgroundSupervisor string, leaders []string) SettingsView {
	return SettingsView{
		machineID:            machineID,
		mainMachineID:        mainMachineID,
		mainRouteMachine:     mainRouteMachine,
		main:                 main,
		backgroundSupervisor: backgroundSupervisor,
		leaders:              leaders,
	}
}

func (v SettingsView) supervisorConversation(session string) bool {
	return session != "" && (session == v.main || session == v.backgroundSupervisor || slices.Contains(v.leaders, session))
}

// FleetMachineView describes a machine's home directories as known to the fleet.
type FleetMachineView struct {
	id       string
	home     string
	homeReal string
}

// NewFleetMachineView constructs a FleetMachineView.
func NewFleetMachineView(id, home, homeReal string) FleetMachineView {
	return FleetMachineView{id: id, home: home, homeReal: homeReal}
}

// DirectionView is a snapshot of one direction's routing metadata.
type DirectionView struct {
	name      string
	machineID string
	outside   bool
}

// NewDirectionView constructs a DirectionView.
func NewDirectionView(name, machineID string, outside bool) DirectionView {
	return DirectionView{name: name, machineID: machineID, outside: outside}
}

// LeaderDirectionView holds resolved display and metadata for an active leader direction.
type LeaderDirectionView struct {
	name      string
	machineID string
	project   string
	notes     string
	ended     bool
	hasRecord bool
}

// NewLeaderDirectionView constructs a LeaderDirectionView.
func NewLeaderDirectionView(name, machineID, project, notes string, ended, hasRecord bool) LeaderDirectionView {
	return LeaderDirectionView{
		name:      name,
		machineID: machineID,
		project:   project,
		notes:     notes,
		ended:     ended,
		hasRecord: hasRecord,
	}
}

// DirectionFilingView is one owner-filed session direction override.
type DirectionFilingView struct {
	direction string
	live      bool
}

// NewDirectionFilingView constructs a DirectionFilingView.
func NewDirectionFilingView(direction string, live bool) DirectionFilingView {
	return DirectionFilingView{direction: direction, live: live}
}

// LegacyDirectionFiling is one legacy direction_sessions entry imported during migration.
type LegacyDirectionFiling struct {
	key       string
	direction string
	at        time.Time
	changedAt time.Time
	live      bool
}

// NewLegacyDirectionFiling constructs a LegacyDirectionFiling.
func NewLegacyDirectionFiling(key, direction string, at, changedAt time.Time, live bool) LegacyDirectionFiling {
	return LegacyDirectionFiling{
		key:       key,
		direction: direction,
		at:        at,
		changedAt: changedAt,
		live:      live,
	}
}

// OriginRecord describes the origin of an assistant conversation.
type OriginRecord struct {
	origin      string
	machineID   string
	ref         string
	isRoutine   bool
	isAutomated bool
	isSpawned   bool
}

// NewOriginRecord constructs an OriginRecord.
func NewOriginRecord(origin, machineID, ref string, isRoutine, isAutomated, isSpawned bool) OriginRecord {
	return OriginRecord{
		origin:      origin,
		machineID:   machineID,
		ref:         ref,
		isRoutine:   isRoutine,
		isAutomated: isAutomated,
		isSpawned:   isSpawned,
	}
}

// TodoView holds the fields of a to-do item needed for project sorting and unsorted listings.
type TodoView struct {
	id        string
	title     string
	notes     string
	inboxItem string
	updatedAt time.Time
}

// NewTodoView constructs a TodoView.
func NewTodoView(id, title, notes, inboxItem string, updatedAt time.Time) TodoView {
	return TodoView{id: id, title: title, notes: notes, inboxItem: inboxItem, updatedAt: updatedAt}
}

// TaskView holds the fields of a scheduled task needed for session routing views.
type TaskView struct {
	id                 string
	label              string
	machineID          string
	executionMachineID string
	sessionID          string
	runSessionID       string
	lastSessionID      string
	cwd                string
	scheduleSummary    string
	enabled            bool
	lastStatus         string
	lastRun            time.Time
}

// NewTaskView constructs a TaskView.
func NewTaskView(id, label, machineID, executionMachineID, sessionID, runSessionID, lastSessionID, cwd, scheduleSummary string, enabled bool, lastStatus string, lastRun time.Time) TaskView {
	return TaskView{
		id:                 id,
		label:              label,
		machineID:          machineID,
		executionMachineID: executionMachineID,
		sessionID:          sessionID,
		runSessionID:       runSessionID,
		lastSessionID:      lastSessionID,
		cwd:                cwd,
		scheduleSummary:    scheduleSummary,
		enabled:            enabled,
		lastStatus:         lastStatus,
		lastRun:            lastRun,
	}
}

// InboxItemView holds the fields of an inbox item needed for project projection and sorting.
type InboxItemView struct {
	id              string
	title           string
	summary         string
	source          string
	sender          string
	preview         string
	mailFromEmail   string
	conversationID  string
	connectorThread string
	connectorURL    string
	externalPath    []assistantwire.ExternalRef
	updatedAt       time.Time
	parentKind      string
	parentID        string
}

// NewInboxItemView constructs an InboxItemView.
func NewInboxItemView(id, title, summary, source, sender, preview, mailFromEmail, conversationID, connectorThread, connectorURL string, externalPath []assistantwire.ExternalRef, updatedAt time.Time, parentKind, parentID string) *InboxItemView {
	return &InboxItemView{
		id:              id,
		title:           title,
		summary:         summary,
		source:          source,
		sender:          sender,
		preview:         preview,
		mailFromEmail:   mailFromEmail,
		conversationID:  conversationID,
		connectorThread: connectorThread,
		connectorURL:    connectorURL,
		externalPath:    externalPath,
		updatedAt:       updatedAt,
		parentKind:      parentKind,
		parentID:        parentID,
	}
}

// ReportTargetView is the resolved delivery destination for a session tree child report.
type ReportTargetView struct {
	machineID string
	sessionID string
	routed    bool
	project   assistantwire.ProjectEffective
}

// NewReportTargetView constructs a ReportTargetView.
func NewReportTargetView(machineID, sessionID string, routed bool, project assistantwire.ProjectEffective) ReportTargetView {
	return ReportTargetView{machineID: machineID, sessionID: sessionID, routed: routed, project: project}
}

// Host is what the projects component takes from the assistant Service: platform.Base
// plus narrow ports for session tree, execution pools, leaders/directions, todos/tasks,
// inbox, models, and delivery.
type Host interface {
	platform.Base

	HasHub() bool
	RunningContext() (context.Context, bool)

	// Session tree
	FallbackTree() FallbackTree
	FallbackSessionTreeNodes() ([]proto.SessionTreeNode, bool)
	SessionTreeStore() SessionTreeStore
	WithSessionTreeLifecycle(fn func() error) error
	BroadcastSessionTreeChanged(ctx context.Context)
	RegisterSessionTreeRows(ctx context.Context, rows []proto.Session) error
	ResolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error)
	SessionTreeResume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error)
	SessionTreeRuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig
	SessionTreeDevice(ctx context.Context, machine string) (assistantwire.Device, bool)
	SessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	SyncSessionTreeFoldLink(node proto.SessionTreeNode)
	RecordSessionTreeEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent
	CheckToolSessionReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error
	CheckTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error
	ReferenceKey(machine, session string) sessiontree.NodeKey
	LeadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool
	RecordUserSessionMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error

	// Settings, machines, fleet, and conversations
	Settings(ctx context.Context) SettingsView
	SettingsLastGood(ctx context.Context) (SettingsView, error)
	SettingsChanged(ctx context.Context)
	SnapshotStale()
	Canonical(machine string) string
	PhysicalSameMachine(a, b string) bool
	ResolvePhysicalMachine(machine string) (string, []string)
	MachineName(id string) string
	HiddenAgentHome(ctx context.Context, machine string) string
	ExcludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool
	ExcludedByContextDirFilterOn(ctx context.Context, machine, hintHome, hintHomeReal string, sess proto.Session) bool
	FleetShownSessions() map[string][]proto.Session
	FleetMachines() []FleetMachineView
	FleetMachine(id string) (FleetMachineView, bool)
	IsFleetAssistantSession(machine string, sess proto.Session) bool
	NodeSession(machine, id string) (proto.Session, bool)
	NodeSessions(machine string) []proto.Session
	DecoratedSession(machine, sid string) (proto.Session, bool)
	SessionsMuted(ctx context.Context, machine string) ([]proto.Session, map[string]bool, error)
	FirstMessage(ctx context.Context, machine, id string) (string, bool)
	ConversationTitles() map[string]string

	// Execution pools, models, and knowledge base
	EffectiveExecutionPools(ctx context.Context) []proto.ExecutionPoolConfig
	LookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool)
	ResolveProjectPlacement(ctx context.Context, projectOrPath string) (*proto.ProjectRoute, []string)
	ResolveModel(ctx context.Context, id string) (assistantwire.ModelBinding, error)
	ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool
	APIPoolClient(ctx context.Context, poolID, purpose, operation string) (*ai.Client, ai.Config, string, bool)
	PurposeModelFor(id, operation string) *ai.Client
	KBGet(ctx context.Context) (*kb.Engine, error)

	// Leaders, directions, and legacy filings
	DirectionSnapshot(ctx context.Context, id string) (DirectionView, bool, error)
	UniqueProjectLeaders(ctx context.Context, active map[string]bool) map[string]string
	LeaderDirections(ctx context.Context, ids []string) map[string]LeaderDirectionView
	RegisterLeaderWithStore(ctx context.Context, id, dropOld, name, machine string,
		persist func(ctx context.Context, st platform.Store, values map[string]any) error,
	) error
	DirectionSessionFilings(ctx context.Context) (map[[2]string]DirectionFilingView, error)
	WithLegacyDirectionFilingsLock(fn func() error) error
	ReadLegacyDirectionFilings(ctx context.Context) (map[string]LegacyDirectionFiling, error)
	DirectionOriginRecords(ctx context.Context) (map[string]OriginRecord, error)
	SessionInboxOrigin(ctx context.Context, machine, session string, aliases []string) (string, error)
	DirectionsSoon()
	LeaderNames(ctx context.Context, ids []string) map[string]string
	LeaderPoolMachine(ctx context.Context, settings assistantwire.LeaderSettings) string
	LeaderSessionBacked(ctx context.Context, machine, handle string) bool
	LeaderSessionGone(ctx context.Context, machine, sid string) bool
	ConfirmLeaderStart(ctx context.Context, machine, sid string) error
	StartLeaderConversation(ctx context.Context, lead string, settings assistantwire.LeaderSettings, machine, cwd, startID, resumeID, text string) (proto.Session, any, error)
	RecordLeaderSession(ctx context.Context, id string, sess proto.Session, pin any) error
	MakeDirection(ctx context.Context, id, project, newProject, title string) (leaderView any, name, viewTitle string, err error)
	SetCurrentDirectionNotes(ctx context.Context, id, notes string) error
	SetDirectionName(ctx context.Context, id, name string) error
	SaveLeaderSettings(ctx context.Context, id string, settings *assistantwire.LeaderSettings) error
	UnpinDirection(ctx context.Context, id string) (bool, error)
	HandBackSupervision(ctx context.Context, id, target string) int
	UnsortedLeader(ctx context.Context) (*assistantwire.ProjectManager, *assistantwire.LeaderSettings, error)
	UpdateUnsortedLeader(w http.ResponseWriter, r *http.Request, settings *assistantwire.LeaderSettings)
	OpenUnsortedLeader(w http.ResponseWriter, r *http.Request)
	NewLeaderStartFailedErr(machine, session string) error
	ClassifyLeaderOpenError(err error) (status int, state assistantwire.ProjectManagerState, outErr error, ok bool)
	StartTimeout() time.Duration
	StartResultUnknown(err error) bool
	SendUnknown(err error) bool

	// Todos, tasks, inbox, and delivery
	TodosLoaded() bool
	ProjectSessionTodos(ctx context.Context, candidates map[[2]string][]string) (map[sessiontree.NodeKey]string, error)
	ProjectInboxTodo(ctx context.Context, itemID, connectorURL string) (string, error)
	TodoSummary(ctx context.Context, id string, preferDB bool) (TodoView, bool, error)
	MemoryTodoTexts() map[string][2]string
	OpenSupervisedSessionTodo(ctx context.Context, machine, sid string) (todoID, supervisor string, open bool)
	TaskLinkStore() (db.TaskLinkStore, bool)
	RoutedTasks(ctx context.Context) []TaskView
	ProjectInboxIDs() []string
	ProjectInboxItem(ctx context.Context, id string) (*InboxItemView, error)
	ResolveReportTarget(ctx context.Context, child proto.SessionTreeNode, wake bool) (ReportTargetView, error)
	DeliverChildReportEvent(ctx context.Context, parent sessiontree.NodeKey, child proto.SessionTreeNode, eventKind proto.SessionTreeEventKind, eventKey, text string) (durable bool, err error)
	SendAgentEventText(ctx context.Context, machine, session, onceID, text string) error
	RecheckRoutedQuestions(ctx context.Context, now time.Time)
}

// Component owns all project catalog, sorting, manager lifecycle, and session routing state.
type Component struct {
	host     Host
	projects ProjectBook
	sorting  projectSortBook
	routing  sessionRoutingBook
}

// New constructs a projects Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("projects.New", "the host is nil")
	}
	c := &Component{host: host}
	c.projects.tree = host.FallbackTree()
	return c
}

// Module registers the projects and session-routing HTTP routes through the assistant's kernel (kernel/seam).
// The zero Module has no component; only NewModule makes one.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a kernel seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("projects.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the projects module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("projects") }

// Register adds all project, project-rule, and session-routing routes through k. A zero Module is a defect.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("projects.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerProjectRoutes(k)
	m.comp.registerSessionRoutingRoutes(k)
}
