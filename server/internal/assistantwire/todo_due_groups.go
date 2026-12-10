package assistantwire

import "time"

// TodoDueRead is the additive calendar grouping of a deadline. NextBoundary is
// absent when time alone cannot change its bucket (no deadline or already overdue).
type TodoDueRead struct {
	Group        string     `json:"due_group"`
	NextBoundary *time.Time `json:"next_boundary,omitempty"`
}
