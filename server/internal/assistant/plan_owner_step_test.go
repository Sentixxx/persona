package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// planArgsWithStep is planArgs(false) with the task's owner_step set to step.
func planArgsWithStep(t *testing.T, step string) json.RawMessage {
	t.Helper()
	var in map[string]any
	if err := json.Unmarshal(planArgs(false), &in); err != nil {
		t.Fatal(err)
	}
	in["tasks"].([]any)[0].(map[string]any)["owner_step"] = step
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

const inventoryCleanupPrompt = "Remove only cache-a and cache-b from the sample cache. Their contents cannot be recovered."

func proposeInventoryCleanup(t *testing.T, service *Service, prompt string) string {
	t.Helper()
	args := planArgsWithOverrides(t, map[string]any{
		"title": "Clean the sample cache", "prompt": prompt, "workspace": "none",
		"owner_step": ownerStepIrreversible, "user_requested": true,
		"goal": "Clean only the reviewed entries", "done_when": []string{prompt},
		"out_of_bounds": []string{"Leave all other entries untouched"},
	})
	result, err := service.toolTaskPlan(t.Context(), "conv1", args)
	id := planIDPattern.FindString(result)
	if err != nil || id == "" || !waitsForStart(result) {
		t.Fatalf("expected one pending proposal: %s (%v)", result, err)
	}
	return id
}

func TestInventoryCleanupStartsFromOneCard(t *testing.T) {
	service, hub := newQuietService(t)
	service.mainPlansWait = false
	id := proposeInventoryCleanup(t, service, inventoryCleanupPrompt)
	path := "/api/v1/task-plans/" + id
	var card struct{ Plan TaskPlan }
	if err := json.Unmarshal(request(service, http.MethodGet, path, "").Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if card.Plan.State != planOpen || card.Plan.Start == nil || card.Plan.Start.Reason != assistantwire.PlanStartReasonOwnerStep ||
		len(card.Plan.Start.Remember) != 0 || len(card.Plan.Tasks) != 1 || card.Plan.Suggestion != nil {
		t.Fatalf("expected one task with a one-time Start, got %+v", card.Plan)
	}
	task := card.Plan.Tasks[0]
	if task.Prompt != inventoryCleanupPrompt || task.Brief == nil || len(task.Brief.Criteria) != 1 || task.Brief.Criteria[0] != inventoryCleanupPrompt {
		t.Fatalf("missing reviewed scope: %+v", task)
	}
	items, err := service.rawFeed(t.Context(), "conv1", time.Time{})
	if err != nil || len(items) != 1 || items[0].Kind != feedPlan || items[0].Ref != id {
		t.Fatalf("expected one confirmation: %+v (%v)", items, err)
	}
	if _, err := service.startPlan(t.Context(), id, nil, false); err == nil || fakeStarts(hub) != 0 {
		t.Fatal("started without the owner's Start")
	}
	for range 2 {
		response := request(service, http.MethodPost, path+"/start", `{"remember":true,"schedule_grant":true}`)
		if response.Code != http.StatusOK {
			t.Fatalf("Start failed: %d %s", response.Code, response.Body)
		}
		waitFor(t, "one approved cleanup", func() bool { return fakeStarts(hub) == 1 })
	}
	starts := hub.started()
	if len(starts) != 1 {
		t.Fatalf("duplicate dispatch: %d", len(starts))
	}
	prompt, _ := starts[0]["prompt"].(string)
	if !strings.Contains(prompt, inventoryCleanupPrompt) || !strings.Contains(prompt, prompts.RenderIrreversibleTaskConstraint(answerLanguage(service.hello(t.Context()).Locale))) {
		t.Fatalf("missing approved scope or stop instruction: %s", prompt)
	}
}

func TestInventoryCleanupScopeChangesNeedFreshStart(t *testing.T) {
	service, hub := newQuietService(t)
	id := proposeInventoryCleanup(t, service, inventoryCleanupPrompt)
	path := "/api/v1/task-plans/" + id
	for _, tasks := range []string{
		`[{"prompt":"Remove cache-a, cache-b and cache-c."}]`, `[{"prompt":"Remove cache-a only."}]`,
		`[{"prompt":"Move both to recoverable storage."}]`, `[{"machine":"server"}]`, `[{"cwd":"/code/other"}]`,
		`[{"workspace":"scratch"}]`, `[{"goal":"All entries"}]`, `[{"done_when":["Remove all"]}]`,
		`[{"out_of_bounds":[]}]`, `[{"permission":"plan"}]`, `[{"pool":"other"}]`, `[{"host":"other"}]`,
		`[{"repo":"other"}]`, `[{"schedule":"daily"}]`, `[{},{"schedule":"daily"}]`, `[{"todo_id":"other"}]`,
	} {
		response := request(service, http.MethodPost, path+"/start", `{"tasks":`+tasks+`}`)
		if response.Code != http.StatusBadRequest || fakeStarts(hub) != 0 {
			t.Fatalf("accepted %s: %d %s", tasks, response.Code, response.Body)
		}
	}
	if _, err := service.toolTaskPlanWithdraw(t.Context(), "conv1", json.RawMessage(`{"plan_id":"`+id+`","reason":"Scope changed."}`)); err != nil {
		t.Fatal(err)
	}
	revised := proposeInventoryCleanup(t, service, "Remove only cache-c. Its contents cannot be recovered.")
	if revised == id || request(service, http.MethodPost, path+"/start", "").Code != http.StatusConflict || fakeStarts(hub) != 0 {
		t.Fatal("a withdrawn proposal was reused")
	}
	if response := request(service, http.MethodPost, "/api/v1/task-plans/"+revised+"/start", ""); response.Code != http.StatusOK {
		t.Fatalf("fresh Start failed: %s", response.Body)
	}
	waitFor(t, "the revised cleanup", func() bool { return fakeStarts(hub) == 1 })
}

func TestInventoryCleanupDismissAndMixedPlan(t *testing.T) {
	service, hub := newQuietService(t)
	id := proposeInventoryCleanup(t, service, inventoryCleanupPrompt)
	path := "/api/v1/task-plans/" + id
	if request(service, http.MethodPost, path+"/dismiss", "").Code != http.StatusOK ||
		request(service, http.MethodPost, path+"/start", "").Code != http.StatusConflict || fakeStarts(hub) != 0 {
		t.Fatal("dismissed cleanup was still startable")
	}
	tasks := []PlanTask{
		{OwnerStep: ownerStepMoney, OwnerStarted: true, UserRequested: true, Machine: "box", Cwd: "/code/app"},
		{OwnerStep: ownerStepIrreversible, OwnerStarted: true, UserRequested: true, Machine: "box", Cwd: "/code/cache"},
	}
	runs, _ := rulePlanRuns([]*TaskPlan{{State: planStarted, Tasks: tasks}})
	if planOwnerStep(tasks) != ownerStepIrreversible || service.planStartsAtOnce(t.Context(), tasks) || len(runs) != 0 {
		t.Fatal("mixed plan gave reusable approval")
	}
	if _, _, err := service.startTaskAgent(t.Context(), &PlanTask{OwnerStep: ownerStepIrreversible}, false); err == nil {
		t.Fatal("direct dispatch accepted unapproved irreversible work")
	}
}

// Decision rights: the main conversation is the supervisor of what it plans, so its writable plan starts at once
// without the owner having asked for that very task (user_requested false): no card, no push.
func TestMainPlanStartsAtOnce(t *testing.T) {
	s, f := newQuietService(t)
	s.mainPlansWait = false
	ctx := context.Background()
	res, err := s.toolTaskPlan(ctx, "conv1", planArgs(false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "without asking") {
		t.Fatalf("the main conversation's plan waits on a card: %s", res)
	}
	waitFor(t, "the main conversation's task to start", func() bool { return len(onlyTodo(s).Agents) == 1 })
	if got := f.pushed(); len(got) != 0 {
		t.Fatalf("the main conversation's plan was pushed: %+v", got)
	}
}

// A task that spends money, speaks outward as the owner or takes an irreversible step they have not agreed to still
// waits for their Start, from the main conversation as from a lead, and its push is counted as that kind of the six.
func TestOwnerStepKeepsTheCard(t *testing.T) {
	for step, want := range map[string]struct {
		source string
		kind   int
	}{
		ownerStepMoney:        {cardPlanMoney, cardCatMoney},
		ownerStepOutward:      {cardPlanOutward, cardCatOutward},
		ownerStepIrreversible: {cardPlanIrreversible, cardCatIrreversible},
	} {
		for _, self := range []string{"conv1", "lead1"} {
			s, f := newQuietService(t)
			s.mainPlansWait = false
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.known["lead1"] = true
			ctx := context.Background()
			res, err := s.toolTaskPlan(ctx, self, planArgsWithStep(t, step))
			if err != nil {
				t.Fatalf("%s %s: %v", self, step, err)
			}
			if strings.Contains(res, "without asking") || !strings.Contains(res, "card") {
				t.Fatalf("%s %s: the plan did not wait on its card: %s", self, step, res)
			}
			s.todos.mu.RLock()
			started := len(s.todos.todos)
			s.todos.mu.RUnlock()
			if started != 0 {
				t.Fatalf("%s %s: %d task(s) started before the owner's Start", self, step, started)
			}
			if got := f.pushed(); len(got) != 1 {
				t.Fatalf("%s %s: the card, with the owner away, pushes once: %+v", self, step, got)
			}
			if c := cardsToday(t, s)[want.source]; c.Category != want.kind || c.N != 1 {
				t.Errorf("%s %s: counted %+v, want %s kind %d once", self, step, c, want.source, want.kind)
			}
		}
	}
}

// owner_step takes only the three kinds; anything else is refused before a plan exists.
func TestOwnerStepRefusesAnUnknownKind(t *testing.T) {
	s, _ := newQuietService(t)
	s.mainPlansWait = false
	_, err := s.toolTaskPlan(context.Background(), "conv1", planArgsWithStep(t, "priority"))
	if err == nil || !strings.Contains(err.Error(), "owner_step") {
		t.Fatalf("an unknown owner_step was taken: %v", err)
	}
}

// An ordinary conversation is not the supervisor of what it plans (the main conversation supervises it): its writable
// plan still waits on its card.
func TestOrdinaryConversationPlanStillWaits(t *testing.T) {
	s, f := newQuietService(t)
	s.mainPlansWait = false
	f.known["side1"] = true
	res, err := s.toolTaskPlan(context.Background(), "side1", planArgs(false))
	if err != nil || strings.Contains(res, "without asking") || !strings.Contains(res, "card") {
		t.Fatalf("an ordinary conversation's writable plan did not wait on its card: %s %v", res, err)
	}
}
