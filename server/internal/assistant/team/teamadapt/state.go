package teamadapt

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/team"
)

// ParseState refuses unknown stored states so recovery cannot accidentally dispatch them.
func ParseState(raw string) (team.State, error) {
	for _, state := range [...]team.State{
		team.StateProposed(), team.StateAwaitingApproval(), team.StateDispatching(), team.StateDispatched(),
		team.StateSettled(), team.StateRejected(), team.StateFailed(),
	} {
		if StoreState(state).State == raw {
			return state, nil
		}
	}
	var unknown team.State
	return unknown, fmt.Errorf("unknown directive state %q", raw)
}

type stateWord struct{ word string }

func (word *stateWord) VisitProposed()         { word.word = "proposed" }
func (word *stateWord) VisitAwaitingApproval() { word.word = "awaiting_approval" }
func (word *stateWord) VisitDispatching()      { word.word = "dispatching" }
func (word *stateWord) VisitDispatched()       { word.word = "dispatched" }
func (word *stateWord) VisitSettled()          { word.word = "settled" }
func (word *stateWord) VisitRejected()         { word.word = "rejected" }
func (word *stateWord) VisitFailed()           { word.word = "failed" }

// StoreState spells state as the database stores it.
func StoreState(state team.State) Record {
	var name stateWord
	state.Accept(&name)
	return Record{State: name.word}
}

// Recover returns the next action. Redelivery must reuse the original key.
func Recover(state team.State, delivered bool) Record {
	evidence := team.DeliveryUnconfirmed()
	if delivered {
		evidence = team.DeliveryConfirmed()
	}
	return Record{Action: team.Recover(state, evidence).Wire()}
}
