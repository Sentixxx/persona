package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// selfCheckRoutes are the daily interruption & stagnation self-check routes relayed by the hub
// (assistant/self_check.go).
var selfCheckRoutes = []string{
	"GET /api/v1/assistant/self-check",
}

func init() { Routes = append(Routes, selfCheckRoutes...) }

// SelfCheckRecCode identifies a deterministic recommendation emitted by the daily self-check.
type SelfCheckRecCode string

const (
	SelfCheckRecStandingAuthBot    SelfCheckRecCode = "standing_auth_bot_candidate"
	SelfCheckRecModelFallback      SelfCheckRecCode = "model_purpose_fallback"
	SelfCheckRecCardLedgerBugs     SelfCheckRecCode = "card_ledger_non_decision"
	SelfCheckRecStalledBacklog     SelfCheckRecCode = "stalled_task_backlog"
	SelfCheckRecKeepManualBoundary SelfCheckRecCode = "keep_manual_boundary"
	SelfCheckRecHealthyDay         SelfCheckRecCode = "healthy_day"
)

// Valid reports whether c is a supported self-check recommendation code.
func (c SelfCheckRecCode) Valid() bool {
	switch c {
	case SelfCheckRecStandingAuthBot, SelfCheckRecModelFallback, SelfCheckRecCardLedgerBugs,
		SelfCheckRecStalledBacklog, SelfCheckRecKeepManualBoundary, SelfCheckRecHealthyDay:
		return true
	default:
		return false
	}
}

// StalledTodoState is the supervised stagnation state counted by the daily self-check.
type StalledTodoState string

const (
	StalledStateParked    StalledTodoState = "parked"
	StalledStateNeedsUser StalledTodoState = "needs_user"
)

// Valid reports whether s is a supported stalled todo state.
func (s StalledTodoState) Valid() bool {
	return s == StalledStateParked || s == StalledStateNeedsUser
}

// SelfCheckApprovalKind identifies the interaction kind bucket for a self-check intervention breakdown row.
type SelfCheckApprovalKind string

const (
	SelfCheckApprovalQuestion   SelfCheckApprovalKind = "question"
	SelfCheckApprovalPermission SelfCheckApprovalKind = "permission"
	SelfCheckApprovalPlan       SelfCheckApprovalKind = "plan"
	SelfCheckApprovalOther      SelfCheckApprovalKind = "other"
)

// Valid reports whether k is a supported self-check approval kind.
func (k SelfCheckApprovalKind) Valid() bool {
	switch k {
	case SelfCheckApprovalQuestion, SelfCheckApprovalPermission, SelfCheckApprovalPlan, SelfCheckApprovalOther:
		return true
	default:
		return false
	}
}

// SelfCheckCategoryCount counts manual vs auto-authorized confirmations for one tool or card kind.
type SelfCheckCategoryCount struct {
	Category       string                `json:"category"`
	Kind           SelfCheckApprovalKind `json:"kind,omitempty"`
	Manual         int                   `json:"manual"`
	AutoAuthorized int                   `json:"auto_authorized"`
}

// SelfCheckInterventions answers Q1: how often the owner intervened in the window and why.
type SelfCheckInterventions struct {
	Unknown        bool                     `json:"unknown,omitempty"`
	CardsUnknown   bool                     `json:"cards_unknown,omitempty"`
	Manual         int                      `json:"manual"`
	AutoAuthorized int                      `json:"auto_authorized"`
	AutoRate       float64                  `json:"auto_rate"`
	CardsPushed    int                      `json:"cards_pushed"`
	CardsHeld      int                      `json:"cards_held"`
	CardBugs       int                      `json:"card_bugs"`
	TopCardBug     string                   `json:"top_card_bug,omitempty"`
	TopCardBugN    int                      `json:"top_card_bug_count,omitempty"`
	ByCategory     []SelfCheckCategoryCount `json:"by_category"`
}

// SelfCheckPurposeFailure describes one failing or circuit-tripped background API model purpose.
type SelfCheckPurposeFailure struct {
	Purpose        string              `json:"purpose"`
	Provider       string              `json:"provider,omitempty"`
	Model          string              `json:"model,omitempty"`
	Calls          int64               `json:"calls"`
	Failures       int64               `json:"failures"`
	FailureRate    float64             `json:"failure_rate"`
	CircuitState   PurposeCircuitState `json:"circuit_state"`
	ActiveFallback string              `json:"active_fallback,omitempty"`
}

// SelfCheckStalledTask names one open task stuck in parked or needs_user.
type SelfCheckStalledTask struct {
	TodoID   wireids.TodoID   `json:"todo_id"`
	Title    string           `json:"title"`
	State    StalledTodoState `json:"state"`
	AgeHours int              `json:"age_hours"`
}

// SelfCheckStalledSummary counts stalled supervised tasks and lists the oldest samples.
type SelfCheckStalledSummary struct {
	Unknown       bool                   `json:"unknown,omitempty"`
	Total         int                    `json:"total"`
	Parked        int                    `json:"parked"`
	NeedsUser     int                    `json:"needs_user"`
	PendingReview int                    `json:"pending_review"`
	Unattended    int                    `json:"unattended"`
	Samples       []SelfCheckStalledTask `json:"samples"`
}

// SelfCheckHotspots answers Q2: top repeated approvals, failing background purposes, and stalled tasks.
type SelfCheckHotspots struct {
	TopManualApprovals []SelfCheckCategoryCount  `json:"top_manual_approvals"`
	FailingPurposes    []SelfCheckPurposeFailure `json:"failing_purposes"`
	StalledTasks       SelfCheckStalledSummary   `json:"stalled_tasks"`
}

// SelfCheckRecommendation answers Q3: one concrete, factual rule/config action.
type SelfCheckRecommendation struct {
	Code     SelfCheckRecCode `json:"code"`
	Target   string           `json:"target,omitempty"`
	Scenario string           `json:"scenario,omitempty"`
	Count    int              `json:"count,omitempty"`
	Message  string           `json:"message"`
}

// SelfCheckReport is the structured daily self-check payload and its localized summary lines.
type SelfCheckReport struct {
	WindowHours     int                       `json:"window_hours"`
	Since           time.Time                 `json:"since"`
	Until           time.Time                 `json:"until"`
	Language        string                    `json:"language"`
	Interventions   SelfCheckInterventions    `json:"interventions"`
	Hotspots        SelfCheckHotspots         `json:"hotspots"`
	Recommendations []SelfCheckRecommendation `json:"recommendations"`
	Lines           []string                  `json:"lines"`
}

// Actionable reports whether the self-check observed interventions, failing background purposes, stalled tasks, or
// non-decision card defects worth surfacing in quiet daily digests.
func (r SelfCheckReport) Actionable() bool {
	return r.Interventions.Manual > 0 ||
		r.Interventions.CardBugs > 0 ||
		len(r.Hotspots.FailingPurposes) > 0 ||
		r.Hotspots.StalledTasks.Total > 0
}
