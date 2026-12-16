package assistantwire

// The project board and the project managers' Issue intake: a project shows its Issues directly in four unified
// states, and its manager takes on the unclaimed ones. There is no layer between a project and its Issues.
const (
	// RouteProjectBoard is the project → Issue projection with the four unified Issue states.
	RouteProjectBoard = "GET /api/v1/projects/{id}/board"
	// RouteProjectIntakeSettings read and write the project managers' Issue intake patrol.
	RouteProjectIntakeSettingsGet = "GET /api/v1/projects/intake-settings"
	RouteProjectIntakeSettingsPut = "PUT /api/v1/projects/intake-settings"
)

func init() {
	Routes = append(Routes, RouteProjectBoard, RouteProjectIntakeSettingsGet, RouteProjectIntakeSettingsPut)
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
