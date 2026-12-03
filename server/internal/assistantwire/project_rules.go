package assistantwire

import "time"

const (
	RouteProjectRulesList      = "GET /api/v1/project-rules"
	RouteProjectRulesCreate    = "POST /api/v1/project-rules"
	RouteProjectRulesUpdate    = "PUT /api/v1/project-rules/{id}"
	RouteProjectRulesDelete    = "DELETE /api/v1/project-rules/{id}"
	RouteProjectRulesOrder     = "PUT /api/v1/project-rules/order"
	RouteProjectRulesTest      = "POST /api/v1/project-rules/test"
	RouteProjectRulesConflicts = "GET /api/v1/project-rules/conflicts"
)

func init() {
	Routes = append(Routes, RouteProjectRulesList, RouteProjectRulesCreate, RouteProjectRulesUpdate,
		RouteProjectRulesDelete, RouteProjectRulesOrder, RouteProjectRulesTest, RouteProjectRulesConflicts)
}

// ProjectRuleConditions combines populated lists with AND and values within each list with OR.
type ProjectRuleConditions struct {
	Folders     []ProjectFolder `json:"folders,omitempty"`
	Repos       []string        `json:"repos,omitempty"`
	Keywords    []string        `json:"keywords,omitempty"`
	Channels    []string        `json:"channels,omitempty"`
	ChannelRefs []ExternalRef   `json:"channel_refs,omitempty"`
}

type ProjectRuleSpec struct {
	RoutingSource string                `json:"routing_source,omitempty"`
	RoutingRuleID ProjectRuleID         `json:"routing_rule_id,omitempty"`
	Enabled       bool                  `json:"enabled"`
	SubjectKinds  []string              `json:"subject_kinds"`
	Conditions    ProjectRuleConditions `json:"conditions"`
	NodeKey       string                `json:"node_key,omitempty"`
	ProjectID     ProjectID             `json:"project_id"`
	Note          string                `json:"note,omitempty"`
}

type ProjectRuleInput struct {
	ProjectRuleSpec
	Priority *int64 `json:"priority,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
}

// ProjectRuleID is the opaque identity of a rule within its manager.
type ProjectRuleID string

type ProjectRule struct {
	ProjectRuleSpec
	ID        ProjectRuleID `json:"id"`
	Priority  int64         `json:"priority"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

type ProjectRuleset struct {
	Revision int64         `json:"revision"`
	Rules    []ProjectRule `json:"rules"`
}

type ProjectRuleOrder struct {
	Revision int64           `json:"revision"`
	IDs      []ProjectRuleID `json:"ids"`
}

type ProjectRuleAttributes struct {
	Kind        string        `json:"kind"`
	Machine     string        `json:"machine_id,omitempty"`
	Branch      string        `json:"branch,omitempty"`
	Folder      string        `json:"folder,omitempty"`
	Repos       []string      `json:"repos,omitempty"`
	Title       string        `json:"title,omitempty"`
	Summary     string        `json:"summary,omitempty"`
	Channels    []string      `json:"channels,omitempty"`
	ChannelRefs []ExternalRef `json:"channel_refs,omitempty"`
}

type ProjectRuleTestInput struct {
	SubjectKind string                 `json:"subject_kind,omitempty"`
	SubjectID   ProjectSubjectID       `json:"subject_id,omitempty"`
	Attributes  *ProjectRuleAttributes `json:"attributes,omitempty"`
}

// ProjectRuleEvaluation carries a stable reason code and the applicable condition names.
type ProjectRuleEvaluation struct {
	RuleID     ProjectRuleID `json:"rule_id"`
	Matched    bool          `json:"matched"`
	Reason     string        `json:"reason"`
	Message    string        `json:"message"`
	Conditions []string      `json:"conditions,omitempty"`
}

type ProjectRuleTestResult struct {
	Locked           bool                    `json:"locked"`
	MatchedRule      *ProjectRule            `json:"matched_rule"`
	Evaluated        []ProjectRuleEvaluation `json:"evaluated"`
	EffectiveProject *ProjectEffective       `json:"effective_project"`
}

type ProjectRuleWarning struct {
	RuleID     ProjectRuleID `json:"rule_id"`
	Reason     string        `json:"reason"`
	Message    string        `json:"message"`
	ShadowedBy ProjectRuleID `json:"shadowed_by,omitempty"`
}

type ProjectEffective struct {
	ProjectID ProjectID `json:"project_id"`
	NodeKey   string    `json:"node_key,omitempty"`
	Path      string    `json:"path"`
}
