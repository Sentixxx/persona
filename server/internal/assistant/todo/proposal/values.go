package proposal

import (
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Fingerprint is a fingerprint as proposal knows it. The zero Fingerprint is no fingerprint; ParseFingerprint never
// makes one.
type Fingerprint struct{ fingerprint string }

// ParseFingerprint is the fingerprint raw names; empty text is invalid.
func ParseFingerprint(raw string) (out outcome.Of[Fingerprint, Fail]) {
	if parts := fingerprintRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Fingerprint{fingerprint: raw})
}

// fingerprintRule adds what is wrong with raw as a fingerprint to parts.
func fingerprintRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "proposal.fingerprint.empty", "fingerprint")
}

// Wire is the fingerprint as the wire carries it. Adapters only.
func (x Fingerprint) Wire() string { return x.fingerprint }
