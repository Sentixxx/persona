package assistant

import (
	"strings"
	"testing"
)

func TestAcceptanceGapsDeferredScopeAliases(t *testing.T) {
	const criterion = "PR 合并到 master"
	longEvidence := strings.Repeat("The local observations and detailed evidence remain available. ", 6) + "production sign-off pending"
	if len(longEvidence) <= 300 {
		t.Fatal("test evidence must exceed the error's clipped preview")
	}
	for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
		for _, scenario := range []string{"long evidence by criterion", "unmet by criterion", "closeout by title", "closeout by notes"} {
			t.Run(policy+"/"+scenario, func(t *testing.T) {
				reply := "The available work is complete."
				checks := metChecks()
				scope := criterion
				title, notes := "Follow up the remaining check", ""
				switch scenario {
				case "long evidence by criterion":
					checks[0] = ReviewCheck{Criterion: criterion, Met: true, Evidence: longEvidence}
				case "unmet by criterion":
					checks[0] = ReviewCheck{Criterion: criterion, Met: false, Evidence: "Not run"}
				case "closeout by title":
					reply = gapReport("Missing", "Production sign-off and validation")
					title, scope = "Production validation", "Track production validation separately"
				case "closeout by notes":
					reply = gapReport("Waiting", "Production sign-off and validation")
					title, notes = "Follow-up actions", "Production validation on a real release"
					scope = "Track production validation separately"
				}
				s, _, todo := acceptanceGapTask(t, reply)
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				next := createRequestAndPiece(t, s, "conv1", title, notes, todo.ID, nil)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "checks": checks, "note": "Remaining work transferred to the linked follow-up.",
					"deferred_scope": scope, "follow_up_todo_id": next.ID,
				}))
				if err != nil {
					t.Fatalf("explicit criterion/follow-up disposition refused: %v", err)
				}
				if cur := todoNow(s, todo.ID); cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
					t.Fatalf("valid disposition did not accept: %+v", cur.Supervision)
				}
			})
		}
	}
}

func TestAcceptanceGapsDeferredScopeAliasRejectsWrongHandoff(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
		for _, route := range []string{"unlinked", "closed", "semantically unrelated"} {
			t.Run(policy+"/"+route, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production sign-off and validation"))
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				parent, title, scope := todo.ID, "Production validation", "Production validation"
				switch route {
				case "unlinked":
					parent = ""
				case "semantically unrelated":
					title, scope = "Documentation polish", "Documentation polish"
				}
				next := createRequestAndPiece(t, s, "conv1", title, "", parent, nil)
				if route == "closed" {
					if closed, err := s.reviewDoneTodo(t.Context(), next.ID, "No longer needed", false); err != nil || !closed {
						t.Fatalf("close follow-up: closed=%v err=%v", closed, err)
					}
				}
				before := len(todoNow(s, todo.ID).Supervision.Reviews)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "checks": metChecks(), "note": "Transferred elsewhere.",
					"deferred_scope": scope, "follow_up_todo_id": next.ID,
				}))
				if err == nil || todoNow(s, todo.ID).DoneAt != nil || len(todoNow(s, todo.ID).Supervision.Reviews) != before {
					t.Fatalf("%s follow-up incorrectly covered the gap: err=%v", route, err)
				}
				if route == "semantically unrelated" && !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("unrelated hand-off failed for the wrong reason: %v", err)
				}
				if route != "semantically unrelated" && !strings.Contains(err.Error(), "must be open and linked") {
					t.Fatalf("%s follow-up failed for the wrong reason: %v", route, err)
				}
			})
		}
	}
}

func TestAcceptanceGapsCriterionAliasDoesNotCoverAnotherCheck(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
		t.Run(policy, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			checks := metChecks()
			checks[0].Evidence = "Local checks passed; production validation pending"
			otherCriterion := checks[1].Criterion
			next := createRequestAndPiece(t, s, "conv1", otherCriterion, "", todo.ID, nil)
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "checks": checks, "note": "Transferred elsewhere.",
				"deferred_scope": otherCriterion, "follow_up_todo_id": next.ID,
			}))
			if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") || todoNow(s, todo.ID).DoneAt != nil {
				t.Fatalf("another criterion covered this evidence gap: err=%v", err)
			}
			if len(todoNow(s, todo.ID).Supervision.Reviews) != before {
				t.Fatal("refusal wrote a review")
			}
		})
	}
}

func TestAcceptanceGapTextCorrespondenceIsConservative(t *testing.T) {
	for _, tc := range []struct {
		name, a, b string
		want       bool
	}{
		{"normalized exact", "Production  validation", "production validation", true},
		{"added closeout word", "Production validation", "Production sign-off and validation", true},
		{"same topic with extra action", "Production validation", "Complete production validation on a real release", true},
		{"one long shared word", "production", "production sign-off", false},
		{"unrelated prose", "Documentation polish", "Production sign-off and validation", false},
		{"generic shared words", "remaining work", "missing validation pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := acceptanceTextsCorrespond(tc.a, tc.b); got != tc.want {
				t.Fatalf("correspond(%q, %q)=%v want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
