package agentevent

import (
	"cmp"
	"slices"
	"time"
)

// Source is where a machine event comes from. The set is closed (the vars below, and agent_events.source's CHECK): a
// source not named here is not a machine event and is never queued. The owner's own words have no Source: they never
// pass through the queue. The zero Source is none of them.
type Source struct{ name string }

var (
	SourceChildReport = Source{"child_report"} // a worker's report or turn end, for the lead that supervises it
	SourceTimer       = Source{"timer"}        // a schedule tick or a due date
	SourceWatchdog    = Source{"watchdog"}     // a stall nudge
	SourceInbox       = Source{"inbox"}        // an Inbox follow-up routed to the Agent
	SourceSupervision = Source{"supervision"}  // a supervisor's automatic follow-up
	SourceBrief       = Source{"brief"}        // an initial task brief (spilled only, never queued)
	sources           = []Source{SourceChildReport, SourceTimer, SourceWatchdog, SourceInbox, SourceSupervision, SourceBrief}
)

// String is the source's stored name.
func (s Source) String() string { return s.name }

// Known says s is one of the sources above (not the zero Source).
func (s Source) Known() bool { return slices.Contains(sources, s) }

// ParseSource is the source stored as name; false for a name that is none of them.
func ParseSource(name string) (Source, bool) {
	s := Source{name}
	return s, s.Known()
}

// Batch is the next batch of one target's queued events: the oldest first, at most limit of them (the rest wait for
// the next batch). Order is by at, then id, so a batch is the same however the store returned its rows. items is not
// changed.
func Batch[T any](items []T, at func(T) time.Time, id func(T) string, limit int) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int {
		return cmp.Or(at(a).Compare(at(b)), cmp.Compare(id(a), id(b)))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Decision is what to do with a target's queued events now: one of Wait, Deliver, Drop.
type Decision struct{ name string }

var (
	Wait    = Decision{"wait"}    // the target is mid-turn, or not listed: keep them queued
	Deliver = Decision{"deliver"} // send one batch now
	Drop    = Decision{"drop"}    // the target ended for good: nothing will read them
)

func (d Decision) String() string { return d.name }

// Target is what the manager knows of a queued event's target when it decides, built by one of Away, Gone, Idle
// and Busy. The zero Target is Away(0).
type Target struct {
	listed, ended, working bool
	oldest                 time.Duration // how long the oldest queued event has waited
}

// Away is a target its computer does not list now (the computer away, or a list that does not have it yet).
func Away(oldest time.Duration) Target { return Target{oldest: oldest} }

// Gone is a target that ended for good (stopped, and cannot take a message).
func Gone() Target { return Target{listed: true, ended: true} }

// Idle is a listed target between turns.
func Idle(oldest time.Duration) Target { return Target{listed: true, oldest: oldest} }

// Busy is a listed target mid-turn.
func Busy(oldest time.Duration) Target { return Target{listed: true, working: true, oldest: oldest} }

// MaxHold bounds how long an event waits for a target that never goes idle (a turn that runs for hours): after it
// the batch is delivered anyway, and the runtime queues it behind the turn. A lost wake must not lose the event.
const MaxHold = 30 * time.Minute

// Decide applies the delivery timing rule. Machine events reach a busy Agent only at its next idle, or once they
// have waited MaxHold; an unlisted target keeps them until it is listed again.
func Decide(t Target) Decision {
	switch {
	case t.ended:
		return Drop
	case !t.listed:
		return Wait
	case t.working && t.oldest < MaxHold:
		return Wait
	}
	return Deliver
}
