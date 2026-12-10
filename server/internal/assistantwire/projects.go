package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	RouteProjectList              = "GET /api/v1/projects"
	RouteProjectCreate            = "POST /api/v1/projects"
	RouteProjectGet               = "GET /api/v1/projects/{id}"
	RouteProjectManagerOpen       = "POST /api/v1/projects/{id}/manager/open"
	RouteProjectMessage           = "POST /api/v1/projects/{id}/messages"
	RouteProjectUpdate            = "PUT /api/v1/projects/{id}"
	RouteProjectArchive           = "POST /api/v1/projects/{id}/archive"
	RouteProjectMembers           = "GET /api/v1/projects/{id}/members"
	RouteProjectSortAll           = "POST /api/v1/projects/sort-all"
	RouteProjectUnsorted          = "GET /api/v1/projects/unsorted"
	RouteProjectAssignmentGet     = "GET /api/v1/projects/assignments"
	RouteProjectSuggestionConfirm = "POST /api/v1/projects/suggestions/{subject_kind}/{subject_id}/confirm"
	RouteProjectSuggestionDismiss = "POST /api/v1/projects/suggestions/{subject_kind}/{subject_id}/dismiss"
	RouteProjectAssign            = "PUT /api/v1/projects/assignments"

	RouteProjectWorkspaces     = "GET /api/v1/projects/workspaces/list"
	RouteProjectWorkspace      = "GET /api/v1/projects/{id}/workspace"
	RouteProjectIssueCreate    = "POST /api/v1/projects/{id}/issues"
	RouteProjectIssueUpdate    = "PATCH /api/v1/projects/{id}/issues/{issue_id}"
	RouteProjectIssueDelete    = "DELETE /api/v1/projects/{id}/issues/{issue_id}"
	RouteProjectIssueAssign    = "POST /api/v1/projects/{id}/issues/{issue_id}/assign"
	RouteProjectIssueComment   = "POST /api/v1/projects/{id}/issues/{issue_id}/comment"
	RouteProjectSessionMove    = "POST /api/v1/projects/{id}/sessions/{mid}/{sid}/move"
	RouteProjectSessionPromote = "POST /api/v1/projects/{id}/sessions/{mid}/{sid}/promote"

	ProjectLimit = 128
)

func init() {
	Routes = append(Routes, RouteProjectWorkspaces, RouteProjectWorkspace, RouteProjectIssueCreate,
		RouteProjectIssueUpdate, RouteProjectIssueDelete, RouteProjectIssueAssign, RouteProjectIssueComment,
		RouteProjectSessionMove, RouteProjectSessionPromote)
	Routes = append(Routes, RouteProjectList, RouteProjectCreate, RouteProjectGet, RouteProjectUpdate, RouteProjectMessage, RouteProjectManagerOpen,
		RouteProjectArchive, RouteProjectMembers, RouteProjectUnsorted, RouteProjectAssignmentGet, RouteProjectAssign, RouteProjectSortAll,
		RouteProjectSuggestionConfirm, RouteProjectSuggestionDismiss)
}

// ProjectID identifies a Project within its manager.
type ProjectID string

// ProjectSubjectID is the source-specific identity for an assignment's subject kind.
type ProjectSubjectID string

// ProjectSpec is the editable description of an abstract Project.
type ProjectSpec struct {
	ID                ProjectID              `json:"id"`
	Name              string                 `json:"name"`
	Aliases           []string               `json:"aliases,omitempty"`
	Description       string                 `json:"description,omitempty"`
	Scope             string                 `json:"scope,omitempty"`
	Status            string                 `json:"status"`
	MergedInto        ProjectID              `json:"merged_into,omitempty"`
	ParentID          ProjectID              `json:"parent_id,omitempty"`
	MasterDirectionID wireids.ConversationID `json:"master_direction_id,omitempty"`
	EscalationTargets []string               `json:"escalation_targets,omitempty"`
	ReportTo          []string               `json:"report_to,omitempty"`
	DefaultPool       string                 `json:"default_pool,omitempty"`
	ManagerSettings   *LeaderSettings        `json:"manager_settings,omitempty"`
	KBSlug            string                 `json:"kb_slug,omitempty"`
	Signals           ProjectSignals         `json:"signals"`
}

type ProjectSignals struct {
	Priority     int             `json:"priority,omitempty"`
	Folders      []ProjectFolder `json:"folders,omitempty"`
	Repos        []string        `json:"repos,omitempty"`
	ExternalRefs []string        `json:"external_refs,omitempty"`
	Keywords     []string        `json:"keywords,omitempty"`
}

type ProjectFolder struct {
	MachineID wireids.MachineID `json:"machine_id"`
	Pattern   string            `json:"pattern"`
}

type ProjectManagerState string

const (
	ProjectManagerRunning     ProjectManagerState = "running"
	ProjectManagerHibernated  ProjectManagerState = "hibernated"
	ProjectManagerNotStarted  ProjectManagerState = "not_started"
	ProjectManagerNeedsDevice ProjectManagerState = "needs_device"
	ProjectManagerOffline     ProjectManagerState = "offline"
)

type ProjectManager struct {
	DirectionID wireids.ConversationID `json:"direction_id"`
	Name        string                 `json:"name"`
	MachineID   wireids.MachineID      `json:"machine_id"`
	SessionID   wireids.SessionID      `json:"session_id"`
	State       ProjectManagerState    `json:"state"`
}

// LeaderSettings is where and on what a routing leader's conversation runs: the execution pool (none: the
// assistant's supervisor pool, then the main chat's, then the supervisor's model configuration), an optional computer
// pin and the working directory.
type LeaderSettings struct {
	PoolID    proto.ExecutionPoolID `json:"pool_id,omitempty"`
	MachineID wireids.MachineID     `json:"machine_id,omitempty"`
	Cwd       string                `json:"cwd,omitempty"`
	// Launcher, Model and Effort are read only: what a leader saved before pools. They are still honored (the model and
	// effort as the pool resolve's override, the launcher while no pool applies) and are kept on a save that leaves the
	// pool as it was; a save that changes the pool drops them. A save never sets them.
	Launcher string `json:"launcher,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

type ProjectRecord struct {
	ProjectSpec
	Manager          *ProjectManager   `json:"manager,omitempty"`
	NodeKey          string            `json:"node_key,omitempty"`
	PendingParentID  ProjectID         `json:"pending_parent_id,omitempty"`
	ManagerSessionID wireids.SessionID `json:"manager_session_id,omitempty"`
	Revision         int64             `json:"revision"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// ProjectAssignment is the single recorded filing decision for a subject.
type ProjectAssignment struct {
	NodeKey           string              `json:"node_key,omitempty"`
	Candidates        []ProjectID         `json:"candidates,omitempty"`
	SubjectKind       string              `json:"subject_kind"`
	SubjectID         ProjectSubjectID    `json:"subject_id"`
	ProjectID         ProjectID           `json:"project_id"`
	State             string              `json:"state"`
	Source            string              `json:"source"`
	Locked            bool                `json:"locked"`
	SuggestionActions bool                `json:"suggestion_actions,omitempty"`
	PendingMove       bool                `json:"pending_move,omitempty"`
	Confidence        float64             `json:"confidence"`
	Reason            string              `json:"reason,omitempty"`
	UpdatedAt         time.Time           `json:"updated_at"`
	EffectiveProject  *ProjectEffective   `json:"effective_project,omitempty"`
	Title             string              `json:"title,omitempty"`
	Older             bool                `json:"older,omitempty"`
	Children          []ProjectAssignment `json:"children,omitempty"`
}

// ProjectAssignmentChange carries the decision and whether storage needs an event.
type ProjectAssignmentChange struct {
	Assignment ProjectAssignment
	Changed    bool
}

type ProjectAssignmentPage struct {
	Assignments     []ProjectAssignment `json:"assignments"`
	NextCursor      string              `json:"next_cursor,omitempty"`
	Manager         *ProjectManager     `json:"manager,omitempty"`
	ManagerSettings *LeaderSettings     `json:"manager_settings,omitempty"`
}

type ProjectSortMove struct {
	SubjectKind string           `json:"subject_kind"`
	SubjectID   ProjectSubjectID `json:"subject_id"`
	Title       string           `json:"title,omitempty"`
	From        ProjectID        `json:"from"`
	To          ProjectID        `json:"to"`
	RuleID      ProjectRuleID    `json:"rule_id,omitempty"`
	Reason      string           `json:"reason"`
}

type ProjectSortResult struct {
	Scanned int               `json:"scanned"`
	Moved   int               `json:"moved"`
	Moves   []ProjectSortMove `json:"moves"`
}
