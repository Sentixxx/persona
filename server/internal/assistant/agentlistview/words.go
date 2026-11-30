package agentlistview

import "github.com/nwverse/persona/server/internal/domainkit/outcome"

// ParseGrouping is the grouping raw names (the words the clients offer: repo, space, todo, state, machine, app, recent,
// direction); any other word, "" included, is invalid, so a value nobody knows is never saved.
func ParseGrouping(raw string) (out outcome.Of[Grouping, Fail]) {
	switch raw {
	case "repo":
		return out.Ok(GroupingRepo())
	case "space":
		return out.Ok(GroupingSpace())
	case "todo":
		return out.Ok(GroupingTodo())
	case "state":
		return out.Ok(GroupingState())
	case "machine":
		return out.Ok(GroupingMachine())
	case "app":
		return out.Ok(GroupingApp())
	case "recent":
		return out.Ok(GroupingRecent())
	case "direction":
		return out.Ok(GroupingDirection())
	default:
		return out.Err(wrong("grouping.invalid", "grouping"))
	}
}

// ParseOrder is the order raw names: priority (the hub's rank, then the latest update), updated (the latest update
// only) or structural (the stable order of computers, tabs and panes); any other word, "" included, is invalid.
func ParseOrder(raw string) (out outcome.Of[Order, Fail]) {
	switch raw {
	case "priority":
		return out.Ok(OrderPriority())
	case "updated":
		return out.Ok(OrderUpdated())
	case "structural":
		return out.Ok(OrderStructural())
	default:
		return out.Err(wrong("order.invalid", "order"))
	}
}

// ReadsAsActivity says whether o is what the older "sort by activity" switch turned on: the updated order alone. Its
// off stands for the structural order (OrderStructural), what the web listed with it off.
func (o Order) ReadsAsActivity() bool {
	o.Accept(knownOrder{})
	return o == OrderUpdated()
}

// knownOrder is told an order and does nothing: Accept raises the defect on the zero Order before anything reads it.
type knownOrder struct{}

func (knownOrder) VisitPriority()   {}
func (knownOrder) VisitUpdated()    {}
func (knownOrder) VisitStructural() {}

// ParseRowStyle is the row style raw names (the iPhone's words: avatar, compact, cards, list); any other word, ""
// included, is invalid.
func ParseRowStyle(raw string) (out outcome.Of[RowStyle, Fail]) {
	switch raw {
	case "avatar":
		return out.Ok(RowStyleAvatar())
	case "compact":
		return out.Ok(RowStyleCompact())
	case "cards":
		return out.Ok(RowStyleCards())
	case "list":
		return out.Ok(RowStyleList())
	default:
		return out.Err(wrong("row_style.invalid", "rowStyle"))
	}
}
