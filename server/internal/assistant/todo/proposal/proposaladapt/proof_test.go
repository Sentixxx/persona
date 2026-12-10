package proposaladapt_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/proposal/proposaladapt"
)

func TestFingerprintAndReopenBoundary(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	a := proposaladapt.Record{Criterion: "a", Artifact: "pr1", State: "merged", Head: "abc", ChangedAt: at}
	b := proposaladapt.Record{Criterion: "b", Artifact: "pr2", State: "merged", Head: "def", ChangedAt: at.Add(time.Second)}
	build := func(facts []proposaladapt.Record, reopen time.Time) proposaladapt.Record {
		r := proposaladapt.Record{Criteria: []string{"a", "b"}, ReopenedAt: reopen}
		for _, f := range facts {
			r = proposaladapt.AppendFact(r, f)
		}
		return proposaladapt.Build(r)
	}
	first := build([]proposaladapt.Record{a, b}, time.Time{})
	reordered := build([]proposaladapt.Record{b, a, a}, time.Time{})
	if !first.Ready || first.Fingerprint != reordered.Fingerprint || !first.EvidenceAt.Equal(at) {
		t.Fatalf("unstable fingerprint: %+v %+v", first, reordered)
	}
	for _, reopen := range []time.Time{at, at.Add(time.Minute)} {
		if got := build([]proposaladapt.Record{a, b}, reopen); got.Ready || got.Fingerprint != first.Fingerprint {
			t.Fatalf("old evidence revived across reopen: %+v", got)
		}
	}
	a.State = "open"
	if got := build([]proposaladapt.Record{a, b}, time.Time{}); got.Ready || got.Fingerprint == first.Fingerprint {
		t.Fatalf("nonterminal fact proposed: %+v", got)
	}
	if got := build([]proposaladapt.Record{b}, time.Time{}); got.Ready {
		t.Fatal("missing criterion proposed")
	}
	a.State = "merged"
	a.ChangedAt = at.Add(time.Hour)
	b.ChangedAt = at.Add(time.Hour)
	if got := build([]proposaladapt.Record{a, b}, at.Add(time.Minute)); !got.Ready || got.Fingerprint == first.Fingerprint {
		t.Fatalf("fresh round was refused: %+v", got)
	}
}
