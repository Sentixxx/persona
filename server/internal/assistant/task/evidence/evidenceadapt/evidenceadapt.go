package evidenceadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/task/evidence"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"time"
)

// Record is the stored version: plain and tagged, owned by this adapter.
type Record struct {
	Head       string    `json:"head,omitempty"`
	State      string    `json:"state,omitempty"`
	NextState  string    `json:"next_state,omitempty"`
	ObservedAt time.Time `json:"-"`
	NextAt     time.Time `json:"-"`
	ProofAt    time.Time `json:"-"`
	ChangedAt  time.Time `json:"-"`
	Freshness  string    `json:"freshness,omitempty"`
	Allowed    bool      `json:"allowed,omitempty"`
	Version    string    `json:"version,omitempty"`
}

// Restore is the stored version r holds; every text is one.
func Restore(r Record) (out outcome.Of[evidence.Version, fail.Fail]) {
	return out.Ok(evidence.ParseVersion(r.Version))
}

// Store is x as stored.
func Store(x evidence.Version) Record { return Record{Version: x.Wire()} }

// Log is x for a log line, and only for one.
func Log(x evidence.Version) string { return x.Wire() }
