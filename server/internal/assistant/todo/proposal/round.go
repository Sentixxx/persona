package proposal

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// AllowsRound requires actual evidence strictly after the latest reopen. A
// repeat collection of an unchanged fact does not create a new evidence time.
func (f Fingerprint) AllowsRound(evidence, reopened instant.Instant) bool {
	f.known("proposal.Fingerprint.AllowsRound")
	return evidence.Known() && (!reopened.Known() || reopened.Before(evidence))
}
func (f Fingerprint) known(op string) {
	if f.fingerprint == "" {
		defect.Raise(op, "the zero Fingerprint")
	}
}
