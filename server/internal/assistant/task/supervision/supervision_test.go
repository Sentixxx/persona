package supervision_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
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

func TestTheZeroRoleIsADefect(t *testing.T) {
	var zero supervision.Role
	raises(t, "supervision.Role.Accept: the zero Role", func() { zero.Accept(nil) })
}

// roleNames is the test's own visitor: it keeps the name of each role it is told.
type roleNames struct{ names []string }

func (r *roleNames) VisitWorker()    { r.names = append(r.names, "worker") }
func (r *roleNames) VisitAssistant() { r.names = append(r.names, "assistant") }

func TestRoleAcceptTellsEachRole(t *testing.T) {
	var got roleNames
	for _, x := range []supervision.Role{supervision.RoleWorker(), supervision.RoleAssistant()} {
		x.Accept(&got)
	}
	if want := []string{"worker", "assistant"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroAvailabilityIsADefect(t *testing.T) {
	var zero supervision.Availability
	raises(t, "supervision.Availability.Accept: the zero Availability", func() { zero.Accept(nil) })
}

// availabilityNames is the test's own visitor: it keeps the name of each availability it is told.
type availabilityNames struct{ names []string }

func (r *availabilityNames) VisitAvailable()  { r.names = append(r.names, "available") }
func (r *availabilityNames) VisitHibernated() { r.names = append(r.names, "hibernated") }
func (r *availabilityNames) VisitArchived()   { r.names = append(r.names, "archived") }

func TestAvailabilityAcceptTellsEachAvailability(t *testing.T) {
	var got availabilityNames
	for _, x := range []supervision.Availability{supervision.AvailabilityAvailable(), supervision.AvailabilityHibernated(), supervision.AvailabilityArchived()} {
		x.Accept(&got)
	}
	if want := []string{"available", "hibernated", "archived"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroResultIsADefect(t *testing.T) {
	var zero supervision.Result
	raises(t, "supervision.Result.Accept: the zero Result", func() { zero.Accept(nil) })
}

// resultNames is the test's own visitor: it keeps the name of each result it is told.
type resultNames struct{ names []string }

func (r *resultNames) VisitChosen()           { r.names = append(r.names, "chosen") }
func (r *resultNames) VisitUnbound()          { r.names = append(r.names, "unbound") }
func (r *resultNames) VisitNoAncestor()       { r.names = append(r.names, "no_ancestor") }
func (r *resultNames) VisitNoCommonAncestor() { r.names = append(r.names, "no_common_ancestor") }
func (r *resultNames) VisitBrokenTree()       { r.names = append(r.names, "broken_tree") }

func TestResultAcceptTellsEachResult(t *testing.T) {
	var got resultNames
	for _, x := range []supervision.Result{supervision.ResultChosen(), supervision.ResultUnbound(), supervision.ResultNoAncestor(), supervision.ResultNoCommonAncestor(), supervision.ResultBrokenTree()} {
		x.Accept(&got)
	}
	if want := []string{"chosen", "unbound", "no_ancestor", "no_common_ancestor", "broken_tree"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
