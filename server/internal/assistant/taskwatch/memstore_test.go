package taskwatch

import (
	"context"
	"slices"
	"sync"
	"time"
)

// routed is one event the fake host routed.
type routed struct {
	Todo, Watch, Key, Route string
}

type fakeHost struct {
	mu       sync.Mutex
	closed   map[string]bool
	parkedOn map[string]string // todo -> watch id its park waits on
	woke     map[string]string // todo -> event key the park recorded
	failNext int
	routes   []routed
	logs     []string
}

func newFakeHost() *fakeHost {
	return &fakeHost{closed: map[string]bool{}, parkedOn: map[string]string{}, woke: map[string]string{}}
}

func (h *fakeHost) TaskOpen(_ context.Context, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed[id]
}

func (h *fakeHost) WakePark(_ context.Context, w Watch, e Event) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.parkedOn[string(w.TodoID)] != string(w.ID) {
		return false, nil
	}
	if h.woke[string(w.TodoID)] == e.Key {
		return true, nil // the same wake was recorded already
	}
	h.woke[string(w.TodoID)] = e.Key
	delete(h.parkedOn, string(w.TodoID))
	h.routes = append(h.routes, routed{string(w.TodoID), string(w.ID), e.Key, "park"})
	return true, nil
}

func (h *fakeHost) Notify(_ context.Context, w Watch, e Event) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failNext > 0 {
		h.failNext--
		return context.DeadlineExceeded
	}
	h.routes = append(h.routes, routed{string(w.TodoID), string(w.ID), e.Key, "notify"})
	return nil
}

func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, format)
}

func (h *fakeHost) got() []routed {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.routes)
}

// clock is a settable test clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Date(2026, 12, 16, 10, 0, 30, 0, time.UTC)} }
func seq(prefix string) func() string {
	n := 0
	return func() string { n++; return prefix + string(rune('a'+n-1)) }
}
