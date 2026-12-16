package team_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/team"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// someDirectiveID is a valid directive id.
func someDirectiveID(t *testing.T) team.DirectiveID {
	t.Helper()
	return domaintest.Ok(t, team.ParseDirectiveID("directive_1"))
}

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

func TestParseDirectiveIDNeverMakesTheZeroDirectiveID(t *testing.T) {
	var zero team.DirectiveID
	if someDirectiveID(t) == zero {
		t.Error("ParseDirectiveID made the zero DirectiveID")
	}
}

func TestParseDirectiveIDRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, team.ParseDirectiveID(" "))
	if want := "invalid team.directive.invalid directive"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheZeroStateIsADefect(t *testing.T) {
	var zero team.State
	raises(t, "team.State.Accept: the zero State", func() { zero.Accept(nil) })
}

// stateNames is the test's own visitor: it keeps the name of each state it is told.
type stateNames struct{ names []string }

func (r *stateNames) VisitProposed()         { r.names = append(r.names, "proposed") }
func (r *stateNames) VisitAwaitingApproval() { r.names = append(r.names, "awaiting_approval") }
func (r *stateNames) VisitDispatching()      { r.names = append(r.names, "dispatching") }
func (r *stateNames) VisitDispatched()       { r.names = append(r.names, "dispatched") }
func (r *stateNames) VisitSettled()          { r.names = append(r.names, "settled") }
func (r *stateNames) VisitRejected()         { r.names = append(r.names, "rejected") }
func (r *stateNames) VisitFailed()           { r.names = append(r.names, "failed") }

func TestStateAcceptTellsEachState(t *testing.T) {
	var got stateNames
	for _, x := range []team.State{team.StateProposed(), team.StateAwaitingApproval(), team.StateDispatching(), team.StateDispatched(), team.StateSettled(), team.StateRejected(), team.StateFailed()} {
		x.Accept(&got)
	}
	if want := []string{"proposed", "awaiting_approval", "dispatching", "dispatched", "settled", "rejected", "failed"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
