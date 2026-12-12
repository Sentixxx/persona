package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// linkCovers is whether card ix, told, is what Persona Link's summary (linkAttention, as liveLoop works it out next)
// shows for its agent and rings for: the card that stands for the agent, notifying, among the listed items, not in
// More. Only such a card's push may a Persona Link desktop take over from the phone (hub: notifyInteraction): another
// card of the same agent and one past the cap ring nowhere, and one whose row does not say "Needs you" yet is not
// rung for by the next summary.
func (s *Service) linkCovers(ix proto.Interaction) bool {
	agents, ixs, told := s.fleetInputs()
	l := s.lang(context.Background())
	s.fleet.live.roundMu.Lock()
	summary := s.fleet.live.round.LinkAttention(l, agents, ixs, told)
	s.fleet.live.roundMu.Unlock()
	for _, it := range summary.Items {
		if it.InteractionID == ix.ID && it.MachineID == ix.MachineID && it.SessionID == ix.SessionID {
			return it.Notify
		}
	}
	return false
}
