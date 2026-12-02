package assistant

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func enableCoreTaskReads(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.TasksKernel = tasksKernelSetting{state: tasksKernelEnabled} })
}

func TestCoreTaskReadsShareTheTodoLedger(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		old := e.create("Old finished task")
		oldPath := "/api/v1/todos/" + old.ID
		e.must(http.MethodPatch, oldPath, `{"done":true}`)
		const listPath = "/api/v1/tasks?limit=1"
		if w := e.do(http.MethodGet, listPath, ""); w.Code != http.StatusConflict {
			t.Fatalf("disabled task list: %d %s", w.Code, w.Body)
		}
		enableCoreTaskReads(t, e.s)
		open := e.create("Current task")
		legacyList := e.must(http.MethodGet, "/api/v1/todos?closed_limit=1", "")
		var oldList todosList
		if err := json.Unmarshal(legacyList.Body.Bytes(), &oldList); err != nil || oldList.Board == nil {
			t.Fatalf("legacy list did not carry its board: %v", err)
		}
		w := e.must(http.MethodGet, listPath, "")
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil || len(keys) != 3 || keys["tasks"] == nil || keys["counts"] == nil || keys["next_cursor"] == nil {
			t.Fatalf("expected only the flat list contract, got %s (%v)", w.Body, err)
		}
		var first assistantwire.TaskList
		if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || len(first.Tasks) != 1 || first.Tasks[0].ID.String() != open.ID || first.Tasks[0].Manager != assistantwire.AssistantID {
			t.Fatalf("first page = %+v (%v)", first, err)
		}
		if first.Counts.Open != 1 || first.Counts.Closed != 1 || first.Counts.NeedsYou != 0 || first.NextCursor == "" {
			t.Fatalf("counts or cursor: %+v", first)
		}
		const revisionHeader = "X-Persona-Tasks-Revision"
		etag, revision := w.Header().Get("ETag"), w.Header().Get(revisionHeader)
		if etag == "" || revision == "" || etag == revision {
			t.Fatalf("missing distinct list validators: ETag %q, revision %q", etag, revision)
		}
		for _, check := range []struct{ path, tag string }{{listPath, etag}, {"/api/v1/tasks/revision", revision}} {
			r := httptest.NewRequest(http.MethodGet, check.path, nil)
			r.Header.Set("If-None-Match", check.tag)
			fresh := httptest.NewRecorder()
			e.s.ServeHTTP(fresh, r)
			if fresh.Code != http.StatusNotModified || fresh.Body.Len() != 0 || fresh.Header().Get(revisionHeader) != revision {
				t.Fatalf("%s conditional read: %d %s (%v)", check.path, fresh.Code, fresh.Body, fresh.Header())
			}
		}
		w = e.must(http.MethodGet, listPath+"&cursor="+url.QueryEscape(first.NextCursor.String()), "")
		var second assistantwire.TaskList
		if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil || len(second.Tasks) != 1 || second.Tasks[0].ID.String() != old.ID || second.NextCursor != "" || second.Counts != first.Counts {
			t.Fatalf("second page = %+v (%v)", second, err)
		}

		newPath := "/api/v1/tasks/" + old.ID
		var core struct {
			Task struct {
				assistantwire.TaskSummary
				Notes  string
				DoneAt *time.Time `json:"done_at"`
			}
		}
		var legacy struct{ Todo Todo }
		if err := json.Unmarshal(e.must(http.MethodGet, oldPath, "").Body.Bytes(), &legacy); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &core); err != nil {
			t.Fatal(err)
		}
		if core.Task.Phase != assistantwire.CoreTaskPhaseDone || string(core.Task.Title) != legacy.Todo.Title || core.Task.Notes != legacy.Todo.Notes || core.Task.DoneAt == nil || legacy.Todo.DoneAt == nil || !core.Task.DoneAt.Equal(*legacy.Todo.DoneAt) {
			t.Fatalf("new and legacy detail disagree: %+v vs %+v", core.Task, legacy.Todo)
		}
		if got := e.must(http.MethodGet, "/api/v1/todos?closed_limit=1", ""); !bytes.Equal(legacyList.Body.Bytes(), got.Body.Bytes()) ||
			legacyList.Header().Get(assistantwire.TodoRevisionHeader) != got.Header().Get(assistantwire.TodoRevisionHeader) {
			t.Fatal("a Core read changed the legacy board list or its revision")
		}
		e.must(http.MethodPatch, oldPath, `{"done":false,"title":"Reopened task"}`)
		if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &core); err != nil || core.Task.DoneAt != nil || core.Task.Title != "Reopened task" || core.Task.Phase == assistantwire.CoreTaskPhaseDone {
			t.Fatalf("old write is not visible in task detail: %+v (%v)", core.Task, err)
		}
		if w := e.must(http.MethodGet, "/api/v1/tasks/revision", ""); w.Header().Get(revisionHeader) == revision {
			t.Fatal("old write did not invalidate the task revision")
		}
		if w := e.do(http.MethodGet, "/api/v1/tasks/missing", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"task_not_found"`) {
			t.Fatalf("missing task: %d %s", w.Code, w.Body)
		}
	})
}

func TestCoreTaskReadsUseTheStoredDetailAndLifecycle(t *testing.T) {
	dbase := todoTestDB(t)
	e := newTodoEnv(t, dbase)
	enableCoreTaskReads(t, e.s)
	ctx := t.Context()
	prerequisite := e.create("Prepare samples")
	task := e.create("Review samples")
	now := time.Now().UTC().Truncate(time.Microsecond)
	link := db.TaskLinkRow{
		ID: "link-samples", TaskID: task.ID, Kind: "kb_project", ExternalRef: "samples", CreatedAt: now, UpdatedAt: now,
		TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), Label: "Samples"},
	}
	if _, err := dbase.TaskLinks().CreateLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	gate, err := e.s.AddTodoBlocker(ctx, task.ID, todoBlockerKindTodoDone, prerequisite.ID, "{}")
	if err != nil || gate == nil {
		t.Fatalf("add gate: %v, %v", gate, err)
	}
	brief, err := e.s.putTaskBrief(ctx, briefRecord{Goal: task.Title, StartedBy: briefByOwner, DoneWhen: []string{"Record the results"}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbase.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: "choice-samples", TodoID: task.ID, Question: "Which sample?", Choice: "First", Source: "manual", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.persistTodoContextHandoff(ctx, TodoContextHandoff{
		ID: "handoff-samples", OperationID: "op-samples", TodoID: task.ID, Summary: "Continue the checks", DeliveryStatus: handoffDeliveryRejected,
	}); err != nil {
		t.Fatal(err)
	}
	oldPath := "/api/v1/todos/" + task.ID
	e.must(http.MethodPut, oldPath+"/external-run", externalRunBody("workflow", "sample-run", assistantwire.TodoExternalRunStatusRunning, now))
	e.must(http.MethodPut, oldPath+"/external-run", externalRunBody("workflow", "sample-run", assistantwire.TodoExternalRunStatusDone, now.Add(time.Second)))
	newPath := "/api/v1/tasks/" + task.ID
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Task.Brief == nil || detail.Task.Brief.ID != brief.ID || len(detail.Criteria) != 1 || detail.Criteria[0].Criterion != "Record the results" {
		t.Fatalf("brief or criteria: %+v, %+v", detail.Task.Brief, detail.Criteria)
	}
	if len(detail.Decisions) != 1 || detail.Decisions[0].ID != "choice-samples" || len(detail.Rounds) == 0 {
		t.Fatalf("decision or round history: %+v, %+v", detail.Decisions, detail.Rounds)
	}
	if len(detail.Links) != 1 || detail.Links[0].Role != assistantwire.TaskLinkRoleReference || len(detail.Gates) != 1 || detail.Gates[0].ID != assistantwire.TodoBlockerID(gate.ID) ||
		len(detail.Handoffs) != 1 || detail.Handoffs[0].ID != "handoff-samples" {
		t.Fatalf("attached records: %+v, %+v, %+v", detail.Links, detail.Gates, detail.Handoffs)
	}
	if detail.Task.ExternalRun == nil || detail.Task.ExternalRun.RunID != "sample-run" || detail.Task.ExternalRun.Status != assistantwire.TaskExternalRunStatusDone {
		t.Fatalf("external run: %+v", detail.Task.ExternalRun)
	}
	var history assistantwire.TaskTimeline
	if err := json.Unmarshal(e.must(http.MethodGet, newPath+"/timeline", "").Body.Bytes(), &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Events) != 2 || history.Events[0].Kind != assistantwire.TaskEventCreated || history.Events[0].CauseRef != nil ||
		history.Events[1].Kind != assistantwire.TaskEventDelivered || history.Events[1].CauseRef == nil ||
		*history.Events[1].CauseRef != (assistantwire.TaskCauseRef{Kind: assistantwire.TaskCauseExternalRun, ID: "workflow/sample-run"}) {
		t.Fatalf("unexpected lifecycle: %+v", history.Events)
	}
}

func TestCoreTaskReadsGateWaitsWithLegacyViewDisabled(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	prerequisite := e.create("Prepare the samples")
	subject := e.create("Review the samples")
	gate, err := e.s.AddTodoBlocker(t.Context(), subject.ID, todoBlockerKindTodoDone, prerequisite.ID, "{}")
	if err != nil || gate == nil {
		t.Fatalf("add gate: %v, %v", gate, err)
	}
	setTodosV2Enabled(t, e.s, false)
	legacyPath := "/api/v1/todos/" + subject.ID
	before := e.must(http.MethodGet, legacyPath, "")
	legacyList := e.must(http.MethodGet, "/api/v1/todos", "")
	var legacy struct{ Todo listedTodo }
	if err := json.Unmarshal(before.Body.Bytes(), &legacy); err != nil || legacy.Todo.View == nil ||
		legacy.Todo.Wait != nil || legacy.Todo.View.Phase != assistantwire.TodoPhaseTodo {
		t.Fatalf("expected the legacy idle view: %s (%v)", before.Body, err)
	}

	enableCoreTaskReads(t, e.s)
	first := e.must(http.MethodGet, "/api/v1/tasks", "")
	var list assistantwire.TaskList
	if err := json.Unmarshal(first.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	id := assistantwire.TaskID(subject.ID)
	i := slices.IndexFunc(list.Tasks, func(task assistantwire.TaskSummary) bool { return task.ID == id })
	if i < 0 || list.Tasks[i].Phase != assistantwire.CoreTaskPhaseWaiting || list.Tasks[i].Wait == nil ||
		list.Tasks[i].Wait.Kind != assistantwire.TaskWaitKindDependency {
		t.Fatalf("Core list dropped the gate wait: %s", first.Body)
	}
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+subject.ID, "").Body.Bytes(), &detail); err != nil ||
		detail.Task.Phase != assistantwire.CoreTaskPhaseWaiting || detail.Task.Wait == nil ||
		detail.Task.Wait.Kind != assistantwire.TaskWaitKindDependency || len(detail.Gates) != 1 ||
		detail.Gates[0].ID != assistantwire.TodoBlockerID(gate.ID) {
		t.Fatalf("Core detail dropped the gate wait: %+v (%v)", detail, err)
	}
	after := e.must(http.MethodGet, legacyPath, "")
	if !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
		t.Fatal("the legacy detail acquired a Core-only wait")
	}
	if after := e.must(http.MethodGet, "/api/v1/todos", ""); !bytes.Equal(legacyList.Body.Bytes(), after.Body.Bytes()) ||
		legacyList.Header().Get("ETag") != after.Header().Get("ETag") {
		t.Fatal("the Core-only gate changed the legacy list or its ETag")
	}
	tag := first.Header().Get(assistantwire.TaskRevisionHeader)
	if got := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get(assistantwire.TaskRevisionHeader); tag == "" || got != tag {
		t.Fatalf("gate wait revision = %q, want %q", got, tag)
	}
}

func TestCoreTaskReadsTimelineKeepsEventsWithoutUsableCauses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		run    assistantwire.TodoExternalRunID
	}{
		{name: "missing source", run: "run-1"},
		{name: "blank run ID", source: "workflow", run: " \t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := manyTodos(1)
			t.Cleanup(s.todoViewsStop)
			enableCoreTaskReads(t, s)
			const id = "todo_bench000000"
			s.tbriefs.mu.Lock()
			link := s.tbriefs.links[id]
			link.Continues = " \t "
			s.tbriefs.links[id] = link
			s.tbriefs.mu.Unlock()
			s.todos.mu.Lock()
			task := s.todos.todos[id]
			task.ExternalRun = &assistantwire.TodoExternalRun{
				Source: tc.source, RunID: tc.run, Status: assistantwire.TodoExternalRunStatusDone,
				UpdatedAt: task.CreatedAt.Add(time.Minute),
			}
			s.todos.mu.Unlock()

			w := serve(s, http.MethodGet, "/api/v1/tasks/"+id+"/timeline", "")
			var timeline assistantwire.TaskTimeline
			if err := json.Unmarshal(w.Body.Bytes(), &timeline); w.Code != http.StatusOK || err != nil {
				t.Fatalf("timeline: %d %s (%v)", w.Code, w.Body, err)
			}
			var kinds []assistantwire.TaskEventKind
			for _, event := range timeline.Events {
				kinds = append(kinds, event.Kind)
				if event.CauseRef != nil {
					t.Errorf("%s emitted an invalid cause: %+v", event.Kind, event.CauseRef)
				}
			}
			if !slices.Contains(kinds, assistantwire.TaskEventCreated) || !slices.Contains(kinds, assistantwire.TaskEventDelivered) {
				t.Fatalf("timeline lost lifecycle facts: %v", kinds)
			}
		})
	}
}

func TestCoreTaskReadsOpenOlderClosedTasksWithoutAListRead(t *testing.T) {
	s := manyTodos(60)
	t.Cleanup(s.todoViewsStop)
	enableCoreTaskReads(t, s)
	const id = "todo_bench000000"
	resp := serve(s, http.MethodGet, "/api/v1/tasks/"+id, "")
	var detail taskDetails
	if err := json.Unmarshal(resp.Body.Bytes(), &detail); resp.Code != http.StatusOK || err != nil ||
		detail.Task.ID != id || detail.Task.Phase != assistantwire.CoreTaskPhaseDone || detail.Task.Brief == nil {
		t.Fatalf("cold detail: %d %+v (%v)", resp.Code, detail.Task, err)
	}
	for _, path := range []string{"/api/v1/tasks", "/api/v1/todos?closed_limit=50"} {
		resp := serve(s, http.MethodGet, path, "")
		var page struct {
			Tasks, Todos []struct{ ID assistantwire.TaskID }
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); resp.Code != http.StatusOK || err != nil {
			t.Fatalf("bounded list %s: %d, %v", path, resp.Code, err)
		}
		for _, item := range slices.Concat(page.Tasks, page.Todos) {
			if item.ID == id {
				t.Fatalf("old task appeared in the bounded list %s", path)
			}
		}
	}
}

func TestCoreTaskReadsScopeBeforeCountsAndPreserveImages(t *testing.T) {
	e := newTodoEnv(t, nil)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:2]...)
	ctx := t.Context()
	visible, err := e.s.createTaskTodo(ctx, "Visible task", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := e.s.createTaskTodo(ctx, "Private task", "", "h0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) *httptest.ResponseRecorder {
		return e.doAs(roleExtension, http.MethodGet, path, "")
	}
	head := read("/api/v1/tasks?limit=1")
	var list assistantwire.TaskList
	if err := json.Unmarshal(head.Body.Bytes(), &list); head.Code != http.StatusOK || err != nil || len(list.Tasks) != 1 ||
		list.Tasks[0].ID.String() != visible.ID || list.Counts.Open != 1 || list.NextCursor != "" || head.Header().Get(assistantwire.TaskRevisionHeader) != "" {
		t.Fatalf("scoped list = %d %+v (%v), headers %v", head.Code, list, err, head.Header())
	}
	for _, suffix := range []string{"", "/timeline"} {
		missing := read("/api/v1/tasks/missing" + suffix)
		refused := read("/api/v1/tasks/" + hidden.ID + suffix)
		if refused.Code != http.StatusNotFound || missing.Code != refused.Code || !bytes.Equal(missing.Body.Bytes(), refused.Body.Bytes()) {
			t.Fatalf("hidden task can be distinguished from missing: %d %s vs %d %s", refused.Code, refused.Body, missing.Code, missing.Body)
		}
		if w := read("/api/v1/tasks/" + visible.ID + suffix); w.Code != http.StatusOK {
			t.Fatalf("visible task %s: %d %s", suffix, w.Code, w.Body)
		}
	}
	e.must(http.MethodPatch, "/api/v1/todos/"+hidden.ID, `{"title":"Private edit"}`)
	if got := read("/api/v1/tasks?limit=1"); got.Header().Get("ETag") != head.Header().Get("ETag") {
		t.Fatal("a private task changed the scoped validator")
	}

	const imageID = "d0000000-0000-4000-8000-000000000001"
	withImage := postTodoImages(t, e, "", "", map[string]any{
		"title": "Diagram", "images": []any{todoImageInput(imageID, "image/png", pngData(t, 2, 3))},
	})
	if withImage.Code != http.StatusOK {
		t.Fatalf("create image fixture: %d %s", withImage.Code, withImage.Body)
	}
	task := decodeTodoWithImages(t, withImage.Body.Bytes())
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+task.ID, "").Body.Bytes(), &detail); err != nil ||
		len(detail.Task.Images) != 1 || !strings.Contains(detail.Task.Images[0].URL, "/api/v1/tasks/") {
		t.Fatalf("missing Core image link: %+v (%v)", detail.Task.Images, err)
	}
	for _, role := range []string{"", "answer"} {
		old := e.doAs(role, http.MethodGet, "/api/v1/todos/"+task.ID+"/images/"+imageID, "")
		new := e.doAs(role, http.MethodGet, detail.Task.Images[0].URL, "")
		if old.Code != http.StatusOK || new.Code != old.Code || !bytes.Equal(new.Body.Bytes(), old.Body.Bytes()) {
			t.Fatalf("%q image differs: %d vs %d", role, new.Code, old.Code)
		}
		for _, name := range []string{"Content-Type", "X-Content-Type-Options", "Cache-Control"} {
			if !slices.Equal(new.Header().Values(name), old.Header().Values(name)) {
				t.Fatalf("%q image header %s differs: %v vs %v", role, name, new.Header(), old.Header())
			}
		}
	}
	if w := read(detail.Task.Images[0].URL); w.Code != http.StatusForbidden {
		t.Fatalf("extension image: %d %s", w.Code, w.Body)
	}
}

func TestCoreTaskReadsRetryIncompleteExtensionLists(t *testing.T) {
	e := newTodoEnv(t, nil)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:1]...)
	if _, err := e.s.createTaskTodo(t.Context(), "Visible task", "", "conv1", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.createTaskTodo(t.Context(), "Awaiting visibility", "", "pending-origin", "", ""); err != nil {
		t.Fatal(err)
	}
	legacy := e.doAs(roleExtension, http.MethodGet, "/api/v1/todos", "")
	var oldList todosList
	if err := json.Unmarshal(legacy.Body.Bytes(), &oldList); legacy.Code != http.StatusOK || err != nil ||
		!oldList.Partial || len(oldList.Todos) != 1 {
		t.Fatalf("legacy extension partial list: %d %s (%v)", legacy.Code, legacy.Body, err)
	}
	w := e.doAs(roleExtension, http.MethodGet, "/api/v1/tasks?limit=1", "")
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "30" ||
		!strings.Contains(w.Body.String(), `"code":"todo_not_told_yet"`) || w.Header().Get("ETag") != "" ||
		w.Header().Get(assistantwire.TaskRevisionHeader) != "" {
		t.Fatalf("incomplete Core list: %d %s %v", w.Code, w.Body, w.Header())
	}
}
