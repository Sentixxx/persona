package agenthighlights

import (
	"math"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ViewRank is the session's authoritative view rank (lower is more urgent). The zero ViewRank is rank 0, a real rank.
type ViewRank struct{ viewRank int }

// ParseViewRank constructs a non-negative ViewRank.
func ParseViewRank(n int) (out outcome.Of[ViewRank, Fail]) {
	if n < 0 {
		return out.Err(wrongValue("agenthighlights.view_rank.negative", "viewRank"))
	}
	return out.Ok(ViewRank{viewRank: n})
}

// OpenEMA is a non-negative finite 7-day visit frequency score. The zero OpenEMA is 0 visits, a real value.
type OpenEMA struct{ openEMA float64 }

// ParseOpenEMA validates a finite non-negative visit frequency EMA.
func ParseOpenEMA(v float64) (out outcome.Of[OpenEMA, Fail]) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return out.Err(wrongValue("agenthighlights.open_ema.invalid", "openEMA"))
	}
	return out.Ok(OpenEMA{openEMA: v})
}

// Score is the numeric ranking score of a highlighted item. The zero Score is 0.0, a real score.
type Score struct{ score float64 }

func newScore(v float64) Score {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		defect.Raise("agenthighlights.newScore", "non-finite score")
	}
	return Score{score: math.Round(v*10) / 10}
}

func (s Score) halfPointBucket() float64 {
	return math.Round(s.score * 2)
}

// Wire returns the score rounded to 1 decimal place as carried on the wire. Adapters only.
func (s Score) Wire() float64 { return s.score }

// TieKey is the deterministic lexical tie-break key for a session (session ID, then machine ID).
// The zero TieKey is no key; ParseTieKey never makes one and Before raises a defect on it.
type TieKey struct{ tieKey string }

// ParseTieKey builds a TieKey from non-empty session and machine identifiers.
func ParseTieKey(session, machine string) (out outcome.Of[TieKey, Fail]) {
	var parts []fail.Invalid
	parts = appendWrong(parts, strings.TrimSpace(session) != "", "agenthighlights.tie_key.session_empty", "session")
	parts = appendWrong(parts, strings.TrimSpace(machine) != "", "agenthighlights.tie_key.machine_empty", "machine")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(TieKey{tieKey: session + "\x00" + machine})
}

// Before reports whether k sorts lexicographically ahead of other.
func (k TieKey) Before(other TieKey) bool {
	if k.tieKey == "" || other.tieKey == "" {
		defect.Raise("agenthighlights.TieKey.Before", "the zero TieKey")
	}
	return k.tieKey < other.tieKey
}
