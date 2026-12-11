package linkstest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const AgentReadTask = "todo_agent_read_contract"

var agentReadAt = time.Date(2020, 1, 2, 3, 4, 5, 123456000, time.UTC)

// PrepareAgentReads exercises lifecycle, provenance, workspace fanout and a
// durable node with both a retired and a current runtime alias.
func PrepareAgentReads(t *testing.T, d *db.DB) {
	t.Helper()
	ctx := t.Context()
	at := agentReadAt
	for i, id := range []string{AgentReadTask, "todo_agent_read_other"} {
		created := at.Add(time.Duration(i) * time.Microsecond)
		if err := d.CreateTodo(ctx, db.TodoRow{ID: id, Title: id, Origin: "conv1", CreatedAt: created, UpdatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	bind := func(sid, source, via string, i int) {
		t.Helper()
		if _, err := d.LinkTodoAgentWithSource(ctx, AgentReadTask, "server", sid, "Agent "+sid, "/work", "codex", "", source, via, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	bind("z-tied", "manual", "", 10)
	bind("a-tied", "manual", "", 10)
	bind("active", "assistant_start", AgentReadTask, 1)
	if err := d.UpdateTodoAgentSnapshot(ctx, "server", "active", "Start failed", "launcher refused"); err != nil {
		t.Fatal(err)
	}
	bind("released", "worker", "server/leader", 2)
	if err := d.ReleaseTodoAgent(ctx, AgentReadTask, "server", "released", at.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	bind("dismissed", "manual", "", 4)
	l, err := d.TaskLinks().Lookup(ctx, AgentReadTask, "session_tree_node", "server/dismissed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.TaskLinks().RejectLink(ctx, AgentReadTask, l.ID, at.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoSpace(ctx, AgentReadTask, "server", "work", at, db.KeptLinks{}); err != nil {
		t.Fatal(err)
	}
	inserted, _, err := d.AutoLinkTodoAgent(ctx, AgentReadTask, "server", "fanout", "Space work", "/work", "claude", "", "space", "server/work", at.Add(6*time.Minute))
	if err != nil || !inserted {
		t.Fatalf("space fixture: inserted=%v err=%v", inserted, err)
	}
	n, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "server", SessionID: "durable-read", Title: "Node title"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "retired-handle"
	n, err = d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "server", Session: "durable-read", ResumeHandle: &handle}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	bind(handle, "spawned", "server/parent", 7)
	handle = "current-handle"
	n, err = d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "server", Session: "durable-read", ResumeHandle: &handle}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	bind(handle, "spawned", "server/parent", 8)
	handle = "later-resume-handle"
	if _, err = d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "server", Session: "durable-read", ResumeHandle: &handle}, n.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if err := d.LinkTodoReviewer(ctx, AgentReadTask, "server", "reviewer", "Review", "/review", "codex", "round-1", at.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

// ExpectedAgentReads describes the wire fixture independently of the projection.
func ExpectedAgentReads(t *testing.T, d *db.DB) []db.TodoAgentRow {
	t.Helper()
	row := func(sid, source, via string, minutes int) db.TodoAgentRow {
		return db.TodoAgentRow{TodoID: AgentReadTask, MachineID: "server", SessionID: sid, LinkedAt: agentReadAt.Add(time.Duration(minutes) * time.Minute),
			Title: "Agent " + sid, Cwd: "/work", Agent: "codex", Source: source, Via: via}
	}
	at := func(minutes int) *time.Time {
		stamp := agentReadAt.Add(time.Duration(minutes) * time.Minute)
		return &stamp
	}
	active := row("active", "assistant_start", AgentReadTask, 1)
	active.Title, active.StartError = "Start failed", "launcher refused"
	released := row("released", "worker", "server/leader", 2)
	released.ReleasedAt = at(3)
	dismissed := row("dismissed", "manual", "", 4)
	dismissed.ReleasedAt, dismissed.DismissedAt = at(5), at(5)
	fanout := row("fanout", "space", "server/work", 6)
	fanout.Title, fanout.Agent = "Space work", "claude"
	current := row("current-handle", "spawned", "server/parent", 8)
	retired := row("retired-handle", "spawned", "server/parent", 7)
	link, err := d.TaskLinks().Lookup(t.Context(), AgentReadTask, "session_tree_node", "server/durable-read")
	if err != nil {
		t.Fatal(err)
	}
	releasedAt := link.UpdatedAt.UTC()
	retired.ReleasedAt = &releasedAt
	reviewer := row("reviewer", "review", "round-1", 9)
	reviewer.Title, reviewer.Cwd, reviewer.ReleasedAt = "Review", "/review", at(9)
	return []db.TodoAgentRow{
		reviewer,
		row("z-tied", "manual", "", 10), row("a-tied", "manual", "", 10),
		active, released, dismissed, fanout, current, retired,
	}
}

// AgentReadContract compares HTTP, tools and hub reports against the expected
// cache values, including display fields, history and tied active timestamps.
func AgentReadContract(t *testing.T, d *db.DB, request func(string, string, string) *httptest.ResponseRecorder, tool func(string, map[string]any) (string, error), apply func(map[string][]db.TodoAgentRow), indexed func(string, string) string, report func() any) {
	t.Helper()
	// Whole-tool byte comparisons require distinct fixture sort keys. The
	// production tool's stable sort intentionally has no final ID tie-breaker.
	todos, err := d.ListTodos(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	times := make(map[int64]string, len(todos))
	for _, todo := range todos {
		key := todo.CreatedAt.UnixMicro()
		if prior, exists := times[key]; exists {
			t.Fatalf("contract fixtures have tied creation times: %s and %s", prior, todo.ID)
		}
		times[key] = todo.ID
	}
	want := ExpectedAgentReads(t, d)
	governed, err := d.ListAllTodoAgents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(want)
	after, _ := json.Marshal(governed)
	if !bytes.Equal(before, after) {
		t.Fatalf("DB projection contract\nwant: %s\ngot:  %s", before, after)
	}
	read := func() [][]byte {
		t.Helper()
		w := request(http.MethodGet, "/api/v1/todos", "")
		if w.Code != http.StatusOK {
			t.Fatalf("todos: %d %s", w.Code, w.Body)
		}
		var list struct {
			Todos []struct {
				ID     string          `json:"id"`
				Agents json.RawMessage `json:"agents"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var agents json.RawMessage
		for _, todo := range list.Todos {
			if todo.ID == AgentReadTask {
				agents = todo.Agents
			}
		}
		if len(agents) == 0 {
			t.Fatal("contract task missing")
		}
		get, err := tool("todo_get", map[string]any{"id": AgentReadTask})
		if err != nil {
			t.Fatal(err)
		}
		all, err := tool("todo_list", nil)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := json.Marshal(report())
		if err != nil {
			t.Fatal(err)
		}
		return [][]byte{agents, []byte(get), []byte(all), snapshot}
	}
	// First assert startup loaded the governed projection, before replacing it.
	startup := read()
	apply(linksstore.GroupTodoAgents(want))
	expected := read()
	apply(linksstore.GroupTodoAgents(governed))
	current := read()
	for i, name := range []string{"GET /api/v1/todos agents", "todo_get", "todo_list", "hub task report"} {
		if !bytes.Equal(expected[i], current[i]) || !bytes.Equal(startup[i], current[i]) {
			t.Fatalf("%s changed\nwant: %s\nlinks:  %s\nstartup: %s", name, expected[i], current[i], startup[i])
		}
	}
	for _, a := range governed {
		want := ""
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			want = a.TodoID
		}
		if got := indexed(a.MachineID, a.SessionID); got != want {
			t.Fatalf("routing %s/%s = %q, want %q", a.MachineID, a.SessionID, got, want)
		}
	}
	// Retired aliases cannot route, and a changed live handle does not silently
	// rewrite the public identity of the current generation.
	if indexed("server", "retired-handle") != "" || indexed("server", "current-handle") != AgentReadTask || indexed("server", "later-resume-handle") != "" {
		t.Fatal("runtime identity changed routing")
	}
}

// NoActiveAgents checks retained cache history and its routing index together.
func NoActiveAgents[A any](t *testing.T, agents []A, index map[[2]string]string, id string) bool {
	t.Helper()
	raw, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	var rows []db.TodoAgentRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if a.ReleasedAt == nil || a.DismissedAt == nil || index[[2]string{a.MachineID, a.SessionID}] == id {
			return false
		}
	}
	for _, owner := range index {
		if owner == id {
			return false
		}
	}
	return true
}
