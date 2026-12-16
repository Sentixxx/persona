package team

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// CanTransition reports whether next may immediately follow state.
func (state State) CanTransition(next State) bool {
	if state == (State{}) || next == (State{}) {
		defect.Raise("team.State.CanTransition", "the zero State")
	}
	switch state {
	case StateProposed():
		return next == StateAwaitingApproval() || next == StateDispatching() || next == StateRejected()
	case StateAwaitingApproval():
		return next == StateDispatching() || next == StateRejected()
	case StateDispatching():
		return next == StateDispatched() || next == StateFailed()
	case StateDispatched():
		return next == StateSettled() || next == StateFailed()
	default:
		return false
	}
}

// Delivery is the evidence for this directive's key. The zero Delivery is unconfirmed.
type Delivery struct{ delivery uint8 }

func DeliveryUnconfirmed() Delivery { return Delivery{} }
func DeliveryConfirmed() Delivery   { return Delivery{delivery: 1} }

// Recovery specifies how to resume a directive. The zero Recovery is invalid.
type Recovery struct{ recovery string }

func RecoveryDispatch() Recovery       { return Recovery{recovery: "dispatch"} }
func RecoveryHold() Recovery           { return Recovery{recovery: "hold"} }
func RecoveryMarkDispatched() Recovery { return Recovery{recovery: "mark_dispatched"} }
func RecoveryRedeliver() Recovery      { return Recovery{recovery: "redeliver"} }
func RecoveryNone() Recovery           { return Recovery{recovery: "none"} }

// Wire is the action word for the manager.
func (action Recovery) Wire() string { return action.recovery }

// Recover never resends a confirmed delivery or advances a pending approval.
func Recover(state State, delivery Delivery) Recovery {
	switch state {
	case StateProposed():
		return RecoveryDispatch()
	case StateAwaitingApproval():
		return RecoveryHold()
	case StateDispatching():
		if delivery == DeliveryConfirmed() {
			return RecoveryMarkDispatched()
		}
		return RecoveryRedeliver()
	case StateDispatched(), StateSettled(), StateRejected(), StateFailed():
		return RecoveryNone()
	default:
		defect.Raise("team.Recover", "the zero State")
		return Recovery{}
	}
}
