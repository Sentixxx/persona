package teamadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/team/teamadapt"
)

func TestLifecycle(t *testing.T) {
	if _, err := teamadapt.ParseState("unknown"); err == nil {
		t.Fatal("accepted an unknown state")
	}
	states := []struct {
		name string
		next []string
		miss string
		hit  string
	}{
		{"proposed", []string{"awaiting_approval", "dispatching", "rejected"}, "dispatch", "dispatch"},
		{"awaiting_approval", []string{"dispatching", "rejected"}, "hold", "hold"},
		{"dispatching", []string{"dispatched", "failed"}, "redeliver", "mark_dispatched"},
		{"dispatched", []string{"settled", "failed"}, "none", "none"},
		{"settled", nil, "none", "none"},
		{"rejected", nil, "none", "none"},
		{"failed", nil, "none", "none"},
	}
	for _, from := range states {
		state, err := teamadapt.ParseState(from.name)
		if err != nil || teamadapt.StoreState(state).State != from.name {
			t.Fatalf("round trip for %s failed: %v", from.name, err)
		}
		for _, to := range states {
			next, err := teamadapt.ParseState(to.name)
			if err != nil || state.CanTransition(next) != slices.Contains(from.next, to.name) {
				t.Errorf("wrong transition %s -> %s: %v", from.name, to.name, err)
			}
		}
		if teamadapt.Recover(state, false).Action != from.miss || teamadapt.Recover(state, true).Action != from.hit {
			t.Errorf("wrong recovery for %s", from.name)
		}
	}
}
