package agentlistview_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentlistview"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// raises fails the test unless do raises the defect want ("<op>: <cause>").
func raises(t *testing.T, want string, do func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if d, ok := r.(defect.Defect); !ok || d.Error() != want {
			t.Errorf("raised %v, want the defect %q", r, want)
		}
	}()
	do()
}

func TestTheZeroGroupingIsADefect(t *testing.T) {
	var zero agentlistview.Grouping
	raises(t, "agentlistview.Grouping.Accept: the zero Grouping", func() { zero.Accept(nil) })
}

// groupingNames is the test's own visitor: it keeps the name of each grouping it is told.
type groupingNames struct{ names []string }

func (r *groupingNames) VisitRepo()      { r.names = append(r.names, "repo") }
func (r *groupingNames) VisitSpace()     { r.names = append(r.names, "space") }
func (r *groupingNames) VisitTodo()      { r.names = append(r.names, "todo") }
func (r *groupingNames) VisitState()     { r.names = append(r.names, "state") }
func (r *groupingNames) VisitMachine()   { r.names = append(r.names, "machine") }
func (r *groupingNames) VisitApp()       { r.names = append(r.names, "app") }
func (r *groupingNames) VisitRecent()    { r.names = append(r.names, "recent") }
func (r *groupingNames) VisitDirection() { r.names = append(r.names, "direction") }

func TestGroupingAcceptTellsEachGrouping(t *testing.T) {
	var got groupingNames
	for _, x := range []agentlistview.Grouping{agentlistview.GroupingRepo(), agentlistview.GroupingSpace(), agentlistview.GroupingTodo(), agentlistview.GroupingState(), agentlistview.GroupingMachine(), agentlistview.GroupingApp(), agentlistview.GroupingRecent(), agentlistview.GroupingDirection()} {
		x.Accept(&got)
	}
	if want := []string{"repo", "space", "todo", "state", "machine", "app", "recent", "direction"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroOrderIsADefect(t *testing.T) {
	var zero agentlistview.Order
	raises(t, "agentlistview.Order.Accept: the zero Order", func() { zero.Accept(nil) })
}

// orderNames is the test's own visitor: it keeps the name of each order it is told.
type orderNames struct{ names []string }

func (r *orderNames) VisitPriority()   { r.names = append(r.names, "priority") }
func (r *orderNames) VisitUpdated()    { r.names = append(r.names, "updated") }
func (r *orderNames) VisitStructural() { r.names = append(r.names, "structural") }

func TestOrderAcceptTellsEachOrder(t *testing.T) {
	var got orderNames
	for _, x := range []agentlistview.Order{agentlistview.OrderPriority(), agentlistview.OrderUpdated(), agentlistview.OrderStructural()} {
		x.Accept(&got)
	}
	if want := []string{"priority", "updated", "structural"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestParseGroupingKnowsEveryWordAndRefusesTheRest(t *testing.T) {
	for _, word := range []string{"repo", "space", "todo", "state", "machine", "app", "recent", "direction"} {
		g, f := outcome.Unpack(agentlistview.ParseGrouping(word))
		if f != nil {
			t.Fatalf("ParseGrouping(%q) failed: %v", word, f)
		}
		var got groupingNames
		g.Accept(&got)
		if !slices.Equal(got.names, []string{word}) {
			t.Errorf("ParseGrouping(%q) told %q", word, got.names)
		}
	}
	for _, word := range []string{"", "Machine", " machine", "project", "by_machine"} {
		if _, f := outcome.Unpack(agentlistview.ParseGrouping(word)); f == nil {
			t.Errorf("ParseGrouping(%q) passed, want a failure", word)
		}
	}
}

func TestParseOrderKnowsEveryWordAndRefusesTheRest(t *testing.T) {
	for _, word := range []string{"priority", "updated", "structural"} {
		o, f := outcome.Unpack(agentlistview.ParseOrder(word))
		if f != nil {
			t.Fatalf("ParseOrder(%q) failed: %v", word, f)
		}
		var got orderNames
		o.Accept(&got)
		if !slices.Equal(got.names, []string{word}) {
			t.Errorf("ParseOrder(%q) told %q", word, got.names)
		}
	}
	for _, word := range []string{"", "state", "Updated", "activity"} {
		if _, f := outcome.Unpack(agentlistview.ParseOrder(word)); f == nil {
			t.Errorf("ParseOrder(%q) passed, want a failure", word)
		}
	}
}

func TestOnlyTheUpdatedOrderReadsAsActivity(t *testing.T) {
	if !agentlistview.OrderUpdated().ReadsAsActivity() {
		t.Error("updated should read as the activity switch on")
	}
	if agentlistview.OrderPriority().ReadsAsActivity() || agentlistview.OrderStructural().ReadsAsActivity() {
		t.Error("priority and structural should read as the activity switch off")
	}
	var zero agentlistview.Order
	raises(t, "agentlistview.Order.Accept: the zero Order", func() { zero.ReadsAsActivity() })
}

// rowStyleNames is the test's own visitor: it keeps the name of each row style it is told.
type rowStyleNames struct{ names []string }

func (r *rowStyleNames) VisitAvatar()  { r.names = append(r.names, "avatar") }
func (r *rowStyleNames) VisitCompact() { r.names = append(r.names, "compact") }
func (r *rowStyleNames) VisitCards()   { r.names = append(r.names, "cards") }
func (r *rowStyleNames) VisitList()    { r.names = append(r.names, "list") }

func TestTheZeroRowStyleIsADefect(t *testing.T) {
	var zero agentlistview.RowStyle
	raises(t, "agentlistview.RowStyle.Accept: the zero RowStyle", func() { zero.Accept(nil) })
}

func TestParseRowStyleKnowsEveryWordAndRefusesTheRest(t *testing.T) {
	var got rowStyleNames
	for _, word := range []string{"avatar", "compact", "cards", "list"} {
		r, f := outcome.Unpack(agentlistview.ParseRowStyle(word))
		if f != nil {
			t.Fatalf("ParseRowStyle(%q) failed: %v", word, f)
		}
		r.Accept(&got)
	}
	if want := []string{"avatar", "compact", "cards", "list"}; !slices.Equal(got.names, want) {
		t.Errorf("told %q, want %q", got.names, want)
	}
	for _, word := range []string{"", "Cards", "thin", "two_lines"} {
		if _, f := outcome.Unpack(agentlistview.ParseRowStyle(word)); f == nil {
			t.Errorf("ParseRowStyle(%q) passed, want a failure", word)
		}
	}
}
