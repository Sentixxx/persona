package duegroups_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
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

func TestTheZeroGroupIsADefect(t *testing.T) {
	var zero duegroups.Group
	raises(t, "duegroups.Group.Accept: the zero Group", func() { zero.Accept(nil) })
}

// groupNames is the test's own visitor: it keeps the name of each group it is told.
type groupNames struct{ names []string }

func (r *groupNames) VisitOverdue()  { r.names = append(r.names, "overdue") }
func (r *groupNames) VisitToday()    { r.names = append(r.names, "today") }
func (r *groupNames) VisitTomorrow() { r.names = append(r.names, "tomorrow") }
func (r *groupNames) VisitThisWeek() { r.names = append(r.names, "this_week") }
func (r *groupNames) VisitLater()    { r.names = append(r.names, "later") }
func (r *groupNames) VisitNone()     { r.names = append(r.names, "none") }

func TestGroupAcceptTellsEachGroup(t *testing.T) {
	var got groupNames
	for _, x := range []duegroups.Group{duegroups.GroupOverdue(), duegroups.GroupToday(), duegroups.GroupTomorrow(), duegroups.GroupThisWeek(), duegroups.GroupLater(), duegroups.GroupNone()} {
		x.Accept(&got)
	}
	if want := []string{"overdue", "today", "tomorrow", "this_week", "later", "none"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
