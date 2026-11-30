package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTierSkipsCachedSessionQuotaUntilReset(t *testing.T) {
	for _, launcher := range []string{"agy", "codex"} {
		t.Run(launcher, func(t *testing.T) {
			s, f := pickerService(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: launcher}, {Launcher: "fast"}}}})
			f.launcherList = append(f.launcherList, proto.Launcher{Name: launcher})
			d := newFleetDevs()
			d.add("server", "server")
			s.devs = d
			now := time.Now().UTC()
			reset := now.Add(72 * time.Hour)
			sess := proto.Session{SessionID: "limited", Launcher: launcher, UpdatedAt: now.Add(-time.Hour), TurnError: "Individual quota reached. Resets in 72h.", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
			d.setSessions("server", []proto.Session{sess})
			ctx := context.Background()
			pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
			if err != nil || pick.Tier.Launcher != "fast" {
				t.Fatalf("limited launcher selected: %+v %v", pick, err)
			}
			raw, _ := json.Marshal(pick.dispatch())
			var restored TaskDispatch
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			note := taskPlanRoutingNotes([]PlanTask{{Title: "Check", Dispatch: &restored}})
			if !strings.Contains(note, "usage_limit") || !strings.Contains(note, reset.Format(time.RFC3339)) {
				t.Fatalf("task_plan receipt lacks skip/reset: %s", note)
			}
			if !strings.Contains(string(raw), "usage_limit") || !strings.Contains(string(raw), reset.Format(time.RFC3339)) {
				t.Fatalf("receipt lacks skip/reset: %s", raw)
			}
			// A pace-ranked tier may put the healthy fallback first; the later exhausted candidate still needs a reason.
			prof := ModelProfile{ID: "reverse", Tiers: map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: "fast"}, {Launcher: launcher}}}}}
			reverse, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Profile: &prof})
			if err != nil || reverse.Tier.Launcher != "fast" || !strings.Contains(taskPlanRoutingNotes([]PlanTask{{Dispatch: reverse.dispatch()}}), "usage_limit") {
				t.Fatalf("later exhausted candidate has no receipt: %+v %v", reverse, err)
			}
			if len(f.checked) != 0 {
				t.Fatalf("known limit probed: %v", f.checked)
			}
			// The reset releases the launcher even if the stopped session is still listed.
			past := now.Add(-time.Minute)
			sess.TurnErrorResetsAt = &past
			d.setSessions("server", []proto.Session{sess})
			editHealth(s, "server", launcher, func(r *LauncherHealth) { r.ResetsAt = &past })
			if _, bad := s.launcherUnusable(ctx, "server", launcher); bad {
				t.Fatal("expired limit blocks start")
			}
			// An old stopped session cannot undo a successful check made after its turn.
			sess.TurnErrorResetsAt = &reset
			d.setSessions("server", []proto.Session{sess})
			s.recordHealth(ctx, "server", launcher, healthResult{ok: true, source: healthSourceCheck})
			if _, bad := s.launcherUnusable(ctx, "server", launcher); bad {
				t.Fatal("old session erased newer success")
			}
		})
	}
}

func TestHealthRecognizesIndividualQuota(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	r := s.recordHealth(context.Background(), "box", "agy", healthResult{err: "API Error: Individual quota reached. Resets in 72h.", source: healthSourceCheck})
	if r.Kind != errKindUsageLimit || !r.unusable() || r.repairNow() || r.ResetsAt == nil || time.Until(*r.ResetsAt) < 71*time.Hour {
		t.Fatalf("quota treated as repairable failure: %+v", r)
	}
	if classifyLauncherError("API Error: 429 quota reached") == errKindUsageLimit {
		t.Fatal("generic gateway quota misclassified")
	}
}
