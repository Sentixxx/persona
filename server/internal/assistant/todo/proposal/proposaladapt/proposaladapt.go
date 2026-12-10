package proposaladapt

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/proposal"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Record is the stored fingerprint: plain and tagged, owned by this adapter.
type Record struct {
	Criterion   string       `json:"-"`
	Artifact    string       `json:"-"`
	State       string       `json:"-"`
	Head        string       `json:"-"`
	ChangedAt   time.Time    `json:"-"`
	Facts       []factRecord `json:"-"`
	Criteria    []string     `json:"-"`
	ReopenedAt  time.Time    `json:"-"`
	EvidenceAt  time.Time    `json:"-"`
	Watermark   time.Time    `json:"-"`
	Ready       bool         `json:"-"`
	Fingerprint string       `json:"fingerprint"`
}

// Restore is the stored fingerprint r holds; one that does not parse fails with proposal's failure.
func Restore(r Record) outcome.Of[proposal.Fingerprint, fail.Fail] {
	return outcome.Widen(proposal.ParseFingerprint(r.Fingerprint))
}

// Store is x as stored.
func Store(x proposal.Fingerprint) Record { return Record{Fingerprint: x.Wire()} }

// Log is x for a log line, and only for one.
func Log(x proposal.Fingerprint) string { return x.Wire() }
