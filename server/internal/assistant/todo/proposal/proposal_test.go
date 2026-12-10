package proposal_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/proposal"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// someFingerprint is a valid fingerprint.
func someFingerprint(t *testing.T) proposal.Fingerprint {
	t.Helper()
	return domaintest.Ok(t, proposal.ParseFingerprint("fingerprint 1"))
}

func TestParseFingerprintNeverMakesTheZeroFingerprint(t *testing.T) {
	var zero proposal.Fingerprint
	if someFingerprint(t) == zero {
		t.Error("ParseFingerprint made the zero Fingerprint")
	}
}

func TestParseFingerprintRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, proposal.ParseFingerprint(" "))
	if want := "invalid proposal.fingerprint.empty fingerprint"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
