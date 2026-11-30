package inboxoffer

// Menu is the one-tap hand-off asks an item offers, in their order; every item offers the same asks. The zero Menu is
// that menu, as NewMenu makes it.
type Menu struct{}

// NewMenu is the menu of one-tap asks.
func NewMenu() Menu { return Menu{} }

// MenuVisitor is told the menu's asks, one call each, in order.
type MenuVisitor interface {
	VisitPreset(p Preset)
}

// Accept tells v the asks in the order a client draws them. Summarize comes first: it is the ask a hand-off sends when
// the user typed none.
func (Menu) Accept(v MenuVisitor) {
	v.VisitPreset(PresetSummarize())
	v.VisitPreset(PresetBackground())
	v.VisitPreset(PresetHandle())
}
