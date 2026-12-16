package assistantwire

import "time"

// Project streams are the second-level topic groups inside a Project ("Directions" in the apps): a project's manager
// keeps them, and each Issue (a to-do) may belong to one. They are separate from the project's manager conversation
// (ProjectSpec.MasterDirectionID) and from a to-do's direction_id, which name leader conversations.
const (
	RouteProjectStreamList   = "GET /api/v1/projects/{id}/streams"
	RouteProjectStreamCreate = "POST /api/v1/projects/{id}/streams"
	RouteProjectStreamUpdate = "PATCH /api/v1/projects/{id}/streams/{stream_id}"
	// RouteProjectStreamArchive archives a stream; its Issues fall back to the project's unfiled group.
	RouteProjectStreamArchive = "POST /api/v1/projects/{id}/streams/{stream_id}/archive"
	// RouteProjectIssueStream files an Issue under a stream ("" clears it).
	RouteProjectIssueStream = "PUT /api/v1/projects/{id}/issues/{issue_id}/stream"
	// RouteProjectBoard is the project → stream → Issue projection with the four unified Issue states.
	RouteProjectBoard = "GET /api/v1/projects/{id}/board"
	// RouteProjectIntakeSettings read and write the project managers' Issue intake patrol.
	RouteProjectIntakeSettingsGet = "GET /api/v1/projects/intake-settings"
	RouteProjectIntakeSettingsPut = "PUT /api/v1/projects/intake-settings"

	// ProjectStreamLimit bounds the streams one project keeps, archived ones included.
	ProjectStreamLimit = 64
)

func init() {
	Routes = append(Routes, RouteProjectStreamList, RouteProjectStreamCreate, RouteProjectStreamUpdate,
		RouteProjectStreamArchive, RouteProjectIssueStream, RouteProjectBoard,
		RouteProjectIntakeSettingsGet, RouteProjectIntakeSettingsPut)
}

// ProjectStreamID identifies a stream within its manager.
type ProjectStreamID string

// ProjectStreamStatus is a stream's lifecycle.
type ProjectStreamStatus string

const (
	ProjectStreamActive   ProjectStreamStatus = "active"
	ProjectStreamArchived ProjectStreamStatus = "archived"
)

// ProjectStream is one topic group inside a project.
type ProjectStream struct {
	ID          ProjectStreamID     `json:"id"`
	ProjectID   ProjectID           `json:"project_id"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Status      ProjectStreamStatus `json:"status"`
	SortOrder   int                 `json:"sort_order"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// ProjectStreamPatch is a partial stream update; nil leaves a field as it is.
type ProjectStreamPatch struct {
	Name        *string              `json:"name,omitempty"`
	Description *string              `json:"description,omitempty"`
	Status      *ProjectStreamStatus `json:"status,omitempty"`
	SortOrder   *int                 `json:"sort_order,omitempty"`
}

// ProjectIssueLane is the unified Issue state the project board shows.
type ProjectIssueLane string

const (
	ProjectIssueIntake     ProjectIssueLane = "intake"
	ProjectIssueInProgress ProjectIssueLane = "in_progress"
	ProjectIssueNeedsUser  ProjectIssueLane = "needs_user"
	ProjectIssueDone       ProjectIssueLane = "done"
)

// ProjectIntakeSettings configures the project managers' Issue intake patrol. Zero values take the defaults.
type ProjectIntakeSettings struct {
	// Disabled turns the patrol off; it is on by default.
	Disabled bool `json:"disabled,omitempty"`
	// IntervalMinutes is how often open Issues are scanned (default 5).
	IntervalMinutes int `json:"interval_minutes,omitempty"`
	// CooldownMinutes is how long one Issue stays quiet after its manager was told about it (default 120).
	CooldownMinutes int `json:"cooldown_minutes,omitempty"`
	// MaxIssuesPerWake bounds the Issues listed in one message to a manager (default 8).
	MaxIssuesPerWake int `json:"max_issues_per_wake,omitempty"`
}
