package team

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// State is a state as team knows it: proposed, awaiting approval, dispatching, dispatched, settled, rejected or failed.
// The zero State is no state; only its constructors make one, and Accept raises a defect on it.
type State struct{ state uint8 }

// StateProposed is the proposed state.
func StateProposed() State { return State{state: 1} }

// StateAwaitingApproval is the awaiting approval state.
func StateAwaitingApproval() State { return State{state: 2} }

// StateDispatching is the dispatching state.
func StateDispatching() State { return State{state: 3} }

// StateDispatched is the dispatched state.
func StateDispatched() State { return State{state: 4} }

// StateSettled is the settled state.
func StateSettled() State { return State{state: 5} }

// StateRejected is the rejected state.
func StateRejected() State { return State{state: 6} }

// StateFailed is the failed state.
func StateFailed() State { return State{state: 7} }

// StateVisitor is told which state it is.
type StateVisitor interface {
	VisitProposed()
	VisitAwaitingApproval()
	VisitDispatching()
	VisitDispatched()
	VisitSettled()
	VisitRejected()
	VisitFailed()
}

// Accept tells v which state it is; the zero State is a defect.
func (x State) Accept(v StateVisitor) {
	switch x.state {
	case 1:
		v.VisitProposed()
	case 2:
		v.VisitAwaitingApproval()
	case 3:
		v.VisitDispatching()
	case 4:
		v.VisitDispatched()
	case 5:
		v.VisitSettled()
	case 6:
		v.VisitRejected()
	case 7:
		v.VisitFailed()
	default:
		defect.Raise("team.State.Accept", "the zero State")
	}
}
