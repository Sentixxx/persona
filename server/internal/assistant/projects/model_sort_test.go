package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

type projectSortModelFunc func(context.Context, string, string, int) (string, error)

func (f projectSortModelFunc) Complete(ctx context.Context, system, user string, tokens int) (string, error) {
	return f(ctx, system, user, tokens)
}

func projectModelTestComp(t *testing.T) (*Component, *memProjectHost, ProjectStore, *http.ServeMux) {
	t.Helper()
	h := newMemProjectHost(t)
	c, mux := newTestProjectsComponent(t, h)
	if err := c.InitializeProjectTree(t.Context()); err != nil {
		t.Fatal(err)
	}
	store := c.projectStore()
	for _, candidate := range []assistantwire.ProjectSpec{
		{ID: "garden", Name: "Garden", Status: "active", Aliases: []string{"Vegetables"}, Scope: "Outdoor plants only", Description: "Plant care"},
		{ID: "home", Name: "Home", Status: "active"},
		{ID: "paused", Name: "Paused", Status: "paused"},
		{ID: "archived", Name: "Archived", Status: "archived"},
		{ID: "merged", Name: "Merged", Status: "merged", MergedInto: "home"},
	} {
		if _, err := store.CreateProject(t.Context(), assistantwire.ProjectRecord{ProjectSpec: candidate, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	return c, h, store, mux
}

func testProjectModelPass(t *testing.T, c *Component, store ProjectStore, budget int, model projectSortModelFunc) projectSortPass {
	t.Helper()
	p, err := c.projectRulePass(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	settings := defaultProjectModelSortSettings()
	settings.HourlyCallBudget = budget
	p.useProjectModel(settings, func(context.Context) projectSortModel { return model })
	return p
}

func sortProjectModelSubject(t *testing.T, pass *projectSortPass, subject db.ProjectSubject) error {
	t.Helper()
	record, err := pass.service.projectAttributes(t.Context(), pass.store, subject)
	if err != nil {
		return err
	}
	if record == nil {
		t.Fatalf("missing attributes for %+v", subject)
	}
	return pass.sort(t.Context(), *record)
}

func readProjectModelAssignment(t *testing.T, store ProjectStore, subject db.ProjectSubject) assistantwire.ProjectAssignment {
	t.Helper()
	a, err := ProjectAssignmentOrEmpty(t.Context(), store, subject)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestProjectModelSorterThresholdsAndStrictOutput(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
	}{
		{"assigned boundary", `{"project_id":"garden","confidence":0.78,"reason":"Seedlings"}`, "assigned"},
		{"just below assigned", `{"project_id":"garden","confidence":0.779,"reason":"Seedlings"}`, "suggested"},
		{"suggested boundary", `{"project_id":"garden","confidence":0.45,"reason":"Seedlings"}`, "suggested"},
		{"low", `{"project_id":"garden","confidence":0.449,"reason":"Seedlings"}`, "unassigned"},
		{"no candidate", `{"project_id":"","confidence":1,"reason":""}`, "unassigned"},
		{"unknown", `{"project_id":"other","confidence":1,"reason":""}`, "unassigned"},
		{"paused", `{"project_id":"paused","confidence":1,"reason":""}`, "unassigned"},
		{"archived", `{"project_id":"archived","confidence":1,"reason":""}`, "unassigned"},
		{"merged", `{"project_id":"merged","confidence":1,"reason":""}`, "unassigned"},
		{"extra key", `{"project_id":"garden","confidence":1,"reason":"","extra":1}`, "unassigned"},
		{"duplicate", `{"project_id":"garden","project_id":"garden","confidence":1,"reason":""}`, "unassigned"},
		{"missing reason", `{"project_id":"garden","confidence":1}`, "unassigned"},
		{"null reason", `{"project_id":"garden","confidence":1,"reason":null}`, "unassigned"},
		{"out of range", `{"project_id":"garden","confidence":1.01,"reason":""}`, "unassigned"},
		{"trailing object", `{"project_id":"garden","confidence":1,"reason":""}{}`, "unassigned"},
		{"fenced", "```json\n{\"project_id\":\"garden\",\"confidence\":1,\"reason\":\"\"}\n```", "unassigned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, store, _ := projectModelTestComp(t)
			h.todos["seedlings"] = NewTodoView("seedlings", "Seedlings", "Water after planting", "", time.Time{})
			h.todoBodies["seedlings"] = [2]string{"Seedlings", "Water after planting"}
			model := func(_ context.Context, _, user string, _ int) (string, error) {
				var in projectModelInput
				if json.Unmarshal([]byte(user), &in) != nil || len(in.Projects) != 2 || len(in.Items) != 1 ||
					in.Projects[0].Scope != "Outdoor plants only" || in.Projects[0].Description != "Plant care" ||
					len(in.Projects[0].Aliases) != 1 || in.Items[0].Notes != "Water after planting" {
					t.Fatalf("model input = %s", user)
				}
				return tc.output, nil
			}
			p := testProjectModelPass(t, c, store, 60, model)
			subject := testProjectSubject(t, "todo", "seedlings")
			if err := sortProjectModelSubject(t, &p, subject); err != nil {
				t.Fatal(err)
			}
			if a := readProjectModelAssignment(t, store, subject); a.State != tc.want || a.Source != "model" || a.Locked ||
				(a.ProjectID != "") != (tc.want != "unassigned") {
				t.Fatalf("filing = %+v, want %s", a, tc.want)
			}
		})
	}
}

func TestProjectModelSorterDoesNotReplaceRuleLockOrHoldOut(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	ctx := t.Context()
	installRule(t, store, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Repair"}})
	for _, id := range []string{"rule", "lock", "held"} {
		h.todos[id] = NewTodoView(id, "Repair fence", "", "", time.Time{})
		h.todoBodies[id] = [2]string{"Repair fence", ""}
	}
	for _, a := range []assistantwire.ProjectAssignment{
		{SubjectID: "lock", State: "assigned", ProjectID: "garden"},
		{SubjectID: "held", State: "held_out"},
	} {
		a.Source, a.UpdatedAt = "user", time.Now()
		subject := testProjectSubject(t, "todo", string(a.SubjectID))
		if _, err := store.AssignProject(ctx, subject.Filing(a), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	p := testProjectModelPass(t, c, store, 60, func(context.Context, string, string, int) (string, error) {
		t.Fatal("called model for a ruled or owner-filed to-do")
		return "", nil
	})
	for id, state := range map[string]string{"rule": "assigned", "lock": "assigned", "held": "held_out"} {
		subject := testProjectSubject(t, "todo", id)
		if err := sortProjectModelSubject(t, &p, subject); err != nil {
			t.Fatal(err)
		}
		if a := readProjectModelAssignment(t, store, subject); a.State != state || a.Locked != (id != "rule") {
			t.Fatalf("%s: %+v", id, a)
		}
	}
}

func TestProjectModelSorterRejectsConcurrentChanges(t *testing.T) {
	for _, change := range []string{"rules", "project", "lock", "hold-out", "content"} {
		t.Run(change, func(t *testing.T) {
			c, h, store, _ := projectModelTestComp(t)
			ctx := t.Context()
			subject := testProjectSubject(t, "todo", "water")
			h.todos["water"] = NewTodoView("water", "Water seedlings", "", "", time.Time{})
			h.todoBodies["water"] = [2]string{"Water seedlings", ""}
			p := testProjectModelPass(t, c, store, 60, func(context.Context, string, string, int) (string, error) {
				switch change {
				case "rules":
					installRule(t, store, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Water"}})
				case "project":
					target, err := store.GetProject(ctx, "garden")
					if err != nil {
						t.Fatal(err)
					}
					target.Status = "paused"
					if _, err := store.UpdateProject(ctx, target); err != nil {
						t.Fatal(err)
					}
				case "lock", "hold-out":
					a := assistantwire.ProjectAssignment{Source: "user", State: "assigned", ProjectID: "home", UpdatedAt: time.Now()}
					if change == "hold-out" {
						a.State, a.ProjectID = "held_out", ""
					}
					if _, err := store.AssignProject(ctx, subject.Filing(a), "owner", projectadapt.Apply); err != nil {
						t.Fatal(err)
					}
				case "content":
					h.mu.Lock()
					h.todos["water"] = NewTodoView("water", "Repair a door", "", "", time.Time{})
					h.todoBodies["water"] = [2]string{"Repair a door", ""}
					h.mu.Unlock()
				}
				return `{"project_id":"garden","confidence":1,"reason":"seedlings"}`, nil
			})
			err := sortProjectModelSubject(t, &p, subject)
			conflict := change == "rules" || change == "project"
			if conflict && !errors.Is(err, db.ErrProjectConflict) || !conflict && err != nil {
				t.Fatalf("sort returned %v, want conflict = %t", err, conflict)
			}
			if a := readProjectModelAssignment(t, store, subject); a.Source == "model" {
				t.Fatalf("stale model filing = %+v", a)
			}
		})
	}
}

func TestProjectModelSorterUnchangedCapAndFailure(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	h.todos["water"] = NewTodoView("water", "Water seedlings", "", "", time.Time{})
	h.todoBodies["water"] = [2]string{"Water seedlings", ""}
	subject := testProjectSubject(t, "todo", "water")
	calls := 0
	model := func(context.Context, string, string, int) (string, error) {
		calls++
		return "", errors.New("model unavailable")
	}
	sort := func(want int) {
		t.Helper()
		p := testProjectModelPass(t, c, store, 60, model)
		if err := sortProjectModelSubject(t, &p, subject); err != nil || calls != want {
			t.Fatalf("calls = %d, want %d (err = %v)", calls, want, err)
		}
	}
	sort(1)
	sort(1)
	h.todos["water"] = NewTodoView("water", "Water seedlings", "Water in the morning", "", time.Time{})
	h.todoBodies["water"] = [2]string{"Water seedlings", "Water in the morning"}
	sort(2)
	h.todos["water"] = NewTodoView("water", "Water seedlings", "", "", time.Time{})
	h.todoBodies["water"] = [2]string{"Water seedlings", ""}
	sort(2)
	h.todos["water"] = NewTodoView("water", "Water seedlings", "Check it again this afternoon", "", time.Time{})
	h.todoBodies["water"] = [2]string{"Water seedlings", "Check it again this afternoon"}
	sort(2)
	installRule(t, store, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Unrelated"}})
	sort(3)
	if a := readProjectModelAssignment(t, store, subject); a.State != "unassigned" || a.ProjectID != "" {
		t.Fatalf("failure filed a project: %+v", a)
	}
}

func TestProjectModelSorterBatchesInboxAndSharesHourlyBudget(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	var batchSizes []int
	model := func(_ context.Context, _, user string, _ int) (string, error) {
		var in projectModelInput
		if err := json.Unmarshal([]byte(user), &in); err != nil || len(in.Projects) != 2 {
			t.Fatalf("invalid input: %s (%v)", user, err)
		}
		batchSizes = append(batchSizes, len(in.Items))
		verdict := `{"project_id":"garden","confidence":0.6,"reason":"Plants"}`
		out := make([]json.RawMessage, len(in.Items))
		for i, item := range in.Items {
			if item.Kind != "inbox_item" || item.Source != "mail" || item.Sender != "Gardener" || item.Preview != "Plants need water" {
				t.Fatalf("missing Inbox evidence: %+v", item)
			}
			out[i] = json.RawMessage(verdict)
		}
		raw, _ := json.Marshal(map[string][]json.RawMessage{"results": out})
		return string(raw), nil
	}
	p := testProjectModelPass(t, c, store, 2, model)
	for i := range 43 {
		id := fmt.Sprintf("item-%d", i)
		h.inbox[id] = &InboxItemView{id: id, title: "Plants", summary: "Watering guide", source: "mail", sender: "Gardener", preview: "Plants need water"}
		if err := sortProjectModelSubject(t, &p, testProjectSubject(t, "inbox_item", id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.flushModelInbox(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(batchSizes) != 2 || batchSizes[0] != 20 || batchSizes[1] != 20 {
		t.Fatalf("batch sizes = %v", batchSizes)
	}
	if a := readProjectModelAssignment(t, store, testProjectSubject(t, "inbox_item", "item-39")); a.State != "suggested" {
		t.Fatalf("claimed item = %+v", a)
	}
	if a := readProjectModelAssignment(t, store, testProjectSubject(t, "inbox_item", "item-40")); a.SubjectID != "" {
		t.Fatalf("over-budget item = %+v", a)
	}
	future := time.Now().Add(time.Hour + time.Minute)
	candidate := db.ProjectModelInput{Subject: testProjectSubject(t, "todo", "other"), Version: "one"}
	claimed, err := store.ReserveProjectModelCall(t.Context(), "test", []db.ProjectModelInput{candidate}, 2, future)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("budget did not replenish: %v, %v", claimed, err)
	}
}

func TestProjectModelSuggestionsOwnerActionsAndSessionTree(t *testing.T) {
	c, h, store, mux := projectModelTestComp(t)
	ctx := t.Context()
	const machine, session = "computer", "seedlings"
	id := runtimeListID(machine, session)
	original := proto.SessionTreeNode{
		MachineID: machine, SessionID: session,
		RootMachineID: machine, RootSessionID: session,
		Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
		UpdatedAt: time.Now().UTC(),
	}
	if err := platformtest.PutTreeNode(ctx, h.graph, original, true); err != nil {
		t.Fatal(err)
	}
	if err := c.recordProjectSessions(ctx, store, map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", id): {MachineID: machine, SessionID: session, Title: "Seedlings", Branch: "spring"},
	}, []ProjectSortKey{NewProjectSortKey("session", id)}); err != nil {
		t.Fatal(err)
	}
	h.todos["water"] = NewTodoView("water", "Water seedlings", "", "", time.Time{})
	h.todoBodies["water"] = [2]string{"Water seedlings", ""}
	p := testProjectModelPass(t, c, store, 60, func(_ context.Context, _, user string, _ int) (string, error) {
		if !strings.Contains(user, "Seedlings") && !strings.Contains(user, "seedlings") {
			t.Fatalf("subject input = %s", user)
		}
		if strings.Contains(user, "Seedlings") && !strings.Contains(user, `"machine_id":"computer"`) {
			t.Fatalf("session item lacks its machine: %s", user)
		}
		return `{"project_id":"garden","confidence":0.60,"reason":"Plants"}`, nil
	})
	sessionSubject := testProjectSubject(t, "session", id)
	todoSubject := testProjectSubject(t, "todo", "water")
	for _, subject := range []db.ProjectSubject{sessionSubject, todoSubject} {
		if err := sortProjectModelSubject(t, &p, subject); err != nil {
			t.Fatal(err)
		}
	}
	nodeBefore, err := platformtest.GetTreeNode(ctx, h.graph, machine, session)
	if err != nil || nodeBefore == nil || nodeBefore.ParentSessionID != original.ParentSessionID || nodeBefore.ParentMachineID != original.ParentMachineID {
		t.Fatalf("suggestion moved the node: %+v (err=%v)", nodeBefore, err)
	}
	request := func(method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects/"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: status %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	if body := request(http.MethodGet, "unsorted", "", 200); !strings.Contains(body, `"suggestion_actions":true`) {
		t.Fatalf("suggestion action missing: %s", body)
	}
	confirm := "suggestions/session/" + url.PathEscape(id) + "/confirm"
	request(http.MethodPost, confirm, `{"project_id":"home"}`, 409)
	request(http.MethodPost, confirm, "{}", 200)
	assigned := readProjectModelAssignment(t, store, sessionSubject)
	target, err := store.GetProject(ctx, "garden")
	if err != nil {
		t.Fatal(err)
	}
	parent := ProjectNodeKey(target.NodeKey)
	nodeAfter, _ := platformtest.GetTreeNode(ctx, h.graph, machine, session)
	if !assigned.Locked || assigned.Source != "user" || assigned.ProjectID != "garden" ||
		nodeAfter == nil || nodeAfter.ParentSessionID != parent.SessionID || nodeAfter.ParentMachineID != parent.MachineID {
		t.Fatalf("confirmation did not file the session: %+v node=%+v", assigned, nodeAfter)
	}
	request(http.MethodPost, confirm, "{}", 409)

	dismiss := "suggestions/todo/water/dismiss"
	request(http.MethodPost, dismiss, "{}", 200)
	if err := sortProjectModelSubject(t, &p, todoSubject); err != nil {
		t.Fatal(err)
	}
	dismissed := readProjectModelAssignment(t, store, todoSubject)
	if dismissed.Locked || dismissed.State != "unassigned" || dismissed.ProjectID != "" {
		t.Fatalf("dismissed filing = %+v", dismissed)
	}

	h.todos["other"] = NewTodoView("other", "Plant herbs", "", "", time.Time{})
	h.todoBodies["other"] = [2]string{"Plant herbs", ""}
	p = testProjectModelPass(t, c, store, 60, func(_ context.Context, _, user string, _ int) (string, error) {
		var in projectModelInput
		if err := json.Unmarshal([]byte(user), &in); err != nil || len(in.Corrections) != 1 ||
			in.Corrections[0].ProjectID != "garden" || in.Corrections[0].Item.Branch != "spring" ||
			in.Corrections[0].Item.MachineID != "computer" {
			t.Fatalf("missing owner correction: %s (%v)", user, err)
		}
		return `{"project_id":"","confidence":0,"reason":""}`, nil
	})
	if err := sortProjectModelSubject(t, &p, testProjectSubject(t, "todo", "other")); err != nil {
		t.Fatal(err)
	}
}

func TestProjectModelSorterPromptGolden(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			model := projectSortModelFunc(func(_ context.Context, system, user string, _ int) (string, error) {
				got := system + "\n\n" + user
				wantPath := filepath.Join("..", "testdata", "prompts", "project_sort."+locale+".golden")
				want, err := os.ReadFile(wantPath)
				if err != nil {
					t.Fatalf("read golden %s: %v", wantPath, err)
				}
				if got != string(want) {
					t.Fatalf("prompt mismatch for %s:\ngot:\n%s\nwant:\n%s", locale, got, string(want))
				}
				return `{"results":[{"project_id":"garden","confidence":0.8,"reason":"Plants"},{"project_id":"","confidence":0,"reason":""}]}`, nil
			})
			input := projectModelInput{
				Projects:    []projectModelCandidate{{ProjectID: "garden", Name: "Garden", Scope: "Outdoor plants", Aliases: []string{"Vegetables"}}},
				Corrections: []projectModelCorrection{{ProjectID: "garden", Item: projectModelText{Kind: "todo", Title: "Water the herbs"}}},
				Items: []projectModelText{
					{Kind: "inbox_item", Title: "Plant delivery", Sender: "Garden shop"},
					{Kind: "inbox_item", Title: "Train receipt"},
				},
			}
			if _, err := askProjectModel(t.Context(), model, answerLanguage(locale), input); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectModelSorterSkipsAssistantOwnConversations(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.settings = NewSettingsView("", "", "", "main-conv", "bg-conv", []string{"lead-conv"})
	c, _ := newTestProjectsComponent(t, h)
	for _, sid := range []string{"main-conv", "bg-conv", "lead-conv"} {
		if !c.assistantOwnSession(ctx, `["box","`+sid+`"]`) {
			t.Errorf("%s should be skipped by the model sorter", sid)
		}
	}
	if c.assistantOwnSession(ctx, `["box","worker-1"]`) {
		t.Error("an ordinary session must stay eligible")
	}
}

func TestProjectModelSorterDefaultBudgetAndMaxBudget(t *testing.T) {
	def := defaultProjectModelSortSettings()
	if def.HourlyCallBudget != 300 {
		t.Fatalf("default HourlyCallBudget = %d, want 300", def.HourlyCallBudget)
	}
	if !def.valid() {
		t.Fatalf("default settings invalid: %+v", def)
	}
	atMax := def
	atMax.HourlyCallBudget = 5000
	if !atMax.valid() {
		t.Fatalf("HourlyCallBudget 5000 should be valid")
	}
	overMax := def
	overMax.HourlyCallBudget = 5001
	if overMax.valid() {
		t.Fatalf("HourlyCallBudget 5001 should be invalid")
	}
}

func TestProjectModelSorterBatchesSessionsAndOrdersRecentFirst(t *testing.T) {
	c, _, store, _ := projectModelTestComp(t)
	ctx := t.Context()
	now := time.Now().UTC()
	pending := make(map[ProjectSortKey]proto.Session, 25)
	keys := make([]ProjectSortKey, 0, 25)
	for i := range 25 {
		sid := fmt.Sprintf("sess-%02d", i)
		id := runtimeListID("box", sid)
		key := NewProjectSortKey("session", id)
		pending[key] = proto.Session{
			MachineID: "box",
			SessionID: sid,
			Title:     fmt.Sprintf("Plant care %02d", i),
			UpdatedAt: now.Add(time.Duration(i) * time.Minute),
		}
		keys = append(keys, key)
	}
	if err := c.recordProjectSessions(ctx, store, pending, keys); err != nil {
		t.Fatal(err)
	}
	ordered := orderedPendingProjectKeys(pending)
	if len(ordered) != 25 || ordered[0].id != runtimeListID("box", "sess-24") || ordered[24].id != runtimeListID("box", "sess-00") {
		t.Fatalf("ordered keys not sorted by recent activity first: first=%+v last=%+v", ordered[0], ordered[len(ordered)-1])
	}
	var batchSizes []int
	var firstBatchFirstTitle string
	model := func(_ context.Context, _, user string, _ int) (string, error) {
		var in projectModelInput
		if err := json.Unmarshal([]byte(user), &in); err != nil {
			t.Fatalf("invalid input: %v", err)
		}
		batchSizes = append(batchSizes, len(in.Items))
		if len(batchSizes) == 1 && len(in.Items) > 0 {
			firstBatchFirstTitle = in.Items[0].Title
		}
		if len(in.Items) == 1 {
			return `{"project_id":"garden","confidence":0.9,"reason":"Plants"}`, nil
		}
		out := make([]json.RawMessage, len(in.Items))
		for i := range in.Items {
			out[i] = json.RawMessage(`{"project_id":"garden","confidence":0.9,"reason":"Plants"}`)
		}
		raw, _ := json.Marshal(map[string][]json.RawMessage{"results": out})
		return string(raw), nil
	}
	p := testProjectModelPass(t, c, store, 10, model)
	p.model.batchSessions = true
	for _, key := range ordered {
		if err := sortProjectModelSubject(t, &p, testProjectSubject(t, "session", key.id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.flushModelBatches(ctx); err != nil {
		t.Fatal(err)
	}
	if len(batchSizes) != 2 || batchSizes[0] != 20 || batchSizes[1] != 5 {
		t.Fatalf("session batch sizes = %v, want [20 5]", batchSizes)
	}
	if firstBatchFirstTitle != "Plant care 24" {
		t.Fatalf("first sorted session title = %q, want %q", firstBatchFirstTitle, "Plant care 24")
	}
	if a := readProjectModelAssignment(t, store, testProjectSubject(t, "session", runtimeListID("box", "sess-24"))); a.State != "assigned" || a.ProjectID != "garden" {
		t.Fatalf("sess-24 assignment = %+v", a)
	}
}

func TestProjectModelSorterFallbackForRoutingUsesReserveAndContext(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	ctx := t.Context()
	// Exhaust the normal budget (1) using an unrelated todo.
	h.todos["backlog"] = NewTodoView("backlog", "Backlog item", "", "", time.Time{})
	h.todoBodies["backlog"] = [2]string{"Backlog item", ""}
	if _, err := store.ReserveProjectModelCall(ctx, "rev", []db.ProjectModelInput{
		{Subject: testProjectSubject(t, "todo", "backlog"), Version: "v1"},
	}, 1, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	// Record a session whose title/folder alone do not match any static rule.
	const machine, sid = "box", "active-card-session"
	id := runtimeListID(machine, sid)
	if err := c.recordProjectSessions(ctx, store, map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", id): {MachineID: machine, SessionID: sid, Title: "General debugging", Cwd: "/home/dev/wksp"},
	}, []ProjectSortKey{NewProjectSortKey("session", id)}); err != nil {
		t.Fatal(err)
	}

	// Verify held_out sessions are never overridden by routing fallback.
	const heldSID = "held-out-session"
	heldID := runtimeListID(machine, heldSID)
	if err := c.recordProjectSessions(ctx, store, map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", heldID): {MachineID: machine, SessionID: heldSID, Title: "General debugging"},
	}, []ProjectSortKey{NewProjectSortKey("session", heldID)}); err != nil {
		t.Fatal(err)
	}
	heldSubj := testProjectSubject(t, "session", heldID)
	if _, err := store.AssignProject(ctx, heldSubj.Filing(assistantwire.ProjectAssignment{
		Source: "user", State: "held_out", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}

	var sawCardContext bool
	p := testProjectModelPass(t, c, store, 1, func(_ context.Context, _, user string, _ int) (string, error) {
		if strings.Contains(user, "Fix tomato greenhouse irrigation") {
			sawCardContext = true
			return `{"project_id":"garden","confidence":0.92,"reason":"Card mentions greenhouse irrigation"}`, nil
		}
		return `{"project_id":"","confidence":0,"reason":""}`, nil
	})
	// Normal budget (1) is exhausted, so standard runModelSort does not call the model.
	subject := testProjectSubject(t, "session", id)
	if err := sortProjectModelSubject(t, &p, subject); err != nil {
		t.Fatal(err)
	}
	if a := readProjectModelAssignment(t, store, subject); a.ProjectID != "" {
		t.Fatalf("expected standard sort to be budget-limited, got %+v", a)
	}

	// Now run the fallback path with reserve budget and card context.
	record, err := c.projectAttributes(ctx, store, subject)
	if err != nil || record == nil {
		t.Fatalf("projectAttributes: %v", err)
	}
	extra := "Fix tomato greenhouse irrigation"
	text := appendRoutingContext(p.modelText(ctx, *record), extra)
	item := projectModelSubject{record: *record, text: text, version: text.version()}
	if err := p.runModelSortWithOptions(ctx, []projectModelSubject{item}, p.model.budget+projectModelFallbackReserve, projectModelFallbackTimeout, extra); err != nil {
		t.Fatal(err)
	}
	if !sawCardContext {
		t.Fatal("routing fallback did not pass card context to the model")
	}
	if a := readProjectModelAssignment(t, store, subject); a.State != "assigned" || a.ProjectID != "garden" {
		t.Fatalf("routing fallback assignment = %+v, want assigned to garden", a)
	}
	if c.SortSessionForRouting(ctx, machine, heldSID, extra) {
		t.Fatal("SortSessionForRouting must not refile a held_out session")
	}
}

// Every session list a machine sends queues all its sessions, so an unfiled session is evaluated on many passes: its
// first message is read from the node once for a while, and a session without one yet is asked again. A rewind can
// replace the first message under the same session, so the memo only lasts firstMessageMemoTTL.
func TestProjectModelTextRemembersFirstMessageBriefly(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	h.SetDevices(assistantwire.Device{ID: "box", Online: true, Reachable: true})
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	restore := firstMessageNow
	firstMessageNow = func() time.Time { return now }
	t.Cleanup(func() { firstMessageNow = restore })
	calls := map[string]int{}
	prompt := "Water the ferns"
	h.firstMessage = func(_, id string) (string, bool) {
		calls[id]++
		if id == "talked" {
			return prompt, true
		}
		return "", true
	}
	model := func(context.Context, string, string, int) (string, error) { return "", nil }
	firstOf := func(id string) string {
		t.Helper()
		p := testProjectModelPass(t, c, store, 10, model)
		first, _ := p.sessionModelText(t.Context(), [2]string{"box", id}, "")
		return first
	}
	for range 3 {
		if got := firstOf("talked"); got != "Water the ferns" {
			t.Fatalf("first message = %q", got)
		}
		if got := firstOf("silent"); got != "" {
			t.Fatalf("silent first message = %q", got)
		}
	}
	if calls["talked"] != 1 || calls["silent"] != 3 {
		t.Fatalf("FirstMessage calls = %v, want talked once and silent every pass", calls)
	}
	prompt = "Repot the cactus" // rewound to its first turn and started over
	now = now.Add(firstMessageMemoTTL)
	if got := firstOf("talked"); got != "Repot the cactus" || calls["talked"] != 2 {
		t.Fatalf("after the memo lapsed first = %q (calls %d), want the new prompt read again", got, calls["talked"])
	}
}

// historyStore adds a stored conversation history to the test store, as the database has.
type historyStore struct {
	platform.Store
	history string
	first   string
	reads   int
}

func (s *historyStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return &db.ConversationHistory{History: s.history, Coverage: []conversationlog.Range{{From: 0, Through: 10}}}, nil
}

func (s *historyStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]conversationlog.Item, error) {
	s.reads++
	return []conversationlog.Item{{Item: proto.Item{Role: "user", Kind: proto.KindText, Text: s.first}}}, nil
}

// A stored history replaced under the same session (a rewind starts a new generation) is read again at once.
func TestProjectModelTextRereadsFirstMessageOfNewHistory(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	hs := &historyStore{Store: h.Store(), history: "gen-1", first: "Water the ferns"}
	h.SetStore(hs)
	model := func(context.Context, string, string, int) (string, error) { return "", nil }
	firstOf := func() string {
		t.Helper()
		p := testProjectModelPass(t, c, store, 10, model)
		first, _ := p.sessionModelText(t.Context(), [2]string{"box", "talked"}, "")
		return first
	}
	if firstOf() != "Water the ferns" || firstOf() != "Water the ferns" || hs.reads != 1 {
		t.Fatalf("same history read %d times, want once", hs.reads)
	}
	hs.history, hs.first = "gen-2", "Repot the cactus"
	if got := firstOf(); got != "Repot the cactus" || hs.reads != 2 {
		t.Fatalf("new history first = %q after %d reads, want the new prompt", got, hs.reads)
	}
}

// A pass that answers from its own per-pass value after the history moved on (a rewind while the model ran) must not
// store that old prompt under the new history for later passes.
func TestProjectModelTextPassValueDoesNotPoisonMemo(t *testing.T) {
	c, h, store, _ := projectModelTestComp(t)
	hs := &historyStore{Store: h.Store(), history: "gen-1", first: "Water the ferns"}
	h.SetStore(hs)
	model := func(context.Context, string, string, int) (string, error) { return "", nil }
	p := testProjectModelPass(t, c, store, 10, model)
	ref := [2]string{"box", "talked"}
	if first, _ := p.sessionModelText(t.Context(), ref, ""); first != "Water the ferns" {
		t.Fatalf("first = %q", first)
	}
	hs.history, hs.first = "gen-2", "Repot the cactus"
	p.sessionModelText(t.Context(), ref, "") // the same pass, as revalidation after the model answers
	next := testProjectModelPass(t, c, store, 10, model)
	if first, _ := next.sessionModelText(t.Context(), ref, ""); first != "Repot the cactus" {
		t.Fatalf("next pass first = %q, want the new history's prompt", first)
	}
}
