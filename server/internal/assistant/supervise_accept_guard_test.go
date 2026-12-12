package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/proto"
)

// A supervised task waiting for review, after its agent stopped with lastText as its last reply. The done judge says
// it finished, so the ledger is in pending_review.
func guardedReviewTask(t *testing.T, lastText string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, lastText, 0)
	waitFor(t, "wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	return s, f, todo
}

func reviewRaw(t *testing.T, todoID string, fields map[string]any) json.RawMessage {
	t.Helper()
	args := map[string]any{"todo_id": todoID}
	for k, v := range fields {
		args[k] = v
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// metChecks are the task's two done_when criteria, each met with evidence, so a bare accept passes the criteria check.
func metChecks() []ReviewCheck {
	return []ReviewCheck{
		{Criterion: "PR 合并到 master", Met: true, Evidence: "pull/901 merged"},
		{Criterion: "浅色 / 深色截图贴进 PR", Met: true, Evidence: "both attached"},
	}
}

func TestAcceptGuardLeavesReviewProseToSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name, reply, note string
	}{
		{"quoted owner question", "The old flow said: Please provide the session title to continue.", "Replaced the old flow"},
		{"evaluation result", "The experiment was inconclusive. The report records why.", "The report fulfills the task"},
		{"quoted status line", "The old report contained:\n- Status: blocked\nThe issue is now fixed.", "Verified the replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := guardedReviewTask(t, tc.reply)
			raw := reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "note": tc.note, "checks": metChecks()})
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err != nil {
				t.Fatalf("review refused based on prose: %v", err)
			}
			if cur := todoNow(s, todo.ID); cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
				t.Fatalf("acceptance did not close the task: %+v", cur.Supervision)
			}
		})
	}
}

func testContractReviewTask(t *testing.T, mode, value, evidence string, v2 bool) (*Service, Todo, []ReviewCheck) {
	t.Helper()
	s, f := newQuietService(t)
	if v2 {
		setSettings(t, s, func(v *Settings) { v.TodosV2 = new(true) })
	}
	f.judge = `{"verdict":"done","reason":"The analysis is complete."}`
	const criterion = "Evaluate the hypothesis and record the observations"
	task := map[string]any{
		"title": "Evaluate the hypothesis", "prompt": criterion, "machine": "box", "cwd": "/code/app",
		"readonly": true, "role": "worker", "why": "The data is on this machine", "done_when": []string{criterion},
	}
	if mode != "" {
		task[mode] = value
	}
	if _, err := runJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []any{task}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the agent link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, evidence, 0)
	waitFor(t, "wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	return s, todo, []ReviewCheck{{Criterion: criterion, Met: true, Evidence: evidence}}
}

func TestAcceptGuardAcceptsStructuredResearch(t *testing.T) {
	for _, tc := range []struct {
		name, mode, value, evidence string
		v2                          bool
	}{
		{"inconclusive research", "work_mode", "research", "The first experiment was inconclusive. The repeat showed the alternative hypothesis does not hold (不成立).", false},
		{"quoted scope wording", "completion_mode", "ready", "The report documents the sample's existing status.\n## 未处理\n- Pending sample records were counted.", true},
		{"research declared in scope", "", "", "The comparison was inconclusive.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, todo, checks := testContractReviewTask(t, tc.mode, tc.value, tc.evidence, tc.v2)
			if tc.mode == "" {
				if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
					"todo_id": todo.ID, "work_mode": "research",
					"change": "Declare the current work as research", "why": "The evaluation is the deliverable",
				}); err != nil {
					t.Fatal(err)
				}
			}
			review := func(fields map[string]any) (string, error) {
				fields["verdict"] = reviewAccepted
				return s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
			}
			if _, err := review(map[string]any{}); err == nil || !strings.Contains(err.Error(), "has no check") {
				t.Fatalf("accepted without required checks: %v", err)
			}
			if tc.mode != "completion_mode" {
				res, err := review(map[string]any{"checks": checks})
				if cur := todoNow(s, todo.ID); err != nil || cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
					t.Fatalf("structured research acceptance: %s, %v", res, err)
				}
				return
			}
			const deferred = "Revisit the sample when the next data set is available."
			if _, err := review(map[string]any{"checks": checks, "deferred_scope": deferred}); err == nil ||
				!strings.Contains(err.Error(), "deferred scope has no owner action") {
				t.Fatalf("accepted with unhandled deferred scope: %v", err)
			}
			unrelated := createRequestAndPiece(t, s, "conv1", deferred, "", "", nil)
			if _, err := review(map[string]any{"checks": checks, "deferred_scope": deferred, "follow_up_todo_id": unrelated.ID}); err == nil ||
				!strings.Contains(err.Error(), "must be open and linked") {
				t.Fatalf("accepted with an unrelated follow-up: %v", err)
			}
			followUp := createRequestAndPiece(t, s, "conv1", deferred, "", todo.ID, nil)
			res, err := review(map[string]any{"checks": checks, "deferred_scope": deferred, "follow_up_todo_id": followUp.ID})
			cur := todoNow(s, todo.ID)
			if err != nil || cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
				t.Fatalf("structured research acceptance: %s, %v", res, err)
			}
			if saved := triageLatestReview(cur.Supervision); saved.DeferredScope != deferred || saved.FollowUpTodoID != followUp.ID {
				t.Fatalf("accepted review lost its linked handoff: %+v", saved)
			}
		})
	}
}

func TestAcceptGuardStructuredContractKeepsOpenDecision(t *testing.T) {
	s, todo, checks := testContractReviewTask(t, "work_mode", "research", "The available samples were analyzed.", false)
	wait := reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewNeedsUser, "why_owner": "only_owner_knows",
		"reason": "Is there another sample?", "recommend": "Use the current samples",
		"options": []DecisionOption{
			{Label: "Use the current samples", LeadsTo: "Keep the report"},
			{Label: "Add another sample", LeadsTo: "Include it in the analysis"},
		},
		"cost_of_waiting": "The report remains open.",
	})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", wait); err != nil {
		t.Fatal(err)
	}
	if ask, ok := s.askCopy(todo.ID); !ok || !decisionOpen(&ask, todoNow(s, todo.ID)) {
		t.Fatalf("review did not raise an open owner decision: %+v", ask)
	}
	raw := reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err == nil ||
		!strings.Contains(err.Error(), "owner request is still open") {
		t.Fatalf("accepted with an open owner request: %v", err)
	}
	cur := todoNow(s, todo.ID)
	if ask, ok := s.askCopy(todo.ID); !ok || !decisionOpen(&ask, cur) {
		t.Fatalf("owner decision did not remain open: %+v, %+v", cur.Supervision, ask)
	}
}

// A clean, finished result with no bad-result signals accepts and closes exactly as before.
func TestAcceptGuardPassesCleanDone(t *testing.T) {
	s, _, todo := guardedReviewTask(t, "Fixed the crash and merged the PR: https://github.com/o/r/pull/901, light and dark screenshots attached.")
	ctx := context.Background()
	raw := reviewRaw(t, todo.ID, map[string]any{"verdict": "accepted", "note": "PR 已合并，截图齐了", "checks": metChecks()})
	res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
	if err != nil {
		t.Fatalf("a clean accept was refused: %v", err)
	}
	if !strings.Contains(res, "accepted and closed") {
		t.Fatalf("accept result: %s", res)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
		t.Fatalf("the clean task did not close: %+v", cur.Supervision)
	}
}

// A structured needs_user review keeps the task open as an owner decision.
func TestAcceptGuardAllowsNeedsUser(t *testing.T) {
	s, _, todo := guardedReviewTask(t, "Inconclusive: the change had no measurable effect on retrieval; one question still fails.")
	ctx := context.Background()

	// needs_user with a decision the owner can answer.
	raw := reviewRaw(t, todo.ID, map[string]any{
		"verdict": "needs_user", "why_owner": "only_owner_knows",
		"reason": "评测没有定论，下一步选哪个方向", "recommend": "再做一轮",
		"options": []map[string]string{
			{"label": "再做一轮", "leads_to": "Agent 收紧检索后重跑评测"},
			{"label": "放弃这个改法", "leads_to": "回滚改动并关掉任务"},
		},
		"cost_of_waiting": "问题继续答错",
	})
	res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
	if err != nil {
		t.Fatalf("needs_user refused: %v", err)
	}
	if !strings.Contains(res, "waits for the user") {
		t.Fatalf("needs_user result: %s", res)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision.State != reviewNeedsUser {
		t.Fatalf("needs_user did not keep the task open: %+v", cur.Supervision)
	}
}

func TestCloseoutFollowUpLeavesMissingAndWaitingToSupervisor(t *testing.T) {
	for _, field := range []string{"Missing", "Waiting"} {
		t.Run(field, func(t *testing.T) {
			s, _, todo := guardedReviewTask(t, "The investigation is ready.\n\n### Persona 工作报告\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Delivery: none\n- "+field+": Pending separate cache inspection\n\n---") // i18n-ignore: fixture for a legacy report
			raw := reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "user_check": true, "checks": metChecks()})
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err != nil {
				t.Fatalf("review refused based on Closeout %s prose: %v", field, err)
			}
			if current := todoNow(s, todo.ID); current.Supervision.State != reviewUserCheck || current.DoneAt != nil {
				t.Fatalf("the result should await verification: %+v", current.Supervision)
			}
		})
	}
}

func TestCloseoutFollowUpAllowsCannotOutcome(t *testing.T) {
	for _, field := range []string{"Missing", "Waiting"} {
		t.Run(field, func(t *testing.T) {
			s, _, todo := guardedReviewTask(t, "The vendor has retired its API.\n\n### Persona 工作报告\n- Status: blocked\n- Merged: n/a\n- Deployed: n/a\n- Delivery: none\n- "+field+": Pending vendor access\n\n---")
			raw := reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted,
				"outcome": outcomeCannot,
				"reason":  "The vendor has retired its API.",
			})
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err != nil {
				t.Fatalf("terminal cannot review refused with Closeout %s: %v", field, err)
			}
			if current := todoNow(s, todo.ID); current.DoneAt == nil {
				t.Fatal("terminal cannot review left the task open")
			}
		})
	}
}

func acceptanceGapTask(t *testing.T, reply string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := guardedReviewTask(t, reply)
	// The inventory preview and transcript are independent fake inputs. The guard
	// reads the authoritative latest answer before falling back to its preview.
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: reply, TS: time.Now()})
	return s, f, todo
}

func gapReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func TestAcceptanceGapsRefuseBareAccepted(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		checks      []ReviewCheck
	}{
		{"report Missing", gapReport("Missing", "Production validation"), metChecks()},
		{"report Waiting only", gapReport("Waiting", "Platform approval for the launch gate"), metChecks()},
		{"report legacy missing", gapReport("还缺", "Production validation"), metChecks()}, // i18n-ignore: legacy field label
		{"unmet check", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: false, Evidence: "Not run"}}},
		{"pending Chinese verification", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "待验证"}}}, // i18n-ignore: agent evidence
		{"missing Chinese screenshots", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "仍缺截图"}}}, // i18n-ignore: agent evidence
		{"explicit evidence gap", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "Production verification is still missing"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, tc.reply)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = "model_led" })
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": tc.checks,
			}))
			if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
				t.Fatalf("bare acceptance must refuse an explicit gap: %v", err)
			}
			current := todoNow(s, todo.ID)
			if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
				t.Fatalf("refusal mutated task: %+v", current.Supervision)
			}
		})
	}
}

func TestAcceptanceGapsDispositions(t *testing.T) {
	for _, disposition := range []string{"linked follow-up", "no follow-up", "unrelated decision", "invalid follow-up", "unrelated scope"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = "model_led" })
			fields := map[string]any{"verdict": reviewAccepted, "checks": metChecks(), "note": "The report is complete"}
			switch disposition {
			case "linked follow-up", "invalid follow-up", "unrelated scope":
				parent := todo.ID
				if disposition == "invalid follow-up" {
					parent = ""
				}
				next := createRequestAndPiece(t, s, "conv1", "Production validation", "", parent, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = "Production validation", next.ID
				if disposition == "unrelated scope" {
					fields["deferred_scope"] = "Documentation polish"
				}
			case "no follow-up":
				fields["note"] = "No follow-up: Production validation. The experiment was retired by decision."
			case "unrelated decision":
				fields["note"] = "No follow-up: Documentation polish. It has no value."
			}
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
			refuse := disposition == "unrelated decision" || disposition == "invalid follow-up" || disposition == "unrelated scope"
			if (err != nil) != refuse {
				t.Fatalf("disposition=%s err=%v", disposition, err)
			}
			current := todoNow(s, todo.ID)
			if (current.DoneAt == nil) != refuse {
				t.Fatalf("wrong completion: %+v", current.Supervision)
			}
			if !refuse && disposition == "no follow-up" && triageLatestReview(current.Supervision).Note != fields["note"] {
				t.Fatal("decision not persisted")
			}
		})
	}
}

func TestAcceptanceGapsReadFullClippedReport(t *testing.T) {
	// ARK review on b9122559: task attribution must not drop a paged turn whose
	// final report is clipped (FullSize). The guard still has to re-fetch the
	// whole item via session.item, or a Missing line past the preview limit lets
	// a bare acceptance close outstanding work.
	s, f, todo := acceptanceGapTask(t, "The available work is complete.")
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
	gap := "Long report production sign-off"
	full := gapReport("Missing", gap)
	// The page preview is truncated before the Missing field, so the preview
	// alone yields no closeout gap; only the re-fetched full item does.
	preview := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Miss"
	const itemID = "clipped-final"
	f.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: todo.Notes, TS: time.Now()},
		proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: preview, FullSize: len(full), TS: time.Now()},
	)
	f.answerNode("session.item", func(_ string, params json.RawMessage) (any, error) {
		var q struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &q)
		if q.ItemID != itemID {
			return nil, nil
		}
		return proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: full}, nil
	})
	before := len(todoNow(s, todo.ID).Supervision.Reviews)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
		t.Fatalf("a Missing line only in the re-fetched full report must gate acceptance: %v", err)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
		t.Fatal("refusal mutated task or audit")
	}
}

func TestAcceptanceGapsIgnoreTurnsFromOtherRequests(t *testing.T) {
	// ARK review on b522b7a: the closeout read must apply the same task
	// attribution as reportedTaskPR. A latest turn answering an unrelated ask
	// (or a spawned side exchange) must not block this task's acceptance, while
	// a turn carrying this task's own prompt still gates it.
	cases := []struct {
		name    string
		ask     func(notes string) string
		wantGap bool
	}{
		{"unrelated request", func(string) string { return "Help me refactor the billing parser in another repo" }, false},
		{"this task request", func(notes string) string { return notes }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
			gap := "Platform release sign-off"
			f.setItems(
				proto.Item{Role: "user", Kind: proto.KindText, Text: tc.ask(todo.Notes), TS: time.Now()},
				proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Missing", gap), TS: time.Now()},
			)
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
			}))
			current := todoNow(s, todo.ID)
			if tc.wantGap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("this task's own Missing report must still gate acceptance: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else {
				if err != nil {
					t.Fatalf("an unrelated turn's Missing report blocked acceptance: %v", err)
				}
				if current.DoneAt == nil {
					t.Fatal("acceptance did not close despite the gap belonging to another request")
				}
			}
		})
	}
}

func TestAcceptanceGapsARKGenericPendingAndJoins(t *testing.T) {
	// ARK review on 536e6b8: plain "<noun> pending" / "still pending" evidence and
	// negation joined through and/while must also gate at the real task_review entry.
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"generic noun pending", "deployment pending", true},
		{"still pending with be verb", "checks are still pending", true},
		{"negation and-join", "Nothing failed and verification is pending", true},
		{"negation while-join", "No blockers while CI pending", true},
		{"directly negated pending", "It is not pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			if tc.gap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("gap evidence was accepted: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else if err != nil || current.DoneAt == nil {
				t.Fatalf("negated pending should accept and close: err=%v done=%v", err, current.DoneAt != nil)
			}
		})
	}
}

func TestAcceptanceGapsARKNegationClauseAndCopulaLessCompletion(t *testing.T) {
	// ARK review on 69da60a: a leading negation must not exempt a later contrast
	// clause carrying a real gap, while copula-less pending-completion wording
	// must still be accepted.
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"negation then but-gap", "Nothing failed but verification is pending", true},
		{"negation then however-gap", "No tests failed however CI pending", true},
		{"copula-less complete", "Pending checks complete", false},
		{"copula-less resolved", "Pending items resolved", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			if tc.gap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("contrast-clause gap was accepted: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else {
				if err != nil {
					t.Fatalf("copula-less completion refused: %v", err)
				}
				if current.DoneAt == nil {
					t.Fatal("completion evidence did not close the task")
				}
			}
		})
	}
}

func TestAcceptanceGapsWaitingLineDispositions(t *testing.T) {
	const waiting = "Platform approval for the launch gate"
	for _, disposition := range []string{"linked follow-up", "no follow-up"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, gapReport("Waiting", waiting))
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationModelLed })
			fields := map[string]any{"verdict": reviewAccepted, "checks": metChecks(), "note": "The report is complete"}
			if disposition == "linked follow-up" {
				next := createRequestAndPiece(t, s, "conv1", waiting, "", todo.ID, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = waiting, next.ID
			} else {
				fields["note"] = "No follow-up: " + waiting + ". Reason: The launch gate was cancelled."
			}
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
				t.Fatalf("valid %s disposition for a Waiting line refused: %v", disposition, err)
			}
			if todoNow(s, todo.ID).DoneAt == nil {
				t.Fatalf("%s disposition did not close the task", disposition)
			}
		})
	}
}

func TestAcceptanceGapsOnlyCurrentReport(t *testing.T) {
	for _, reply := range []string{
		gapReport("Missing", "none"),
		"```markdown\n" + gapReport("Missing", "Production validation") + "\n```",
		gapReport("Missing", "Production validation") + "\n\nThe later verification resolved it.",
		gapReport("Missing", "Production validation") + "\n\n" + gapReport("Verified", "Production validation passed"),
	} {
		t.Run(reply, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, reply)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()}))
			if err != nil {
				t.Fatalf("historical or settled report blocked: %v", err)
			}
		})
	}
}

func TestAcceptanceGapsPreserveUnmetCheckAudit(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
		for _, disposition := range []string{"linked follow-up", "no follow-up"} {
			t.Run(policy+"/"+disposition, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Met, checks[0].Evidence = false, "Not run"
				fields := map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "No follow-up: " + checks[0].Criterion + ". The experiment was retired."}
				if disposition == "linked follow-up" {
					next := createRequestAndPiece(t, s, "conv1", "Finish the remaining criterion", "", todo.ID, nil)
					fields["deferred_scope"], fields["follow_up_todo_id"] = checks[0].Criterion, next.ID
					fields["note"] = "Remaining criterion transferred to the linked task."
				}
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
				if err != nil {
					t.Fatal(err)
				}
				saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
				if len(saved.Checks) != 2 || saved.Checks[0].Met {
					t.Fatalf("unmet audit lost: %+v", saved)
				}
			})
		}
	}
}

func TestAcceptanceGapsAllowOwnerDecision(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	fields := map[string]any{
		"verdict": reviewNeedsUser, "why_owner": "only_owner_knows",
		"reason": "Should production validation continue?", "recommend": "Retire the experiment",
		"options": []DecisionOption{
			{Label: "Retire the experiment", LeadsTo: "Record that production validation will not be pursued"},
			{Label: "Continue validation", LeadsTo: "Keep the task open for validation"},
		},
		"cost_of_waiting": "The experiment remains unvalidated.",
	}
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
		t.Fatal(err)
	}
	if current := todoNow(s, todo.ID); current.DoneAt != nil || current.Supervision.State != reviewNeedsUser {
		t.Fatalf("decision lost: %+v", current.Supervision)
	}
}

func TestAcceptanceGapsLatestAnswerSupersedesPreview(t *testing.T) {
	s, f, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Verified", "Production validation passed"), TS: time.Now()})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()})); err != nil {
		t.Fatalf("stale preview overrode current report: %v", err)
	}
}

func TestAcceptanceGapsCompletionWordingIsNotGap(t *testing.T) {
	for _, evidence := range []string{"待办已全部完成", "No pending work remains", "No CI pending", "No tests pending", "There is no verification pending", "All checks passed; no pending work remains"} { // i18n-ignore: agent evidence
		t.Run(evidence, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			checks := metChecks()
			checks[0].Evidence = evidence
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks})); err != nil {
				t.Fatal(err)
			}
			if todoNow(s, todo.ID).DoneAt == nil {
				t.Fatal("completed work was not accepted")
			}
		})
	}
}

func TestAcceptanceGapsPendingStatesRejectMetCheck(t *testing.T) {
	for _, evidence := range []string{"pending", "not yet", "not yet done", "CI pending", "Local checks passed; CI pending", "Local checks passed. CI pending", "No pending work remains; CI pending", strings.Repeat("Verified. ", 70) + "CI pending"} {
		for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
			t.Run(policy+"/"+evidence, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Evidence = evidence
				before := len(todoNow(s, todo.ID).Supervision.Reviews)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "All work is finished"}))
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("unfinished evidence was accepted: %q: %v", evidence, err)
				}
				cur := todoNow(s, todo.ID)
				if cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
					t.Fatal("refused acceptance mutated task or audit")
				}
			})
		}
	}
}

func TestAcceptanceGapsDeclineRequiresRationale(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
		t.Run(policy, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			checks := metChecks()
			checks[0].Met, checks[0].Evidence = false, "Not run"
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			for _, ending := range []string{"", ".", ".   ", ";   ", "; Reason:   "} {
				note := "No follow-up: " + checks[0].Criterion + ending
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note}))
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("reason-free decline accepted: %q: %v", note, err)
				}
				cur := todoNow(s, todo.ID)
				if cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
					t.Fatal("refused decline changed the task or audit")
				}
			}
			note := "No follow-up: " + checks[0].Criterion + ". Reason: The experiment was retired."
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note})); err != nil {
				t.Fatal(err)
			}
			saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
			if len(saved.Checks) != 2 || saved.Checks[0].Met || saved.Checks[0].Evidence != "Not run" {
				t.Fatalf("unmet audit changed: %+v", saved)
			}
		})
	}
}

// Keep the complete owner review matrix together at both the production predicate
// and real task_review boundary; an otherwise-met check must not hide a gap.
func TestGoalAcceptanceMatrix(t *testing.T) {
	for _, tc := range []struct {
		text string
		gap  bool
	}{
		{"待验证", true}, {"仍缺截图", true}, {"Checks passed\nmissing screenshots", true}, // i18n-ignore: literal agent evidence
		{"pending", true}, {"not yet", true}, {"not yet done", true}, {"CI pending", true},
		{"待执行", true}, {"未完成", true}, {"测试尚未完成", true}, {"线上未验证", true}, // i18n-ignore: literal agent evidence
		{"待办已全部完成", false}, {"未发现错误", false}, {"No pending work remains", false}, // i18n-ignore: literal completed/negative agent evidence
		{"Pending checks are complete", false}, {"Verified the missing-field regression", false},
		{"No pending work remains; 待执行", true}, // i18n-ignore: negation does not settle a later gap
		{"Pending checks are complete; CI pending", true},
		{"CI pending; Pending checks are complete", true},
		{"Pending checks are complete; No pending work remains", false},
		{"Pending checks are incomplete", true},
		{"Pending checks are complete but CI is pending", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := evidencestore.EvidenceHasGap(tc.text); got != tc.gap {
				t.Errorf("gap=%v, want %v", got, tc.gap)
			}
			for _, policy := range []string{orchestrationGuided, orchestrationModelLed} {
				t.Run(policy, func(t *testing.T) {
					s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
					setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
					checks := metChecks()
					checks[0].Evidence = tc.text
					before := len(todoNow(s, todo.ID).Supervision.Reviews)
					_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
						"verdict": reviewAccepted, "note": "Verified result", "checks": checks,
					}))
					current := todoNow(s, todo.ID)
					if tc.gap {
						if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
							t.Errorf("bare accepted did not refuse: %v", err)
						}
						if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
							t.Error("refusal changed completion or review history")
						}
					} else {
						if err != nil {
							t.Errorf("completed/negative evidence refused: %v", err)
						}
						if current.DoneAt == nil {
							t.Error("completed evidence did not close the task")
						}
					}
				})
			}
		})
	}
}
