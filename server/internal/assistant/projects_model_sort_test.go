package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	projectscomp "github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

type projectSortModelFunc func(context.Context, string, string, int) (string, error)

func (f projectSortModelFunc) Complete(ctx context.Context, system, user string, tokens int) (string, error) {
	return f(ctx, system, user, tokens)
}

func projectModelTestService(t *testing.T) (*Service, projectscomp.ProjectStore) {
	t.Helper()
	s := New(Options{})
	if err := s.initializeProjectTree(t.Context()); err != nil {
		t.Fatal(err)
	}
	store := s.projectStore()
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
	if _, err := s.loadTodoInventory(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, store
}

func testProjectModelPass(t *testing.T, s *Service, budget int, model projectSortModelFunc) projectscomp.TestHookProjectSortPass {
	t.Helper()
	p, err := s.projects().TestHookProjectRulePass(t.Context(), s.projectStore())
	if err != nil {
		t.Fatal(err)
	}
	projectscomp.TestHookUseProjectModel(&p, budget, func(context.Context) projectscomp.TestHookProjectSortModel { return model })
	return p
}

func sortProjectModelSubject(t *testing.T, pass *projectscomp.TestHookProjectSortPass, subject db.ProjectSubject) error {
	t.Helper()
	found, err := projectscomp.TestHookSortSubject(t.Context(), pass, subject)
	if !found && err == nil {
		t.Fatalf("missing attributes for %+v", subject)
	}
	return err
}

func readProjectModelAssignment(t *testing.T, store projectscomp.ProjectStore, subject db.ProjectSubject) assistantwire.ProjectAssignment {
	t.Helper()
	a, err := projectscomp.ProjectAssignmentOrEmpty(t.Context(), store, subject)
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
			s, store := projectModelTestService(t)
			s.todos.todos["seedlings"] = &Todo{ID: "seedlings", Title: "Seedlings", Notes: "Water after planting"}
			model := func(_ context.Context, _, user string, _ int) (string, error) {
				var in projectscomp.TestHookProjectModelInput
				if json.Unmarshal([]byte(user), &in) != nil || len(in.Projects) != 2 || len(in.Items) != 1 ||
					in.Projects[0].Scope != "Outdoor plants only" || in.Projects[0].Description != "Plant care" ||
					len(in.Projects[0].Aliases) != 1 || in.Items[0].Notes != "Water after planting" {
					t.Fatalf("model input = %s", user)
				}
				return tc.output, nil
			}
			p := testProjectModelPass(t, s, 60, model)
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
	s, store := projectModelTestService(t)
	ctx := t.Context()
	installTestProjectRule(t, s, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Repair"}})
	for _, id := range []string{"rule", "lock", "held"} {
		s.todos.todos[id] = &Todo{ID: id, Title: "Repair fence"}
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
	p := testProjectModelPass(t, s, 60, func(context.Context, string, string, int) (string, error) {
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
			s, store := projectModelTestService(t)
			ctx := t.Context()
			subject := testProjectSubject(t, "todo", "water")
			s.todos.todos["water"] = &Todo{ID: "water", Title: "Water seedlings"}
			p := testProjectModelPass(t, s, 60, func(context.Context, string, string, int) (string, error) {
				switch change {
				case "rules":
					installTestProjectRule(t, s, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Water"}})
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
					s.todos.todos["water"].Title = "Repair a door"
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
	s, store := projectModelTestService(t)
	todo := &Todo{ID: "water", Title: "Water seedlings"}
	s.todos.todos[todo.ID] = todo
	subject := testProjectSubject(t, "todo", todo.ID)
	calls := 0
	model := func(context.Context, string, string, int) (string, error) {
		calls++
		return "", errors.New("model unavailable")
	}
	sort := func(want int) {
		t.Helper()
		p := testProjectModelPass(t, s, 60, model)
		if err := sortProjectModelSubject(t, &p, subject); err != nil || calls != want {
			t.Fatalf("calls = %d, want %d (err = %v)", calls, want, err)
		}
	}
	sort(1)
	sort(1)
	todo.Notes = "Water in the morning"
	sort(2)
	todo.Notes = ""
	sort(2)
	todo.Notes = "Check it again this afternoon"
	sort(2)
	installTestProjectRule(t, s, "home", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"Unrelated"}})
	sort(3)
	if a := readProjectModelAssignment(t, store, subject); a.State != "unassigned" || a.ProjectID != "" {
		t.Fatalf("failure filed a project: %+v", a)
	}
}

func TestProjectModelSorterBatchesInboxAndSharesHourlyBudget(t *testing.T) {
	s, store := projectModelTestService(t)
	s.inbox.items = make(map[string]*InboxItem)
	var batchSizes []int
	model := func(_ context.Context, _, user string, _ int) (string, error) {
		var in projectscomp.TestHookProjectModelInput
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
	p := testProjectModelPass(t, s, 2, model)
	for i := range 43 {
		id := fmt.Sprintf("item-%d", i)
		s.inbox.items[id] = &InboxItem{ID: id, Title: "Plants", Summary: "Watering guide", Source: "mail", Sender: "Gardener", Preview: "Plants need water"}
		if err := sortProjectModelSubject(t, &p, testProjectSubject(t, "inbox_item", id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := projectscomp.TestHookFlushModelInbox(t.Context(), &p); err != nil {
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
	s, store := projectModelTestService(t)
	ctx := t.Context()
	const machine, session = "computer", "seedlings"
	id := runtimeListID(machine, session)
	original, err := s.sessionTreeStore().SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: machine, SessionID: session})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.projects().TestHookRecordProjectSessions(ctx, store, map[projectscomp.ProjectSortKey]proto.Session{
		projectscomp.NewProjectSortKey("session", id): {MachineID: machine, SessionID: session, Title: "Seedlings", Branch: "spring"},
	}, []projectscomp.ProjectSortKey{projectscomp.NewProjectSortKey("session", id)}); err != nil {
		t.Fatal(err)
	}
	s.todos.todos["water"] = &Todo{ID: "water", Title: "Water seedlings"}
	p := testProjectModelPass(t, s, 60, func(_ context.Context, _, user string, _ int) (string, error) {
		if !strings.Contains(user, "Seedlings") && !strings.Contains(user, "seedlings") {
			t.Fatalf("subject input = %s", user)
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
	getNode := func() *proto.SessionTreeNode {
		t.Helper()
		node, err := s.sessionTreeStore().SessionTreeGet(ctx, machine, session)
		if err != nil || node == nil {
			t.Fatalf("session node = %+v, %v", node, err)
		}
		return node
	}
	if node := getNode(); node.ParentSessionID != original.ParentSessionID || node.ParentMachineID != original.ParentMachineID {
		t.Fatalf("suggestion moved the node: %+v", node)
	}

	request := func(method, path, role, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects/"+path, strings.NewReader(body))
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: status %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	if body := request(http.MethodGet, "unsorted", roleFull, "", 200); !strings.Contains(body, `"suggestion_actions":true`) {
		t.Fatalf("suggestion action missing: %s", body)
	}
	confirm := "suggestions/session/" + url.PathEscape(id) + "/confirm"
	request(http.MethodPost, confirm, roleExtension, "{}", 403)
	request(http.MethodPost, confirm, roleFull, `{"project_id":"home"}`, 409)
	request(http.MethodPost, confirm, roleFull, "{}", 200)
	assigned := readProjectModelAssignment(t, store, sessionSubject)
	target, err := store.GetProject(ctx, "garden")
	if err != nil {
		t.Fatal(err)
	}
	parent := projectscomp.ProjectNodeKey(target.NodeKey)
	node := getNode()
	if !assigned.Locked || assigned.Source != "user" || assigned.ProjectID != "garden" ||
		node.ParentSessionID != parent.SessionID || node.ParentMachineID != parent.MachineID {
		t.Fatalf("confirmation did not file the session: %+v", assigned)
	}
	request(http.MethodPost, confirm, roleFull, "{}", 409)

	dismiss := "suggestions/todo/water/dismiss"
	request(http.MethodPost, dismiss, roleAnswer, "{}", 403)
	request(http.MethodPost, dismiss, roleFull, "{}", 200)
	if err := sortProjectModelSubject(t, &p, todoSubject); err != nil {
		t.Fatal(err)
	}
	dismissed := readProjectModelAssignment(t, store, todoSubject)
	if dismissed.Locked || dismissed.State != "unassigned" || dismissed.ProjectID != "" {
		t.Fatalf("dismissed filing = %+v", dismissed)
	}

	s.todos.todos["other"] = &Todo{ID: "other", Title: "Plant herbs"}
	p = testProjectModelPass(t, s, 60, func(_ context.Context, _, user string, _ int) (string, error) {
		var in projectscomp.TestHookProjectModelInput
		if err := json.Unmarshal([]byte(user), &in); err != nil || len(in.Corrections) != 1 ||
			in.Corrections[0].ProjectID != "garden" || in.Corrections[0].Item.Branch != "spring" {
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
				golden(t, "project_sort."+locale, system+"\n\n"+user)
				return `{"results":[{"project_id":"garden","confidence":0.8,"reason":"Plants"},{"project_id":"","confidence":0,"reason":""}]}`, nil
			})
			input := projectscomp.TestHookProjectModelInput{
				Projects:    []projectscomp.TestHookProjectModelCandidate{{ProjectID: "garden", Name: "Garden", Scope: "Outdoor plants", Aliases: []string{"Vegetables"}}},
				Corrections: []projectscomp.TestHookProjectModelCorrection{{ProjectID: "garden", Item: projectscomp.TestHookProjectModelText{Kind: "todo", Title: "Water the herbs"}}},
				Items: []projectscomp.TestHookProjectModelText{
					{Kind: "inbox_item", Title: "Plant delivery", Sender: "Garden shop"},
					{Kind: "inbox_item", Title: "Train receipt"},
				},
			}
			if _, err := projectscomp.TestHookAskProjectModel(t.Context(), model, answerLanguage(locale), input); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectModelSorterSkipsAssistantOwnConversations(t *testing.T) {
	ctx := t.Context()
	store := &memStore{}
	s := New(Options{Store: func() Store { return store }})
	setSettings(t, s, func(v *Settings) {
		v.Main, v.BackgroundSupervisor, v.Leaders = "main-conv", "bg-conv", []string{"lead-conv"}
	})
	for _, sid := range []string{"main-conv", "bg-conv", "lead-conv"} {
		if !s.projects().TestHookAssistantOwnSession(ctx, `["box","`+sid+`"]`) {
			t.Errorf("%s should be skipped by the model sorter", sid)
		}
	}
	if s.projects().TestHookAssistantOwnSession(ctx, `["box","worker-1"]`) {
		t.Error("an ordinary session must stay eligible")
	}
}
