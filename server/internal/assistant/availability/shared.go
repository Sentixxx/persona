package availability

import "time"

// These event values agree with supervise.go, agents_work_wrong_done.go and owner_preempt.go.
const (
	reviewAccepted    = "accepted"
	todoReopenedEvent = "todo_reopened"
	wrongDoneWithin   = 24 * time.Hour
	roundNotice       = "notice"
)

// waitStats preserves the work metrics' JSON shape (agents_routes.go).
type waitStats struct {
	N      int     `json:"n"`
	Median float64 `json:"median_seconds"`
	P90    float64 `json:"p90_seconds"`
}
