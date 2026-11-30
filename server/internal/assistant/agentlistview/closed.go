package agentlistview

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Grouping is a grouping as agentlistview knows it: repo, space, todo, state, machine, app, recent or direction.
// The zero Grouping is no grouping; only its constructors make one, and Accept raises a defect on it.
type Grouping struct{ grouping uint8 }

// GroupingRepo is the repo grouping.
func GroupingRepo() Grouping { return Grouping{grouping: 1} }

// GroupingSpace is the space grouping.
func GroupingSpace() Grouping { return Grouping{grouping: 2} }

// GroupingTodo is the todo grouping.
func GroupingTodo() Grouping { return Grouping{grouping: 3} }

// GroupingState is the state grouping.
func GroupingState() Grouping { return Grouping{grouping: 4} }

// GroupingMachine is the machine grouping.
func GroupingMachine() Grouping { return Grouping{grouping: 5} }

// GroupingApp is the app grouping.
func GroupingApp() Grouping { return Grouping{grouping: 6} }

// GroupingRecent is the recent grouping.
func GroupingRecent() Grouping { return Grouping{grouping: 7} }

// GroupingDirection is the direction grouping.
func GroupingDirection() Grouping { return Grouping{grouping: 8} }

// GroupingVisitor is told which grouping it is.
type GroupingVisitor interface {
	VisitRepo()
	VisitSpace()
	VisitTodo()
	VisitState()
	VisitMachine()
	VisitApp()
	VisitRecent()
	VisitDirection()
}

// Accept tells v which grouping it is; the zero Grouping is a defect.
func (g Grouping) Accept(v GroupingVisitor) {
	switch g.grouping {
	case 1:
		v.VisitRepo()
	case 2:
		v.VisitSpace()
	case 3:
		v.VisitTodo()
	case 4:
		v.VisitState()
	case 5:
		v.VisitMachine()
	case 6:
		v.VisitApp()
	case 7:
		v.VisitRecent()
	case 8:
		v.VisitDirection()
	default:
		defect.Raise("agentlistview.Grouping.Accept", "the zero Grouping")
	}
}

// Order is an order as agentlistview knows it: priority, updated or structural. The zero Order is no order; only its
// constructors make one, and Accept raises a defect on it.
type Order struct{ order uint8 }

// OrderPriority is the priority order.
func OrderPriority() Order { return Order{order: 1} }

// OrderUpdated is the updated order.
func OrderUpdated() Order { return Order{order: 2} }

// OrderStructural is the structural order.
func OrderStructural() Order { return Order{order: 3} }

// OrderVisitor is told which order it is.
type OrderVisitor interface {
	VisitPriority()
	VisitUpdated()
	VisitStructural()
}

// Accept tells v which order it is; the zero Order is a defect.
func (o Order) Accept(v OrderVisitor) {
	switch o.order {
	case 1:
		v.VisitPriority()
	case 2:
		v.VisitUpdated()
	case 3:
		v.VisitStructural()
	default:
		defect.Raise("agentlistview.Order.Accept", "the zero Order")
	}
}

// RowStyle is how the Agents list draws a row, as agentlistview knows it: avatar, compact, cards or list.
// The zero RowStyle is no style; only its constructors make one, and Accept raises a defect on it.
type RowStyle struct{ rowStyle uint8 }

// RowStyleAvatar is the avatar style: the agent's avatar, its title and time, what it last said and where it runs.
func RowStyleAvatar() RowStyle { return RowStyle{rowStyle: 1} }

// RowStyleCompact is the two-line style: its title and time, then one line of what it last said.
func RowStyleCompact() RowStyle { return RowStyle{rowStyle: 2} }

// RowStyleCards is the state-cards style: a card per agent, its state's colour down the side.
func RowStyleCards() RowStyle { return RowStyle{rowStyle: 3} }

// RowStyleList is the compact list: one line per agent, its state, title and time.
func RowStyleList() RowStyle { return RowStyle{rowStyle: 4} }

// RowStyleVisitor is told which row style it is.
type RowStyleVisitor interface {
	VisitAvatar()
	VisitCompact()
	VisitCards()
	VisitList()
}

// Accept tells v which row style it is; the zero RowStyle is a defect.
func (r RowStyle) Accept(v RowStyleVisitor) {
	switch r.rowStyle {
	case 1:
		v.VisitAvatar()
	case 2:
		v.VisitCompact()
	case 3:
		v.VisitCards()
	case 4:
		v.VisitList()
	default:
		defect.Raise("agentlistview.RowStyle.Accept", "the zero RowStyle")
	}
}
