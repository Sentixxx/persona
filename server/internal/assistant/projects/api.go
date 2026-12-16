package projects

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// ProjectSortBatch is the page size used when scanning subjects for project sorting.
const ProjectSortBatch = projectSortBatch

// HideSessionTreeProjects is the context key that hides project manager nodes and project labels from session tree reads.
type HideSessionTreeProjects = hideSessionTreeProjects

// NewProjectSortKey constructs a sort queue key for the given subject kind and ID.
func NewProjectSortKey(kind, id string) ProjectSortKey {
	return ProjectSortKey{kind: kind, id: id}
}

// ProjectSortKey identifies one subject queued for project rule/model sorting.
type ProjectSortKey = projectSortKey

// CarryLegacyLeaderSettings preserves pre-pool leader launcher/model/effort across a save that keeps the same pool.
func CarryLegacyLeaderSettings(next, prev *assistantwire.LeaderSettings) {
	carryLegacyLeaderSettings(next, prev)
}

// NormalizeLeaderSettings validates and normalizes incoming leader settings.
func NormalizeLeaderSettings(in *assistantwire.LeaderSettings) (*assistantwire.LeaderSettings, error) {
	return normalizeLeaderSettings(in)
}

// ProjectAssignmentOrEmpty reads a subject's current project assignment, returning the zero value when absent.
func ProjectAssignmentOrEmpty(ctx context.Context, store ProjectStore, subject db.ProjectSubject) (assistantwire.ProjectAssignment, error) {
	return projectAssignmentOrEmpty(ctx, store, subject)
}

// RetiredProject reports whether p has been archived or merged.
func RetiredProject(p assistantwire.ProjectRecord) bool {
	return retiredProject(p)
}

// RoutingConfig returns the effective session routing configuration.
func (c *Component) RoutingConfig(ctx context.Context) SessionRoutingConfig {
	return c.sessionRoutingConfig(ctx)
}

// InvalidateSessionRouting drops cached session routing config so the next read reloads from store.
func (c *Component) InvalidateSessionRouting() {
	c.invalidateSessionRouting()
}

// CreateProjectWithManager creates a project and registers its manager direction/node.
func (c *Component) CreateProjectWithManager(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	return c.createProjectWithManager(ctx, p)
}

// ListProjects returns all projects enriched with live manager runtime status.
func (c *Component) ListProjects(ctx context.Context) ([]assistantwire.ProjectRecord, error) {
	if err := c.initializeProjectTree(ctx); err != nil {
		return nil, err
	}
	list, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []assistantwire.ProjectRecord{}, nil
	}
	for i := range list {
		list[i] = c.projectManagerRecord(ctx, list[i])
	}
	return list, nil
}

// CreateProject validates, creates, registers, syncs roles, queues sorting, broadcasts, and starts a new project's manager.
func (c *Component) CreateProject(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	return c.createProjectPipeline(ctx, p)
}

// UpdateProject validates, updates, syncs roles/name, queues sorting, and broadcasts changes for an existing project.
func (c *Component) UpdateProject(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	return c.updateProjectPipeline(ctx, p)
}

// NewSessionRoutingSnapshot builds a snapshot of routing config, leaders, filings, origins, and triage state.
func (c *Component) NewSessionRoutingSnapshot(ctx context.Context) *SessionRoutingSnapshot {
	return c.newSessionRoutingSnapshot(ctx)
}

// SessionRoutingInventory builds device session inventories and populates snap's effective project routes.
func (c *Component) SessionRoutingInventory(ctx context.Context, snap *SessionRoutingSnapshot, devices []assistantwire.Device) []RoutingDeviceSessions {
	return c.sessionRoutingInventory(ctx, snap, devices)
}

// ResolveSessionRouteWith resolves a session's route against a preloaded routing snapshot.
func (c *Component) ResolveSessionRouteWith(ctx context.Context, snap *SessionRoutingSnapshot, machine, hintHome, hintHomeReal string, sess proto.Session) SessionRouteResolution {
	return c.resolveSessionRouteWith(ctx, snap, machine, hintHome, hintHomeReal, sess)
}

// RoutedPoolForWork returns the default node execution pool routed for work in cwd on machine.
func (c *Component) RoutedPoolForWork(ctx context.Context, machine, cwd, explicitPool string) string {
	return c.routedPoolForWork(ctx, machine, cwd, explicitPool)
}

// ScheduleSessionRoutingTriage enqueues asynchronous Level-1.5/Level-2 triage for a session.
func (c *Component) ScheduleSessionRoutingTriage(machine string, sess proto.Session) {
	c.scheduleSessionRoutingTriage(machine, sess)
}

// SortSessionForRouting runs an immediate on-demand project classification for an unsorted
// session before a delivery falls back to the General Master.
func (c *Component) SortSessionForRouting(ctx context.Context, machine, sessionID, extraContext string) bool {
	return c.sortSessionForRouting(ctx, machine, sessionID, extraContext)
}

// ActivateProject resumes or starts the project's bound manager session tree node.
func (c *Component) ActivateProject(ctx context.Context, p assistantwire.ProjectRecord) (proto.SessionTreeNode, error) {
	return c.activateProject(ctx, p)
}

// DeliverProjectReport delivers a recorded child report event to its closest project manager.
func (c *Component) DeliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	return c.deliverProjectReport(ctx, child, ev, text)
}

// EffectiveProject resolves the effective project for a subject given its own stored assignment.
func (c *Component) EffectiveProject(ctx context.Context, store ProjectStore, subject db.ProjectSubject, own assistantwire.ProjectAssignment) (*assistantwire.ProjectEffective, error) {
	return c.effectiveProject(ctx, store, subject, own)
}

// ImportProjects imports legacy session routing projects and direction filings once.
func (c *Component) ImportProjects(ctx context.Context) error {
	return c.importProjects(ctx)
}

// ProjectEventRuntime resolves a project node target to its active runtime machine and session handle.
func (c *Component) ProjectEventRuntime(ctx context.Context, machine, session string) (string, string, error) {
	return c.projectEventRuntime(ctx, machine, session)
}

// ProjectLiveSessions fills gaps in a request's session list from published and local node rows.
func (c *Component) ProjectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	return c.projectLiveSessions(sessions, complete)
}

// ProjectManagerBinding returns the project bound to direction or handle id, or zero if none.
func (c *Component) ProjectManagerBinding(ctx context.Context, id string) (assistantwire.ProjectRecord, error) {
	return c.projectManagerBinding(ctx, id)
}

// ProjectManagerHandback chooses the fallback direction for a retired project manager.
func (c *Component) ProjectManagerHandback(ctx context.Context, p assistantwire.ProjectRecord, cfg SettingsView) string {
	return c.projectManagerHandback(ctx, p, cfg)
}

// ProjectManagerReachable reports whether machine is currently reachable for a project manager.
func (c *Component) ProjectManagerReachable(ctx context.Context, machine string) bool {
	return c.projectManagerReachable(ctx, machine)
}

// ProjectManagerRecord enriches p with live manager runtime status.
func (c *Component) ProjectManagerRecord(ctx context.Context, p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	return c.projectManagerRecord(ctx, p)
}

// ProjectReportDestination finds the effective project manager destination for a child session node.
func (c *Component) ProjectReportDestination(ctx context.Context, child proto.SessionTreeNode) (assistantwire.ProjectEffective, error) {
	return c.projectReportDestination(ctx, child)
}

// ProjectSessionNode resolves a session's node across canonical and alias machine IDs.
func (c *Component) ProjectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return c.projectSessionNode(ctx, machine, session)
}

// ProjectSubject canonicalizes a subject kind/id into a db.ProjectSubject.
func (c *Component) ProjectSubject(kind, id string) (db.ProjectSubject, error) {
	return c.projectSubject(kind, id)
}

// LeaderProjectID is the id of the active project the session manages, and whether it manages one. The id is ""
// when the session manages a project node that no stored project anchors.
func (c *Component) LeaderProjectID(ctx context.Context, machine, session string) (string, bool) {
	return c.activeLeaderProject(ctx, sessiontree.NodeKey{
		MachineID: c.host.Canonical(strings.TrimSpace(machine)),
		SessionID: strings.TrimSpace(session),
	})
}

// ProjectToolRefusal checks whether a session inside a project may invoke tool directly.
func (c *Component) ProjectToolRefusal(ctx context.Context, machine, session, tool string) error {
	return c.projectToolRefusal(ctx, machine, session, tool)
}

// IsActiveProjectLeader reports whether (machine, session) is the active leader of any non-retired project.
func (c *Component) IsActiveProjectLeader(ctx context.Context, machine, session string) bool {
	return c.isActiveProjectLeader(ctx, sessiontree.NodeKey{
		MachineID: c.host.Canonical(strings.TrimSpace(machine)),
		SessionID: strings.TrimSpace(session),
	})
}

// QueueProjectSessions queues live session rows for asynchronous project rule sorting.
func (c *Component) QueueProjectSessions(d assistantwire.DeviceSessions) {
	c.queueProjectSessions(d)
}

// QueueProjectSort enqueues subjects or full-catalog rescans for asynchronous project sorting.
func (c *Component) QueueProjectSort(subjects map[ProjectSortKey]proto.Session, projects, rules bool) {
	c.queueProjectSort(subjects, projects, rules)
}

// QueueProjectTodo queues a to-do ID for asynchronous project sorting.
func (c *Component) QueueProjectTodo(id string) {
	c.queueProjectTodo(id)
}

// ReconcileProjectManagers ensures every active project has a registered manager identity.
func (c *Component) ReconcileProjectManagers(ctx context.Context) error {
	return c.reconcileProjectManagers(ctx)
}

// ReconcileRetiredProjectManagers retires managers of archived/merged projects.
func (c *Component) ReconcileRetiredProjectManagers(ctx context.Context) {
	c.reconcileRetiredProjectManagers(ctx)
}

// RecordProjectSupervisorReport records and delivers a supervisor report event for a project session.
func (c *Component) RecordProjectSupervisorReport(ctx context.Context, node proto.SessionTreeNode, project assistantwire.ProjectEffective,
	kind, text string, evidence []string, now time.Time,
) (proto.SessionTreeEvent, error) {
	return c.recordProjectSupervisorReport(ctx, node, project, kind, text, evidence, now)
}

// RefuseBoundProjectManager returns an error when id is bound as a project manager.
func (c *Component) RefuseBoundProjectManager(ctx context.Context, id string) error {
	return c.refuseBoundProjectManager(ctx, id)
}

// RepairProjectRouting reconciles legacy session routing settings with the project tree store.
func (c *Component) RepairProjectRouting(ctx context.Context) error {
	return c.repairProjectRouting(ctx)
}

// ResumeProjectManager resumes or launches the backing conversation for a project session tree node.
func (c *Component) ResumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return c.resumeProjectManager(ctx, node)
}

// SessionTreeProjects computes the project membership map for session tree nodes and live sessions.
func (c *Component) SessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	return c.sessionTreeProjects(ctx, nodes, false, live)
}

// WriteLeaderOpenError writes a structured manager-state HTTP error when err is a known leader open failure.
func (c *Component) WriteLeaderOpenError(w http.ResponseWriter, err error) bool {
	return c.writeLeaderOpenError(w, err)
}

// WriteProjectStoreError writes the HTTP error response for a project store failure.
func (c *Component) WriteProjectStoreError(w http.ResponseWriter, err error) {
	c.writeProjectStoreError(w, err)
}
