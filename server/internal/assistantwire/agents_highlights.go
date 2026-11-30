package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	Routes = append(Routes, "GET /api/v1/agents/highlights")
}

// HighlightsMode identifies how the Agents Highlights projection was produced.
type HighlightsMode string

const (
	HighlightsModeRules HighlightsMode = "rules"
)

// Valid reports whether m is a known HighlightsMode.
func (m HighlightsMode) Valid() bool {
	return m == HighlightsModeRules
}

// HighlightsGroupKind identifies one group kind in the Agents Highlights projection.
type HighlightsGroupKind string

const (
	HighlightsGroupNeedsYou    HighlightsGroupKind = "needs_you"
	HighlightsGroupFocused     HighlightsGroupKind = "focused"
	HighlightsGroupRecentQuiet HighlightsGroupKind = "recent_quiet"
)

// Valid reports whether k is a known HighlightsGroupKind.
func (k HighlightsGroupKind) Valid() bool {
	switch k {
	case HighlightsGroupNeedsYou, HighlightsGroupFocused, HighlightsGroupRecentQuiet:
		return true
	}
	return false
}

// HighlightsGroupID identifies a group in the Agents Highlights projection.
type HighlightsGroupID string

// HighlightsReasonCode explains why a session was surfaced in Agents Highlights.
type HighlightsReasonCode string

const (
	HighlightsReasonNeedsYou     HighlightsReasonCode = "needs_you"
	HighlightsReasonPinned       HighlightsReasonCode = "pinned"
	HighlightsReasonUnread       HighlightsReasonCode = "unread"
	HighlightsReasonJustFinished HighlightsReasonCode = "just_finished"
	HighlightsReasonNewProgress  HighlightsReasonCode = "new_progress"
	HighlightsReasonRecentMsg    HighlightsReasonCode = "recent_msg"
	HighlightsReasonRecentOpen   HighlightsReasonCode = "recent_open"
	HighlightsReasonWorking      HighlightsReasonCode = "working"
	HighlightsReasonDirection    HighlightsReasonCode = "direction"
	HighlightsReasonTodo         HighlightsReasonCode = "todo"
)

// Valid reports whether c is a known HighlightsReasonCode.
func (c HighlightsReasonCode) Valid() bool {
	switch c {
	case HighlightsReasonNeedsYou, HighlightsReasonPinned, HighlightsReasonUnread, HighlightsReasonJustFinished,
		HighlightsReasonNewProgress, HighlightsReasonRecentMsg, HighlightsReasonRecentOpen, HighlightsReasonWorking,
		HighlightsReasonDirection, HighlightsReasonTodo:
		return true
	}
	return false
}

// AgentsHighlights is GET /api/v1/agents/highlights' lightweight projection (#18803, #18806).
type AgentsHighlights struct {
	Mode           HighlightsMode    `json:"mode"`
	FallbackReason string            `json:"fallback_reason"`
	GeneratedAt    time.Time         `json:"generated_at"`
	Groups         []HighlightsGroup `json:"groups"`
}

// HighlightsGroup is one ordered tier in AgentsHighlights.
type HighlightsGroup struct {
	ID            HighlightsGroupID   `json:"id"`
	Kind          HighlightsGroupKind `json:"kind"`
	Title         string              `json:"title"`
	DefaultFolded bool                `json:"default_folded"`
	Items         []HighlightsItem    `json:"items"`
}

// HighlightsItem is one ranked session in a HighlightsGroup, with an optional lightweight Session summary so
// paginated clients can render rows that have not been paged in yet without inflating proto.Session.
type HighlightsItem struct {
	MachineID    wireids.MachineID    `json:"machine_id"`
	SessionID    wireids.SessionID    `json:"session_id"`
	Score        float64              `json:"score"`
	ReasonCode   HighlightsReasonCode `json:"reason_code"`
	ReasonArg    string               `json:"reason_arg"`
	Pinned       bool                 `json:"pinned"`
	LastOpenedAt time.Time            `json:"last_opened_at,omitzero"`
	Summary      *proto.Session       `json:"summary,omitempty"`
}
