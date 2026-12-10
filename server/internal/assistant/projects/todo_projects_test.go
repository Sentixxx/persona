package projects_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// No sockets or background runtime are needed for these read-contract fixtures.
type projectHub struct{}

func (projectHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{KB: &assistant.KBSettings{}}, nil
}
func (projectHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return nil, errors.New("no test device")
}
func (projectHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (projectHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (projectHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (projectHub) Broadcast(context.Context, assistant.Broadcast) {}
func (projectHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (projectHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (projectHub) Tell(string, any) error                                   { return nil }

func todoRequest(t *testing.T, s *assistant.Service, method, path, body string) []byte {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 && w.Code != 201 {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func todoReadRows(t *testing.T, raw []byte) []json.RawMessage {
	t.Helper()
	var b struct {
		Todos []json.RawMessage `json:"todos"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return b.Todos
}

func createProjectTodo(t *testing.T, s *assistant.Service, body string) assistant.Todo {
	t.Helper()
	var reply struct {
		Todo assistant.Todo `json:"todo"`
	}
	if err := json.Unmarshal(todoRequest(t, s, "POST", "/api/v1/todos", body), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Todo.ID == "" || reply.Todo.CreatedAt.IsZero() || reply.Todo.UpdatedAt.IsZero() {
		t.Fatalf("invalid create reply: %+v", reply)
	}
	return reply.Todo
}

// Exercise the actual GET/tool readers and governed binding writer, with Projects
// absent from the build as well as enabled. No project-management route is needed.
func TestTodoEffectiveProjectAPIAndTool(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := d.Projects().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: projectHub{}, Store: func() assistant.Store { return d }})
	todo := createProjectTodo(t, s, `{"title":"Inherited project task"}`)
	parent := projects.ProjectNodeKey(p.NodeKey)
	_, err = s.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID, MachineID: "box", SessionID: "worker0001", Title: "Worker", TodoID: todo.ID, Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO}})
	if err != nil {
		t.Fatal(err)
	}
	all := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos", ""))
	filtered := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=work", ""))
	if len(all) != 1 || len(filtered) != 1 || !bytes.Equal(all[0], filtered[0]) {
		t.Fatalf("filter changed row bytes: all=%s filtered=%s", all, filtered)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(filtered[0], &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["effective_project_id"]) != `"work"` || fields["project"] != nil {
		t.Fatalf("stored project changed or inheritance absent: %s", filtered[0])
	}
	result := s.Tool(ctx, assistant.ToolCall{Name: "todo_list", Arguments: json.RawMessage(`{"project":"work"}`)})
	if result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, todo.ID) {
		t.Fatalf("todo_list did not inherit project: %+v", result)
	}
	if got := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=other", "")); len(got) != 0 {
		t.Fatalf("unmatched project leaked rows: %s", got)
	}
	// Releasing the governed binding removes inheritance without rewriting the attachment.
	empty := ""
	if _, err := d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "box", SessionID: "worker0001", TodoID: &empty}); err != nil {
		t.Fatal(err)
	}
	if got := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=work", "")); len(got) != 0 {
		t.Fatalf("released binding retained project: %s", got)
	}
}

// The baseline golden was captured from the pre-change reader. Normalize only
// generated IDs/timestamps, preserving serialized field order and every old field.
func TestTodoEffectiveProjectWireGolden(t *testing.T) {
	dir := t.TempDir()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&kb.Project{Slug: "contract", Name: "Contract", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: projectHub{}, KB: &knowledge.Options{Dir: dir}})
	todo := createProjectTodo(t, s, `{"title":"Project contract","notes":"Keep existing fields","priority":"high","due_at":"2099-01-02T12:00:00Z","project":"contract"}`)
	rows := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos", ""))
	if len(rows) != 1 {
		t.Fatalf("rows=%s", rows)
	}
	additive := []byte(`,"effective_project_id":"contract"`)
	t.Run("additive", func(t *testing.T) {
		if bytes.Count(rows[0], additive) != 1 {
			t.Fatalf("effective field absent: %s", rows[0])
		}
		filtered := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=contract", ""))
		if len(filtered) != 1 || !bytes.Equal(rows[0], filtered[0]) {
			t.Fatalf("project filter changed row: %s", filtered)
		}
		if got := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=other", "")); len(got) != 0 {
			t.Fatalf("unmatched project leaked rows: %s", got)
		}
		result := s.Tool(t.Context(), assistant.ToolCall{Name: "todo_list", Arguments: json.RawMessage(`{"project":"contract"}`)})
		if result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, todo.ID) {
			t.Fatalf("todo_list attachment filter: %+v", result)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		raw := bytes.ReplaceAll(rows[0], additive, nil)
		raw = bytes.ReplaceAll(raw, []byte(`,"due_group":"later"`), nil)
		got := strings.NewReplacer(todo.ID, "todo_contract", todo.CreatedAt.Format(time.RFC3339Nano), "2026-01-02T03:04:05Z", todo.UpdatedAt.Format(time.RFC3339Nano), "2026-01-02T03:04:05Z").Replace(string(raw)) + "\n"
		path := "testdata/todo_effective_project_legacy.golden"
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(path, []byte(got), 0600); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("existing todo wire changed:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestTodoProjectFailureKeepsAPIAndToolAvailable(t *testing.T) {
	dir := t.TempDir()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&kb.Project{Slug: "contract", Name: "Contract", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	store := governedProjectStore{MemStore: &platformtest.MemStore{}, failure: errors.New("binding read unavailable")}
	var logged atomic.Bool
	s := assistant.New(assistant.Options{Hub: projectHub{}, Store: func() assistant.Store { return store }, KB: &knowledge.Options{Dir: dir}, Logf: func(format string, _ ...any) {
		if strings.Contains(format, "using stored attachments") {
			logged.Store(true)
		}
	}})
	todo := createProjectTodo(t, s, `{"title":"Fallback","project":"contract"}`)
	before := projects.TodoProjectFallbacks()
	rows := todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?project=contract", ""))
	if len(rows) != 1 || !bytes.Contains(rows[0], []byte(`"effective_project_id":"contract"`)) {
		t.Fatalf("fallback GET=%s", rows)
	}
	for _, args := range []string{`{}`, `{"project":"contract"}`} {
		out := s.Tool(t.Context(), assistant.ToolCall{Name: "todo_list", Arguments: json.RawMessage(args)})
		if out.IsError || len(out.Content) == 0 || !strings.Contains(out.Content[0].Text, todo.ID) {
			t.Fatalf("fallback todo_list=%+v", out)
		}
	}
	if projects.TodoProjectFallbacks() <= before || !logged.Load() {
		t.Fatal("fallback was not counted and logged")
	}
}
