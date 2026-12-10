package proposaladapt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/proposal"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// A fact's canonical bytes omit collection timestamps and incidental ordering.
type factRecord struct {
	criterion, state, canonical string
	at                          time.Time
}

// AppendFact adds one provider fact to the adapter's input record.
func AppendFact(r Record, f Record) Record {
	raw, _ := json.Marshal([]string{f.Criterion, f.Artifact, f.State, f.Head, f.ChangedAt.UTC().Format(time.RFC3339Nano)})
	r.Facts = append(r.Facts, factRecord{criterion: f.Criterion, state: f.State, at: f.ChangedAt, canonical: string(raw)})
	return r
}

// Build produces a stable, order-independent fingerprint. Each required
// criterion needs terminal proof; observing the same facts again is no change.
func Build(r Record) Record {
	facts := slices.Clone(r.Facts)
	slices.SortFunc(facts, func(a, b factRecord) int { return strings.Compare(a.canonical, b.canonical) })
	facts = slices.CompactFunc(facts, func(a, b factRecord) bool { return a.canonical == b.canonical })
	canonical := make([]string, 0, len(facts))
	for _, f := range facts {
		canonical = append(canonical, f.canonical)
	}
	raw, _ := json.Marshal(canonical)
	sum := sha256.Sum256(raw)
	fp, err := outcome.Unpack(proposal.ParseFingerprint(hex.EncodeToString(sum[:])))
	if err != nil {
		return r
	}
	r.Fingerprint = Store(fp).Fingerprint
	r.EvidenceAt = time.Time{}
	r.Ready = len(r.Criteria) > 0 && len(facts) > 0
	for _, id := range r.Criteria {
		found := false
		for _, f := range facts {
			if f.criterion != id {
				continue
			}
			found = true
			if f.state != "merged" || !fp.AllowsRound(instant.At(f.at), instant.At(r.ReopenedAt)) {
				r.Ready = false
			}
			if r.EvidenceAt.IsZero() || f.at.Before(r.EvidenceAt) {
				r.EvidenceAt = f.at
			}
			if f.at.After(r.Watermark) {
				r.Watermark = f.at
			}
		}
		if !found {
			r.Ready = false
		}
	}
	return r
}
