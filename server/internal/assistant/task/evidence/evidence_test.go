package evidence_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence"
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

func TestParseVersionOfEmptyTextIsTheZeroVersion(t *testing.T) {
	var zero evidence.Version
	if evidence.ParseVersion("") != zero {
		t.Error("ParseVersion of empty text is not an unpinned version")
	}
	if evidence.ParseVersion("version 1") == zero {
		t.Error("ParseVersion of a text made an unpinned version")
	}
}

func TestTheZeroFreshnessIsADefect(t *testing.T) {
	var zero evidence.Freshness
	raises(t, "evidence.Freshness.Accept: the zero Freshness", func() { zero.Accept(nil) })
}

// freshnessNames is the test's own visitor: it keeps the name of each freshness it is told.
type freshnessNames struct{ names []string }

func (r *freshnessNames) VisitFresh()   { r.names = append(r.names, "fresh") }
func (r *freshnessNames) VisitMissing() { r.names = append(r.names, "missing") }
func (r *freshnessNames) VisitStale()   { r.names = append(r.names, "stale") }

func TestFreshnessAcceptTellsEachFreshness(t *testing.T) {
	var got freshnessNames
	for _, x := range []evidence.Freshness{evidence.FreshnessFresh(), evidence.FreshnessMissing(), evidence.FreshnessStale()} {
		x.Accept(&got)
	}
	if want := []string{"fresh", "missing", "stale"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroStateIsADefect(t *testing.T) {
	var zero evidence.State
	raises(t, "evidence.State.Accept: the zero State", func() { zero.Accept(nil) })
}

// stateNames is the test's own visitor: it keeps the name of each state it is told.
type stateNames struct{ names []string }

func (r *stateNames) VisitOpen()   { r.names = append(r.names, "open") }
func (r *stateNames) VisitClosed() { r.names = append(r.names, "closed") }
func (r *stateNames) VisitMerged() { r.names = append(r.names, "merged") }

func TestStateAcceptTellsEachState(t *testing.T) {
	var got stateNames
	for _, x := range []evidence.State{evidence.StateOpen(), evidence.StateClosed(), evidence.StateMerged()} {
		x.Accept(&got)
	}
	if want := []string{"open", "closed", "merged"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
