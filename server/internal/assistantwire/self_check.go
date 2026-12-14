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
	SelfCheckRecInstructionBloat   SelfCheckRecCode = "instruction_bloat"
)

// Valid reports whether c is a supported self-check recommendation code.
func (c SelfCheckRecCode) Valid() bool {
	switch c {
	case SelfCheckRecStandingAuthBot, SelfCheckRecModelFallback, SelfCheckRecCardLedgerBugs,
		SelfCheckRecStalledBacklog, SelfCheckRecKeepManualBoundary, SelfCheckRecHealthyDay, SelfCheckRecInstructionBloat:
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

// SelfCheckMachineThroughput summarizes bounded 24h and 7d token and turn throughput for one machine.
type SelfCheckMachineThroughput struct {
	MachineID   wireids.MachineID `json:"machine_id"`
	MachineName string            `json:"machine_name,omitempty"`
	Tokens24h   int64             `json:"tokens_24h"`
	Tokens7d    int64             `json:"tokens_7d"`
	Turns24h    int64             `json:"turns_24h"`
	Turns7d     int64             `json:"turns_7d"`
}

// SelfCheckEngineThroughput summarizes bounded 24h and 7d token and turn throughput for one agent engine.
type SelfCheckEngineThroughput struct {
	Engine    string `json:"engine"`
	Tokens24h int64  `json:"tokens_24h"`
	Tokens7d  int64  `json:"tokens_7d"`
	Turns24h  int64  `json:"turns_24h"`
	Turns7d   int64  `json:"turns_7d"`
}

// SelfCheckDayNightSplit compares daytime (09:00-22:59 local) vs nighttime (23:00-08:59 local) turns and tokens.
type SelfCheckDayNightSplit struct {
	DayTurns        int64   `json:"day_turns"`
	NightTurns      int64   `json:"night_turns"`
	DayTokens       int64   `json:"day_tokens"`
	NightTokens     int64   `json:"night_tokens"`
	NightTurnRatio  float64 `json:"night_turn_ratio"`
	NightTokenRatio float64 `json:"night_token_ratio"`
}

// AutoReviewOutcome records the explicit final disposition of an automatic review run (including fail-open paths).
type AutoReviewOutcome string

const (
	AutoReviewOutcomeClean             AutoReviewOutcome = "clean"
	AutoReviewOutcomeBlocking          AutoReviewOutcome = "blocking"
	AutoReviewOutcomeReworkCapReached  AutoReviewOutcome = "rework_cap_reached"
	AutoReviewOutcomeTimedOut          AutoReviewOutcome = "timed_out"
	AutoReviewOutcomeBudgetExceeded    AutoReviewOutcome = "budget_exceeded"
	AutoReviewOutcomePermissionBlocked AutoReviewOutcome = "permission_blocked"
	AutoReviewOutcomeUnavailable       AutoReviewOutcome = "unavailable"
	AutoReviewOutcomeSkipped           AutoReviewOutcome = "skipped"
	AutoReviewOutcomeFailed            AutoReviewOutcome = "failed"
	AutoReviewOutcomeCancelled         AutoReviewOutcome = "cancelled"
)

// AutoReviewRunState mirrors the persisted AutoReview.State lifecycle values.
type AutoReviewRunState string

const (
	AutoReviewRunStateRunning   AutoReviewRunState = "running"
	AutoReviewRunStateClean     AutoReviewRunState = "clean"
	AutoReviewRunStateBlocking  AutoReviewRunState = "blocking"
	AutoReviewRunStateSkipped   AutoReviewRunState = "skipped"
	AutoReviewRunStateFailed    AutoReviewRunState = "failed"
	AutoReviewRunStateCancelled AutoReviewRunState = "cancelled"
)

// SelfCheckEfficiency summarizes read-only 24h and 7d output and token efficiency derived from existing todos,
// independent auto-review outcomes, and usage totals. It never affects SelfCheckReport.Actionable().
type SelfCheckEfficiency struct {
	AutoReviewUnknown        bool    `json:"auto_review_unknown,omitempty"`
	Unknown                  bool    `json:"unknown,omitempty"`
	TodosCompleted24h        int     `json:"todos_completed_24h"`
	TodosCompleted7d         int     `json:"todos_completed_7d"`
	PRDeliverables24h        int     `json:"pr_deliverables_24h"`
	PRDeliverables7d         int     `json:"pr_deliverables_7d"`
	AutoReviewClean7d        int     `json:"auto_review_clean_7d"`
	AutoReviewBlocking7d     int     `json:"auto_review_blocking_7d"`
	AutoReviewFailed7d       int     `json:"auto_review_failed_7d"`
	AutoReviewCleanRate7d    float64 `json:"auto_review_clean_rate_7d"`
	TokensPerCompletedTodo7d int64   `json:"tokens_per_completed_todo_7d"`
}

// SelfCheckThroughput is the read-only, observational 24h/7d throughput dashboard attached to SelfCheckReport.
// It never affects SelfCheckReport.Actionable().
type SelfCheckThroughput struct {
	Timezone                   string                       `json:"timezone"`
	NightWindow                string                       `json:"night_window"`
	UsageUnknown               bool                         `json:"usage_unknown,omitempty"`
	WorkersUnknown             bool                         `json:"workers_unknown,omitempty"`
	InterventionsUnknown       bool                         `json:"interventions_unknown,omitempty"`
	TotalTokens24h             int64                        `json:"total_tokens_24h"`
	TotalTokens7d              int64                        `json:"total_tokens_7d"`
	AvgDailyTokens7d           int64                        `json:"avg_daily_tokens_7d"`
	ByMachine                  []SelfCheckMachineThroughput `json:"by_machine"`
	ByEngine                   []SelfCheckEngineThroughput  `json:"by_engine"`
	DayNight24h                SelfCheckDayNightSplit       `json:"day_night_24h"`
	DayNight7d                 SelfCheckDayNightSplit       `json:"day_night_7d"`
	PeakConcurrentWorkers24h   int                          `json:"peak_concurrent_workers_24h"`
	PeakConcurrentWorkers7d    int                          `json:"peak_concurrent_workers_7d"`
	CurrentActiveWorkers       int                          `json:"current_active_workers"`
	HumanInterventions24h      int                          `json:"human_interventions_24h"`
	HumanInterventions7d       int                          `json:"human_interventions_7d"`
	TotalTurns24h              int64                        `json:"total_turns_24h"`
	TotalTurns7d               int64                        `json:"total_turns_7d"`
	InterventionsPer1kTurns24h float64                      `json:"interventions_per_1k_turns_24h"`
	InterventionsPer1kTurns7d  float64                      `json:"interventions_per_1k_turns_7d"`
	Efficiency                 *SelfCheckEfficiency         `json:"efficiency,omitempty"`
}

// SelfCheckBloatSeverity classifies one audited notes or instruction file against its byte thresholds.
type SelfCheckBloatSeverity string

const (
	SelfCheckBloatOK       SelfCheckBloatSeverity = "ok"
	SelfCheckBloatWarn     SelfCheckBloatSeverity = "warn"
	SelfCheckBloatCritical SelfCheckBloatSeverity = "critical"
)

// Valid reports whether s is a supported instruction-bloat severity.
func (s SelfCheckBloatSeverity) Valid() bool {
	switch s {
	case SelfCheckBloatOK, SelfCheckBloatWarn, SelfCheckBloatCritical:
		return true
	default:
		return false
	}
}

// SelfCheckBloatKind identifies the instruction or notes surface audited for bloat.
type SelfCheckBloatKind string

const (
	SelfCheckBloatAssistantNotes  SelfCheckBloatKind = "assistant_notes"
	SelfCheckBloatDirectionNotes  SelfCheckBloatKind = "direction_notes"
	SelfCheckBloatRepoInstruction SelfCheckBloatKind = "repo_instruction"
)

// Valid reports whether k is a supported instruction-bloat kind.
func (k SelfCheckBloatKind) Valid() bool {
	switch k {
	case SelfCheckBloatAssistantNotes, SelfCheckBloatDirectionNotes, SelfCheckBloatRepoInstruction:
		return true
	default:
		return false
	}
}

// SelfCheckBloatItem reports size-only metrics (never content) for one notes or instruction file surface.
type SelfCheckBloatItem struct {
	Kind          SelfCheckBloatKind     `json:"kind"`
	Target        string                 `json:"target"`
	Bytes         int64                  `json:"bytes"`
	Lines         int                    `json:"lines"`
	WarnBytes     int64                  `json:"warn_bytes"`
	CriticalBytes int64                  `json:"critical_bytes"`
	Severity      SelfCheckBloatSeverity `json:"severity"`
}

// SelfCheckInstructionBloat is the read-only, fail-open size audit of assistant notes, active direction notes,
// and bound repository root instruction files (AGENTS.md / CLAUDE.md). It never exposes file contents and
// never affects SelfCheckReport.Actionable().
type SelfCheckInstructionBloat struct {
	Unknown          bool                 `json:"unknown,omitempty"`
	WarnCount        int                  `json:"warn_count"`
	CriticalCount    int                  `json:"critical_count"`
	RepoFilesChecked int                  `json:"repo_files_checked"`
	RepoFilesSkipped int                  `json:"repo_files_skipped,omitempty"`
	Items            []SelfCheckBloatItem `json:"items"`
}

// SelfCheckReport is the structured daily self-check payload and its localized summary lines.
type SelfCheckReport struct {
	WindowHours      int                        `json:"window_hours"`
	Since            time.Time                  `json:"since"`
	Until            time.Time                  `json:"until"`
	Language         string                     `json:"language"`
	Interventions    SelfCheckInterventions     `json:"interventions"`
	Hotspots         SelfCheckHotspots          `json:"hotspots"`
	Recommendations  []SelfCheckRecommendation  `json:"recommendations"`
	Lines            []string                   `json:"lines"`
	Throughput       *SelfCheckThroughput       `json:"throughput,omitempty"`
	InstructionBloat *SelfCheckInstructionBloat `json:"instruction_bloat,omitempty"`
}

// Actionable reports whether the self-check observed interventions, failing background purposes, stalled tasks, or
// non-decision card defects worth surfacing in quiet daily digests.
func (r SelfCheckReport) Actionable() bool {
	return r.Interventions.Manual > 0 ||
		r.Interventions.CardBugs > 0 ||
		len(r.Hotspots.FailingPurposes) > 0 ||
		r.Hotspots.StalledTasks.Total > 0
}
