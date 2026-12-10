package evidence

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// ProofFreshness compares a PR claim to a provider observation. A merge is
// terminal proof; an unmerged PR needs a pinned, current head. The adapter also
// compares the last version change with the proof timestamp to detect ABA moves.
func ProofFreshness(claim, head Version, state State) Freshness {
	state.known("evidence.ProofFreshness")
	if state == StateMerged() {
		return FreshnessFresh()
	}
	if claim == ParseVersion("") || head == ParseVersion("") {
		return FreshnessMissing()
	}
	if claim != head {
		return FreshnessStale()
	}
	return FreshnessFresh()
}

// AllowsObservation refuses older or equal-time conflicting observations and prevents
// a confirmed merge reverting to an open/closed state.
func (current State) AllowsObservation(incoming State, previous, next instant.Instant) bool {
	current.known("evidence.State.AllowsObservation")
	incoming.known("evidence.State.AllowsObservation")
	return previous.Before(next) && (current != StateMerged() || incoming == StateMerged())
}

func (s State) known(op string) {
	if s.state < 1 || s.state > 3 {
		defect.Raise(op, "the zero State")
	}
}
