package linkstest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeAliasSession is live only through the persistent node's runtime handle.
func NodeAliasSession() proto.Session {
	s := proto.Session{MachineID: "server", SessionID: "h", Title: "Live work", Cwd: "/work", Agent: "codex", Status: proto.StatusBlocked}
	s.SetAliases([]string{"d"})
	return s
}

// PrepareNodeAliasBindings seeds the committed tasks before manager startup.
func PrepareNodeAliasBindings(t *testing.T, d *db.DB) {
	t.Helper()
	ctx := t.Context()
	modes := []string{"tree_unlink", "tree_rebind", "manual_rebind", "manual_same_task", "history_cannot_steal"}
	at := time.Now().UTC()
	for i, mode := range modes {
		for j, suffix := range []string{"A", "B"} {
			id := mode + suffix
			// The tool preserves input order for equal sort keys; give contract tasks
			// distinct database-precision times instead of depending on map iteration.
			created := at.Add(time.Duration(i*2+j) * time.Microsecond)
			if err := d.CreateTodo(ctx, db.TodoRow{ID: id, Title: id, Origin: "origin", CreatedAt: created, UpdatedAt: created}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A valid old reference annotation under a newly managed key must not make
	// startup loading fail. This fixture deliberately bypasses current writers.
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO task_links (id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at)
  VALUES ('old-reference-annotation','history_cannot_stealA','session_tree_node','server/old-annotation','reference','confirmed','manual','{"agent_history":"annotation"}',$1,$1)`, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	node, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "server", SessionID: "d", Title: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "h"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "server", Session: "d", ResumeHandle: &handle}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
}

// NodeAliasBindings exercises tree unlink/rebind and ordinary alias handoffs
// through their HTTP endpoints, then sends a task-card message through routing.
func NodeAliasBindings(t *testing.T, d *db.DB, handler http.Handler, ready func(), indexed func(string, string) string, route func(string) error, sent func() int) {
	modes := []string{"tree_unlink", "tree_rebind", "manual_rebind", "manual_same_task"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			a, b := mode+"A", mode+"B"
			request := func(method, path, body string, before func()) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
				w := httptest.NewRecorder()
				var response http.ResponseWriter = w
				if before != nil {
					response = responseProbe{ResponseRecorder: w, before: before}
				}
				handler.ServeHTTP(response, r)
				if w.Code != http.StatusOK {
					t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
				}
				return w
			}
			cachedActive := func(id, session string) bool {
				t.Helper()
				out := Decode[struct {
					Todo struct {
						Agents []db.TodoAgentRow `json:"agents"`
					} `json:"todo"`
				}](t, request(http.MethodGet, "/api/v1/todos/"+id, "", nil))
				for _, agent := range out.Todo.Agents {
					if agent.MachineID == "server" && agent.SessionID == session && agent.ReleasedAt == nil && agent.DismissedAt == nil {
						return true
					}
				}
				return false
			}
			request(http.MethodPut, "/api/v1/todos/"+a+"/agents/server/h", "", nil)
			link, err := d.TaskLinks().Lookup(t.Context(), a, "session_tree_node", "server/d")
			if err != nil {
				t.Fatal(err)
			}
			var meta struct {
				Session string `json:"agent_session_id"`
			}
			if err := json.Unmarshal(link.MetaJSON, &meta); err != nil || meta.Session != "h" || !cachedActive(a, "h") || indexed("server", "h") != a {
				t.Fatalf("fixture did not bind the runtime alias: link=%+v cache=%v index=%q err=%v", link, cachedActive(a, "h"), indexed("server", "h"), err)
			}
			if err := route(a); err != nil {
				t.Fatalf("live alias could not receive a task-card message: %v", err)
			}
			target := b
			if mode == "tree_unlink" {
				target = ""
			}
			if mode == "manual_same_task" {
				target = a
			}
			check := func() {
				t.Helper()
				if cachedActive(a, "h") || indexed("server", "h") != "" {
					t.Error("retired runtime alias remains in the routing cache")
				}
				if target != "" && (!cachedActive(target, "d") || indexed("server", "d") != target) {
					t.Error("current durable binding is missing from the routing cache")
				}
				rows, err := d.ListAllTodoAgents(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				retired := false
				for _, row := range rows {
					if row.TodoID == a && row.SessionID == "h" {
						retired = row.ReleasedAt != nil
					}
				}
				if !retired {
					t.Fatal("runtime projection was not released in Postgres")
				}
			}
			if strings.HasPrefix(mode, "tree_") {
				body := fmt.Sprintf(`{"machine_id":"server","session_id":"d","todo_id":%q}`, target)
				request(http.MethodPut, "/api/v1/sessions/tree/config", body, check)
			} else {
				request(http.MethodPut, "/api/v1/todos/"+target+"/agents/server/d", "", check)
			}
			check()
			before := sent()
			err = route(a)
			if mode == "manual_same_task" {
				if err != nil || sent() != before+1 {
					t.Fatalf("current durable identity cannot route to its live handle: %v", err)
				}
			} else {
				if err == nil || sent() != before {
					t.Fatalf("removed alias received a task-card message: sends %d -> %d, err=%v", before, sent(), err)
				}
			}
		})
	}
	t.Run("history_cannot_steal", func(t *testing.T) {
		ready()
		const a, b = "history_cannot_stealA", "history_cannot_stealB"
		request := func(method, path, body string, before func()) {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
			w := httptest.NewRecorder()
			var out http.ResponseWriter = w
			if before != nil {
				out = responseProbe{ResponseRecorder: w, before: before}
			}
			handler.ServeHTTP(out, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
		}
		request(http.MethodPut, "/api/v1/todos/"+b+"/agents/server/h", "", nil)
		before := sent()
		if err := route(b); err != nil || sent() != before+1 {
			t.Fatalf("fixture's governed owner cannot reach its live Agent: %v", err)
		}
		// A historical delivery on the same node must stay out of routing
		// when an unrelated generic link refreshes the task's memberships.
		at := time.Now().UTC()
		if err := d.LinkTodoReviewer(t.Context(), a, "server", "d", "Review", "", "", "review", at); err != nil {
			t.Fatal(err)
		}
		check := func() {
			t.Helper()
			if indexed("server", "d") == a || indexed("server", "h") != b {
				t.Error("scoped edit installed a competing routing membership")
			}
		}
		request(http.MethodPost, "/api/v1/tasks/"+a+"/links", `{"kind":"artifact","external_ref":"unrelated-context","role":"reference"}`, check)
		before = sent()
		if err := route(a); err == nil || sent() != before {
			t.Fatalf("sendTaskInput reached another task's Agent: sends %d -> %d, err=%v", before, sent(), err)
		}
	})

}

// WriteRoutesRequireKernel preserves the HTTP feature gate matrix.
func WriteRoutesRequireKernel(t *testing.T, request func(string, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	for _, pattern := range assistantwire.TaskWriteRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "todo_example", "{ask}", "ask", "{did}", "dec_example", "{mid}", "computer", "{sid}", "session", "{gid}", "blk_example").Replace(path)
		w := request(method, path, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), assistantwire.CodeTaskContractsUnavailable) {
			t.Errorf("%s %s with Tasks Kernel off: %d %s", method, path, w.Code, w.Body)
		}
	}
}
