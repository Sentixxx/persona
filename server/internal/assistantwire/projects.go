package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	RouteProjectList          = "GET /api/v1/projects"
	RouteProjectCreate        = "POST /api/v1/projects"
	RouteProjectGet           = "GET /api/v1/projects/{id}"
	RouteProjectUpdate        = "PUT /api/v1/projects/{id}"
	RouteProjectArchive       = "POST /api/v1/projects/{id}/archive"
	RouteProjectMembers       = "GET /api/v1/projects/{id}/members"
	RouteProjectUnsorted      = "GET /api/v1/projects/unsorted"
	RouteProjectAssignmentGet = "GET /api/v1/projects/assignments"
	RouteProjectAssign        = "PUT /api/v1/projects/assignments"

	ProjectLimit = 128
)

func init() {
	Routes = append(Routes, RouteProjectList, RouteProjectCreate, RouteProjectGet, RouteProjectUpdate,
		RouteProjectArchive, RouteProjectMembers, RouteProjectUnsorted, RouteProjectAssignmentGet, RouteProjectAssign)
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
	DefaultPool       string                 `json:"default_pool,omitempty"`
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

type ProjectRecord struct {
	ProjectSpec
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProjectAssignment is the single recorded filing decision for a subject.
type ProjectAssignment struct {
	Candidates  []ProjectID      `json:"candidates,omitempty"`
	SubjectKind string           `json:"subject_kind"`
	SubjectID   ProjectSubjectID `json:"subject_id"`
	ProjectID   ProjectID        `json:"project_id"`
	State       string           `json:"state"`
	Source      string           `json:"source"`
	Locked      bool             `json:"locked"`
	Confidence  float64          `json:"confidence"`
	Reason      string           `json:"reason,omitempty"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

// ProjectAssignmentChange carries the decision and whether storage needs an event.
type ProjectAssignmentChange struct {
	Assignment ProjectAssignment
	Changed    bool
}

type ProjectAssignmentPage struct {
	Assignments []ProjectAssignment `json:"assignments"`
	NextCursor  string              `json:"next_cursor,omitempty"`
}

// ProjectSortInput carries the evidence the manager collected for one subject.
type ProjectSortInput struct {
	Kind     string
	Root     ProjectID
	Todos    []ProjectID
	Master   string
	Bindings []ProjectID
	Repos    []string
	Machine  string
	Folder   string
	Home     string
	HomeReal string
	Title    string
	At       time.Time
}
