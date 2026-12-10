package duegroups

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Group is a group as duegroups knows it: overdue, today, tomorrow, this week, later or none. The zero Group is no
// group; only its constructors make one, and Accept raises a defect on it.
type Group struct{ group uint8 }

// GroupOverdue is the overdue group.
func GroupOverdue() Group { return Group{group: 1} }

// GroupToday is the today group.
func GroupToday() Group { return Group{group: 2} }

// GroupTomorrow is the tomorrow group.
func GroupTomorrow() Group { return Group{group: 3} }

// GroupThisWeek is the this week group.
func GroupThisWeek() Group { return Group{group: 4} }

// GroupLater is the later group.
func GroupLater() Group { return Group{group: 5} }

// GroupNone is the none group.
func GroupNone() Group { return Group{group: 6} }

// GroupVisitor is told which group it is.
type GroupVisitor interface {
	VisitOverdue()
	VisitToday()
	VisitTomorrow()
	VisitThisWeek()
	VisitLater()
	VisitNone()
}

// Accept tells v which group it is; the zero Group is a defect.
func (g Group) Accept(v GroupVisitor) {
	switch g.group {
	case 1:
		v.VisitOverdue()
	case 2:
		v.VisitToday()
	case 3:
		v.VisitTomorrow()
	case 4:
		v.VisitThisWeek()
	case 5:
		v.VisitLater()
	case 6:
		v.VisitNone()
	default:
		defect.Raise("duegroups.Group.Accept", "the zero Group")
	}
}
