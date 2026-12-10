package evidenceadapt_test

import (
	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidenceadapt"
	"testing"
	"time"
)

func TestPRProofFreshness(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, claim, head, state, want string
		changed                        time.Time
	}{
		{"current", "a", "a", "open", "fresh", at.Add(-time.Hour)},
		{"head moved", "a", "b", "open", "stale", at.Add(time.Hour)},
		{"ABA head", "a", "a", "open", "stale", at.Add(time.Hour)},
		{"unpinned", "", "a", "open", "missing", at},
		{"no provider head", "a", "", "open", "missing", at},
		{"merged terminal", "a", "b", "merged", "fresh", at.Add(time.Hour)},
		{"closed is not merged", "a", "b", "closed", "stale", at},
		{"unknown state", "a", "a", "invented", "missing", at},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := evidenceadapt.Compare(evidenceadapt.Record{Version: tc.claim, Head: tc.head, State: tc.state, ProofAt: at, ChangedAt: tc.changed})
			if got.Freshness != tc.want {
				t.Fatalf("%+v want %s", got, tc.want)
			}
		})
	}
}
func TestMonotonicMergeTerminal(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		old, next string
		delta     time.Duration
		want      bool
	}{
		{"open", "merged", time.Second, true}, {"open", "closed", -time.Second, false},
		{"merged", "open", time.Second, false}, {"merged", "closed", time.Second, false},
		{"merged", "merged", time.Second, true}, {"open", "closed", 0, false},
	} {
		got := evidenceadapt.Observe(evidenceadapt.Record{State: tc.old, NextState: tc.next, ObservedAt: at, NextAt: at.Add(tc.delta)})
		if got.Allowed != tc.want {
			t.Fatalf("%+v -> %+v", tc, got)
		}
	}
}
