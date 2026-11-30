package hub

import (
	"sync"
	"time"
)

// The hub process itself for the apps (docs/operations/hub-update.md "Running since and errors"): when it started
// and how many errors it logged lately, on GET /api/v1/hub/update (its process). Numbers and times only, never what
// an error said. An error is what the hub's error reports take as one (error_reports.go): a line of its log that
// errreport.IsErrorLine calls an error, and a handler panic it recovered. Kept in memory: a new process starts at
// zero, and its started_at says so.

const (
	// hubErrorHours is how many hours on the hub's clock the count covers: the hour under way and those before it.
	hubErrorHours = 24
)

// processView is GET /api/v1/hub/update's process.
type processView struct {
	StartedAt time.Time `json:"started_at"`
	// Errors: this process's errors in the hour under way and the ErrorsHours-1 hours before it (since StartedAt
	// when that is later).
	Errors      int `json:"errors"`
	ErrorsHours int `json:"errors_hours"`
}

// errorCount counts errors by the hour, for the last hubErrorHours hours.
type errorCount struct {
	mu    sync.Mutex
	hours [hubErrorHours]errorHour
}

// errorHour is one hour's count; hour is its start in Unix hours (0: a slot not used yet).
type errorHour struct {
	hour int64
	n    int
}

// add counts one error at now. Never logs: the log's writer calls it.
func (c *errorCount) add(now time.Time) {
	h := now.Unix() / 3600
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := &c.hours[h%hubErrorHours]
	if slot.hour != h {
		*slot = errorHour{hour: h}
	}
	slot.n++
}

// last is the count of the hour under way at now and the hubErrorHours-1 hours before it.
func (c *errorCount) last(now time.Time) int {
	h := now.Unix() / 3600
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, slot := range c.hours {
		if slot.hour > h-hubErrorHours && slot.hour <= h {
			n += slot.n
		}
	}
	return n
}

// process is the hub process as GET /api/v1/hub/update tells it at now.
func (h *Hub) process(now time.Time) processView {
	return processView{StartedAt: processStart.UTC(), Errors: h.errs.count.last(now), ErrorsHours: hubErrorHours}
}
