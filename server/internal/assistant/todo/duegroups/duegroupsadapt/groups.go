// Package duegroupsadapt projects deadlines into calendar groups and the next
// time their grouping changes. It is pure: the caller supplies the clock and zone.
//
//persona:layer adapter
package duegroupsadapt

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Record adapts stored deadlines and the caller's single clock/zone snapshot.
type Record struct {
	DueAt   *time.Time
	DueDate string
	Now     time.Time
	Zone    *time.Location
}

type deadline struct{ day, expires time.Time }

// Read returns the additive wire group and its next transition (zero if none).
// A timed deadline wins over an all-day date; an invalid date means no deadline.
// Weeks start Monday. Today/tomorrow take priority over the week boundary.
func Read(r Record) assistantwire.TodoDueRead {
	due, date, now, loc := r.DueAt, r.DueDate, r.Now, r.Zone
	if loc == nil {
		loc = time.UTC
	}
	d, ok := readDeadline(due, date, loc)
	if !ok {
		return assistantwire.TodoDueRead{Group: wire(duegroups.GroupNone())}
	}
	group := bucket(d, now, loc)
	next := nextBoundary(d, group, now, loc)
	out := assistantwire.TodoDueRead{Group: wire(group)}
	if !next.IsZero() {
		next = next.UTC()
		out.NextBoundary = &next
	}
	return out
}

func readDeadline(due *time.Time, date string, loc *time.Location) (deadline, bool) {
	if due != nil {
		return deadline{day: dayOf(*due, loc), expires: *due}, true
	}
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		return deadline{}, false
	}
	return deadline{day: day, expires: day.AddDate(0, 0, 1)}, true
}

func dayOf(at time.Time, loc *time.Location) time.Time {
	at = at.In(loc)
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, loc)
}
func weekOf(day time.Time) time.Time {
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}
func bucket(d deadline, now time.Time, loc *time.Location) duegroups.Group {
	if !now.Before(d.expires) {
		return duegroups.GroupOverdue()
	}
	today := dayOf(now, loc)
	if d.day.Before(today.AddDate(0, 0, 1)) {
		return duegroups.GroupToday()
	}
	if d.day.Before(today.AddDate(0, 0, 2)) {
		return duegroups.GroupTomorrow()
	}
	if d.day.Before(weekOf(today).AddDate(0, 0, 7)) {
		return duegroups.GroupThisWeek()
	}
	return duegroups.GroupLater()
}
func nextBoundary(d deadline, current duegroups.Group, now time.Time, loc *time.Location) time.Time {
	// Only these boundaries can change the bucket: entering the deadline's week,
	// its previous day, its own day, or reaching its expiry. Testing the group at
	// each candidate avoids a daily refresh when a deadline is still months away.
	var next time.Time
	for _, candidate := range []time.Time{weekOf(d.day), d.day.AddDate(0, 0, -1), d.day, d.expires} {
		if candidate.After(now) && (next.IsZero() || candidate.Before(next)) && bucket(d, candidate, loc) != current {
			next = candidate
		}
	}
	return next
}

// Earliest combines two read projections, retaining the earliest future transition.
func Earliest(current, candidate assistantwire.TodoDueRead) assistantwire.TodoDueRead {
	if candidate.NextBoundary != nil && (current.NextBoundary == nil || candidate.NextBoundary.Before(*current.NextBoundary)) {
		current.NextBoundary = candidate.NextBoundary
	}
	return current
}

type label struct{ text string }

func wire(g duegroups.Group) string { var l label; g.Accept(&l); return l.text }
func (l *label) VisitOverdue()      { l.text = "overdue" }
func (l *label) VisitToday()        { l.text = "today" }
func (l *label) VisitTomorrow()     { l.text = "tomorrow" }
func (l *label) VisitThisWeek()     { l.text = "this_week" }
func (l *label) VisitLater()        { l.text = "later" }
func (l *label) VisitNone()         { l.text = "none" }
