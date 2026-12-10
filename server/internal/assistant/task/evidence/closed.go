package evidence

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Freshness is a freshness as evidence knows it: fresh, missing or stale. The zero Freshness is no freshness; only its
// constructors make one, and Accept raises a defect on it.
type Freshness struct{ freshness uint8 }

// FreshnessFresh is the fresh freshness.
func FreshnessFresh() Freshness { return Freshness{freshness: 1} }

// FreshnessMissing is the missing freshness.
func FreshnessMissing() Freshness { return Freshness{freshness: 2} }

// FreshnessStale is the stale freshness.
func FreshnessStale() Freshness { return Freshness{freshness: 3} }

// FreshnessVisitor is told which freshness it is.
type FreshnessVisitor interface {
	VisitFresh()
	VisitMissing()
	VisitStale()
}

// Accept tells v which freshness it is; the zero Freshness is a defect.
func (x Freshness) Accept(v FreshnessVisitor) {
	switch x.freshness {
	case 1:
		v.VisitFresh()
	case 2:
		v.VisitMissing()
	case 3:
		v.VisitStale()
	default:
		defect.Raise("evidence.Freshness.Accept", "the zero Freshness")
	}
}

// State is a state as evidence knows it: open, closed or merged. The zero State is no state; only its constructors make
// one, and Accept raises a defect on it.
type State struct{ state uint8 }

// StateOpen is the open state.
func StateOpen() State { return State{state: 1} }

// StateClosed is the closed state.
func StateClosed() State { return State{state: 2} }

// StateMerged is the merged state.
func StateMerged() State { return State{state: 3} }

// StateVisitor is told which state it is.
type StateVisitor interface {
	VisitOpen()
	VisitClosed()
	VisitMerged()
}

// Accept tells v which state it is; the zero State is a defect.
func (x State) Accept(v StateVisitor) {
	switch x.state {
	case 1:
		v.VisitOpen()
	case 2:
		v.VisitClosed()
	case 3:
		v.VisitMerged()
	default:
		defect.Raise("evidence.State.Accept", "the zero State")
	}
}
