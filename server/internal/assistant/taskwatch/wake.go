package taskwatch

import (
	"fmt"
	"strings"
	"time"
)

// WakeSource is one registered source of parked-task wakes: a named pass the manager's minute source pass runs. The
// built-in ones are the bound person reply, the task watches (every Provider above) and, in their own passes, the
// GitHub PR terminal event and the park's date; a new external source is a Provider, not a new pass.
type WakeSource struct {
	name  string
	sweep func(now time.Time)
}

// NewWakeSource is the source name running sweep.
func NewWakeSource(name string, sweep func(now time.Time)) WakeSource {
	return WakeSource{name: name, sweep: sweep}
}

// Name is the source's name.
func (s WakeSource) Name() string { return s.name }

// WakeSources run in registration order. Each source handles and logs its own failures, so one source's failed read
// never keeps the next from running.
type WakeSources []WakeSource

// SweepAll runs every source.
func (ws WakeSources) SweepAll(now time.Time) {
	for _, s := range ws {
		s.sweep(now)
	}
}

// Names are the sources' names in order.
func (ws WakeSources) Names() []string {
	out := make([]string, 0, len(ws))
	for _, s := range ws {
		out = append(out, s.name)
	}
	return out
}

// CheckParkRef validates how a park names its task watch: an existing watch of the task (watchID) or a spec bound when
// the park is admitted (spec). At most one.
func CheckParkRef(watchID string, spec *Spec) error {
	id := strings.TrimSpace(watchID)
	switch {
	case id != "" && spec != nil:
		return fmt.Errorf("evidence.watch_id and evidence.watch: give one")
	case id != "" && !opaqueID(id):
		return fmt.Errorf("evidence.watch_id %q is not a watch id", id)
	case spec != nil && strings.TrimSpace(spec.Kind) == "":
		return fmt.Errorf("evidence.watch.kind is required")
	}
	return nil
}

// WakeDetail is the park wake's text for the supervisor.
func WakeDetail(w Watch, e Event) string {
	return fmt.Sprintf("The task watch %s (%s) the park waits on fired: %s Reassess the task against its criteria.",
		w.ID, w.Kind, strings.TrimSpace(e.Summary))
}

// NotifyDetail is a non-park event's text for the supervisor.
func NotifyDetail(w Watch, e Event) string {
	return fmt.Sprintf("Task watch %s (%s) bound to this task saw a change: %s", w.ID, w.Kind, strings.TrimSpace(e.Summary))
}
