package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHTTPPlanStartOverlapReturnsLocalizedUserMessageAndLink(t *testing.T) {
	s, f, _ := briefService(t, "Can you reproduce it with a rotated phone?")
	intent := "Reproduce the landscape login crash on a rotated phone"
	planArgs := briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"})

	// Plan is created open while no overlapping work exists yet.
	got, refused := tool(t, s, "task_plan", planArgs)
	planID := planIDRe.FindString(got)
	if refused || planID == "" {
		t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
	}

	// Same work is then dispatched into an existing to-do.
	existing, err := s.createTodo(t.Context(), "Fix the landscape crash on login", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(t.Context(), existing.ID, "box", "previous", "login", "/code/other-worktree", "claude"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.dispatchMatch = similarityReply
	f.mu.Unlock()
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, PublicURL: "https://hub.example.com"}, nil
	})

	for _, tc := range []struct {
		lang       string
		wantSubstr string
	}{
		{"en", "This work is already covered by “" + existing.Title + "”."},
		{"zh-Hans", "这项工作已经由「" + existing.Title + "」在做。"}, // i18n-ignore: verifying localized server response
		{"ja", "この作業はすでに「" + existing.Title + "」で進めています。"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
			req.Header.Set("Accept-Language", tc.lang)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
			}
			var body struct {
				Error     string `json:"error"`
				Code      string `json:"code"`
				Retryable *bool  `json:"retryable"`
				TodoID    string `json:"todo_id"`
				TodoTitle string `json:"todo_title"`
				TodoURL   string `json:"todo_url"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v (%s)", err, rec.Body.String())
			}
			if body.Code != "plan_overlap" {
				t.Fatalf("code = %q, want plan_overlap", body.Code)
			}
			if body.Retryable == nil || *body.Retryable {
				t.Fatalf("retryable = %v, want false", body.Retryable)
			}
			if body.TodoID != existing.ID || body.TodoTitle != existing.Title {
				t.Fatalf("todo link metadata = (%q, %q), want (%q, %q)", body.TodoID, body.TodoTitle, existing.ID, existing.Title)
			}
			wantURL := "https://hub.example.com/todos/" + existing.ID
			if body.TodoURL != wantURL {
				t.Fatalf("todo_url = %q, want %q", body.TodoURL, wantURL)
			}
			if body.Error != tc.wantSubstr {
				t.Fatalf("error = %q, want %q", body.Error, tc.wantSubstr)
			}
			for _, forbidden := range []string{existing.ID, "todo_", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
				if strings.Contains(body.Error, forbidden) {
					t.Errorf("user-facing error leaked %q: %q", forbidden, body.Error)
				}
			}
		})
	}

	// Fallback relative URL when hub has no configured public_url.
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{}, nil
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var fallback struct {
		TodoURL string `json:"todo_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.TodoURL != "/todos/"+existing.ID {
		t.Fatalf("fallback todo_url = %q, want /todos/%s", fallback.TodoURL, existing.ID)
	}

	// Agent-facing task_plan refusal text must stay unchanged.
	agentRefusal, agentRefused := tool(t, s, "task_plan", planArgs)
	if !agentRefused {
		t.Fatalf("expected task_plan refusal, got %s", agentRefusal)
	}
	for _, want := range []string{existing.ID, existing.Title, "high overlap", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if !strings.Contains(agentRefusal, want) {
			t.Errorf("agent-facing refusal lost %q: %s", want, agentRefusal)
		}
	}
}

func TestHTTPPlanStartRepositoryDuplicateOverlapReturnsUserMessageAndLink(t *testing.T) {
	link := "https://github.com/example/project/issues/42"
	s, _, database, existing := repositoryDuplicateService(t)
	s.mainPlansWait = true

	// Create an open waiting plan before the repository link is bound to the existing to-do.
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title":          "Follow up on issue 42",
		"prompt":         "Investigate " + link,
		"user_requested": true,
		"owner_step":     "outward",
	}))
	planID := planIDRe.FindString(got)
	if refused || planID == "" {
		t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
	}
	addRepositoryDuplicateLinks(t, s, existing.ID, link)

	// User clicks Start over HTTP -> localized plain-language 409 plan_overlap with task link.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set("Accept-Language", "zh-Hans")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error     string `json:"error"`
		Code      string `json:"code"`
		TodoID    string `json:"todo_id"`
		TodoTitle string `json:"todo_title"`
		TodoURL   string `json:"todo_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Code != "plan_overlap" || body.TodoID != existing.ID || body.TodoTitle != existing.Title || body.TodoURL != "/todos/"+existing.ID {
		t.Fatalf("unexpected overlap body: %+v", body)
	}
	if !strings.Contains(body.Error, existing.Title) {
		t.Fatalf("error = %q, want title %q", body.Error, existing.Title)
	}
	for _, forbidden := range []string{existing.ID, "todo_", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if strings.Contains(body.Error, forbidden) {
			t.Errorf("user-facing error leaked %q: %q", forbidden, body.Error)
		}
	}

	// Agent-facing task_plan refusal text remains unchanged.
	agentRefusal, agentRefused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title":          "Another follow up on issue 42",
		"prompt":         "Investigate " + link,
		"user_requested": true,
	}))
	if !agentRefused {
		t.Fatalf("expected repository duplicate refusal, got %s", agentRefusal)
	}
	for _, want := range []string{existing.ID, existing.Title, link, "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if !strings.Contains(agentRefusal, want) {
			t.Errorf("agent-facing repository duplicate refusal lost %q: %s", want, agentRefusal)
		}
	}
	_ = database
}

func TestParentTodoWithRunningSubtaskRollsUpInBoardDetailAndSnapshotPostgres(t *testing.T) {
	e, _ := topologyPostgres(t)
	parent := e.create("Parent umbrella goal")
	child := createRequestAndPiece(t, e.s, "", "Running child work", "", parent.ID, nil)
	e.sessions("server", proto.Session{
		SessionID: "worker-1",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Editing files",
	})
	e.must(http.MethodPut, "/api/v1/todos/"+child.ID+"/agents/server/worker-1", "")

	// List + board projection: parent must appear in working / in_progress, never todo.
	list := readTodoBoardForTest(t, e)
	pi := slices.IndexFunc(list.Todos, func(row listedTodo) bool { return row.ID == parent.ID })
	if pi < 0 {
		t.Fatalf("parent missing from list: %+v", list.Todos)
	}
	parentRow := list.Todos[pi]
	if parentRow.View == nil || parentRow.View.Phase != assistantwire.TodoPhaseWorking || parentRow.View.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent list view = %+v, want working/working", parentRow.View)
	}
	if list.Counts.InProgress != 1 || list.Counts.Sections[assistantwire.TodoListSectionTodo] != 0 {
		t.Fatalf("list counts = %+v, want in_progress=1 todo=0", list.Counts)
	}
	if list.Board == nil {
		t.Fatal("expected board projection")
	}
	ipGroup := requireBoardStatusGroup(t, list.Board, boardSectionInProgress)
	if ipGroup.VisibleCount != 1 || ipGroup.Entries[0].TodoID.String() != parent.ID {
		t.Fatalf("in_progress group = %+v, want parent %s", ipGroup, parent.ID)
	}
	todoGroup := requireBoardStatusGroup(t, list.Board, boardSectionTodo)
	if todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want 0 visible rows", todoGroup)
	}

	// Detail endpoint agrees with list.
	var detail struct{ Todo listedTodo }
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/todos/"+parent.ID, "").Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Todo.View == nil || detail.Todo.View.Phase != assistantwire.TodoPhaseWorking || detail.Todo.View.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent detail view = %+v, want working/working", detail.Todo.View)
	}

	// Snapshot reports parent as working rather than "not_started".
	snap := e.s.snapshotTasks(t.Context(), "")
	var parentState string
	for _, item := range snap {
		if item.ID == parent.ID {
			parentState = item.State
			break
		}
	}
	if parentState != taskStateLabel("working") {
		t.Fatalf("snapshot parent state = %q, want %q", parentState, taskStateLabel("working"))
	}
}

func TestSnapshotParentTodoRollsUpRunningAndWaitingSubtask(t *testing.T) {
	s, f := newQuietService(t)
	parent, err := s.createTodo(t.Context(), "Parent umbrella goal", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.createTodo(t.Context(), "Active subtask", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[child.ID].PartOf = parent.ID
	s.todos.mu.Unlock()
	if err := s.linkTodoAgent(t.Context(), child.ID, "box", "worker-1", "subtask agent", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{
		SessionID: "worker-1",
		MachineID: "box",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Running checks",
	})

	snap := s.snapshotTasks(t.Context(), "")
	var parentState string
	for _, item := range snap {
		if item.ID == parent.ID {
			parentState = item.State
			break
		}
	}
	if parentState != taskStateLabel("working") {
		t.Fatalf("snapshot parent state = %q, want %q (not %q)", parentState, taskStateLabel("working"), taskStateLabel("not_started"))
	}
}

type fakeRepoDupStore struct {
	*planMemStore
	links map[string][]string
}

func (f *fakeRepoDupStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	urls := f.links[id]
	if len(urls) == 0 {
		return repository.TaskSet{}, nil
	}
	var links []repository.TaskLink
	for _, u := range urls {
		links = append(links, repository.TaskLink{CanonicalURL: u})
	}
	return repository.TaskSet{
		Repositories: []repository.TaskRepository{{Links: links}},
	}, nil
}

func (f *fakeRepoDupStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (f *fakeRepoDupStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (f *fakeRepoDupStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func TestHTTPPlanStartRepositoryDuplicateOverlapInMemory(t *testing.T) {
	link := "https://github.com/example/project/issues/42"
	st := &fakeRepoDupStore{
		planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		links:        map[string][]string{},
	}
	s, _, _ := briefServiceOn(t, st, "Follow up on issue 42")
	existing, err := s.createTodo(t.Context(), "Repair the parser", "Existing work", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title":          "Follow up on issue 42",
		"prompt":         "Investigate " + link,
		"user_requested": true,
		"owner_step":     "outward",
	}))
	planID := planIDRe.FindString(got)
	if refused || planID == "" {
		t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
	}
	st.links[existing.ID] = []string{link}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set("Accept-Language", "zh-Hans")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error     string `json:"error"`
		Code      string `json:"code"`
		TodoID    string `json:"todo_id"`
		TodoTitle string `json:"todo_title"`
		TodoURL   string `json:"todo_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Code != "plan_overlap" || body.TodoID != existing.ID || body.TodoTitle != existing.Title || body.TodoURL != "/todos/"+existing.ID {
		t.Fatalf("unexpected overlap body: %+v", body)
	}
	for _, forbidden := range []string{existing.ID, "todo_", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if strings.Contains(body.Error, forbidden) {
			t.Errorf("user-facing error leaked %q: %q", forbidden, body.Error)
		}
	}

	agentRefusal, agentRefused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title":          "Another follow up on issue 42",
		"prompt":         "Investigate " + link,
		"user_requested": true,
	}))
	if !agentRefused {
		t.Fatalf("expected repository duplicate refusal, got %s", agentRefusal)
	}
	for _, want := range []string{existing.ID, existing.Title, link, "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if !strings.Contains(agentRefusal, want) {
			t.Errorf("agent-facing repository duplicate refusal lost %q: %s", want, agentRefusal)
		}
	}
}

func TestParentTodoWithRunningSubtaskRollsUpInBoardAndDetailInMemory(t *testing.T) {
	s, f := newQuietService(t)
	setTodosV2ForTest(t, s, true, false)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Parent umbrella goal"}); bad {
		t.Fatal(out)
	}
	parent, ok := todoByTitle(s, "Parent umbrella goal")
	if !ok {
		t.Fatal("missing parent")
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Running child work", "part_of": parent.ID}); bad {
		t.Fatal(out)
	}
	child, ok := todoByTitle(s, "Running child work")
	if !ok {
		t.Fatal("missing child")
	}
	if err := s.linkTodoAgent(t.Context(), child.ID, "box", "worker-1", "subtask agent", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{
		SessionID: "worker-1",
		MachineID: "box",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Editing files",
	})

	resp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Todos  []listedTodo                       `json:"todos"`
		Counts assistantwire.TodoCounts           `json:"counts"`
		Board  *assistantwire.TodoBoardProjection `json:"board"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	pi := slices.IndexFunc(payload.Todos, func(row listedTodo) bool { return row.ID == parent.ID })
	if pi < 0 {
		t.Fatalf("parent missing from list")
	}
	if v := payload.Todos[pi].View; v == nil || v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent view = %+v, want working/working", v)
	}
	if payload.Counts.InProgress != 1 || payload.Counts.Sections[assistantwire.TodoListSectionTodo] != 0 {
		t.Fatalf("counts = %+v, want in_progress=1 todo=0", payload.Counts)
	}
	ipGroup := requireBoardStatusGroup(t, payload.Board, boardSectionInProgress)
	if ipGroup.VisibleCount != 1 || ipGroup.Entries[0].TodoID.String() != parent.ID {
		t.Fatalf("in_progress group = %+v, want parent %s", ipGroup, parent.ID)
	}
	todoGroup := requireBoardStatusGroup(t, payload.Board, boardSectionTodo)
	if todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want 0 visible", todoGroup)
	}

	detailResp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos/"+parent.ID, "")
	if detailResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos/{id}: %d %s", detailResp.Code, detailResp.Body.String())
	}
	var detail struct{ Todo listedTodo }
	if err := json.Unmarshal(detailResp.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if v := detail.Todo.View; v == nil || v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent detail view = %+v, want working/working", v)
	}
}
