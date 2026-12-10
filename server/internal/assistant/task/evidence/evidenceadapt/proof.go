package evidenceadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/task/evidence"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

func state(raw string) (evidence.State, error) {
	switch raw {
	case "open":
		return evidence.StateOpen(), nil
	case "closed":
		return evidence.StateClosed(), nil
	case "merged":
		return evidence.StateMerged(), nil
	}
	var zero evidence.State
	return zero, errState{}
}

type errState struct{}

func (errState) Error() string { return "unknown PR state" }

// Compare projects freshness from pinned and provider versions. A changed head
// after the claim invalidates proof even if the head later returns to its old OID.
func Compare(r Record) Record {
	st, err := state(r.State)
	if err != nil {
		r.Freshness = "missing"
		return r
	}
	f := evidence.ProofFreshness(evidence.ParseVersion(r.Version), evidence.ParseVersion(r.Head), st)
	switch f {
	case evidence.FreshnessFresh():
		r.Freshness = "fresh"
	case evidence.FreshnessStale():
		r.Freshness = "stale"
	default:
		r.Freshness = "missing"
	}
	if st != evidence.StateMerged() && r.ChangedAt.After(r.ProofAt) && r.Freshness != "missing" {
		r.Freshness = "stale"
	}
	return r
}

// Observe decides whether a new provider reading can advance the observation.
func Observe(r Record) Record {
	a, err := state(r.State)
	if err != nil {
		return r
	}
	b, err := state(r.NextState)
	if err != nil {
		return r
	}
	r.Allowed = a.AllowsObservation(b, instant.At(r.ObservedAt), instant.At(r.NextAt))
	return r
}
