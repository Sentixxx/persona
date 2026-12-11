package db_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore/linkstest"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func agentProjectionDB(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	linkstest.PrepareAgentReads(t, d)
	return d
}

func TestTodoAgentProjectionContract(t *testing.T) {
	d := agentProjectionDB(t)
	want := linkstest.ExpectedAgentReads(t, d)
	current, err := d.ListAllTodoAgents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(current)
	if !bytes.Equal(a, b) {
		t.Fatalf("projection contract\nwant: %s\ngot:  %s", a, b)
	}
	// Fresh writes exercise every lifecycle in the fixture without populating the old table.
	var legacyRows int
	if err := d.Transaction(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM todo_agents`).Scan(&legacyRows)
	}); err != nil || legacyRows != 0 {
		t.Fatalf("binding writes reached the retired table: %d, %v", legacyRows, err)
	}
	snapshot, err := d.TaskLinks().NodeTodoMemberships(t.Context(), "server", "current-handle", linkstest.AgentReadTask)
	if err != nil {
		t.Fatal(err)
	}
	byTask, err := d.TaskLinks().TodoMemberships(t.Context(), linkstest.AgentReadTask)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(snapshot[linkstest.AgentReadTask])
	y, _ := json.Marshal(byTask[linkstest.AgentReadTask])
	if !bytes.Equal(x, y) {
		t.Fatalf("cache snapshot ports diverged: %s / %s", x, y)
	}
}

func TestTodoAgentProjectionIgnoresRetiredTable(t *testing.T) {
	d := agentProjectionDB(t)
	want := linkstest.ExpectedAgentReads(t, d)
	// Unmigrated rows cannot create a member, compete with an owner, or revive a tombstone.
	if err := d.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,source,title)
 VALUES ('todo_agent_read_other','server','durable-read','2020-01-02','manual','Competing owner'),
  ($1,'legacy-computer','legacy-only','2020-01-02','space','Unmigrated row'),
  ($1,'server','dismissed','2020-01-02','manual','Stale active title')`, linkstest.AgentReadTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := d.ListAllTodoAgents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		t.Fatalf("retired table influenced projection: %s / %s", a, b)
	}
}

func TestProjectReadersUseGovernedRuntimeIdentityAndHistory(t *testing.T) {
	d := agentProjectionDB(t)
	ctx := t.Context()
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO todo_supervision (todo_id,supervisor) VALUES ($1,'server/supervisor')`, linkstest.AgentReadTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	active, retired := [2]string{"server", "current-handle"}, [2]string{"server", "retired-handle"}
	found, err := d.ProjectSessionTodos(ctx, map[[2]string][]string{active: {"other-machine", "server"}, retired: {"server"}})
	if err != nil || len(found) != 1 || found[active] != linkstest.AgentReadTask {
		t.Fatalf("project filing did not isolate the active runtime identity: %v, %v", found, err)
	}
	historicalKey := sessiontree.NodeKey{MachineID: retired[0], SessionID: retired[1]}
	supervisors, err := d.Projects().ProjectWorkerSupervisors(ctx, []sessiontree.NodeKey{historicalKey})
	if err != nil || len(supervisors) != 1 || supervisors[historicalKey] != "server/supervisor" {
		t.Fatalf("historical runtime identity lost its supervisor: %v, %v", supervisors, err)
	}
	page, err := d.Projects().KnownProjectSessions(ctx, [2]string{"server", "released"}, 1)
	if err != nil || len(page) != 1 || page[0].SessionID != retired[1] || page[0].Cwd != "/work" || page[0].Title != "Agent retired-handle" {
		t.Fatalf("observed history lost its keyset order or display: %+v, %v", page, err)
	}
}

func TestTodoAgentProjectionGenericEditRetainsDisplayHistory(t *testing.T) {
	d := agentProjectionDB(t)
	st := d.TaskLinks()
	link, err := st.Lookup(t.Context(), linkstest.AgentReadTask, "session_tree_node", "server/durable-read")
	if err != nil {
		t.Fatal(err)
	}
	_, rows, err := st.WithTodoAgents(t.Context(), linkstest.AgentReadTask, func(tx db.TaskLinkStore) (db.TaskLinkRow, error) {
		return tx.UpdateLink(t.Context(), link.TaskID, link.ID, db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), Label: "Owner title",
			MetaJSON: json.RawMessage(`{"agent_snapshot":{"cwd":"spoof","agent":"spoof"},"agent_history":[],"annotation":true}`)}, time.Now().UTC())
	})
	if err != nil {
		t.Fatal(err)
	}
	current, historical := false, false
	for _, a := range rows {
		if a.SessionID == "current-handle" {
			current = true
			if a.Title != "Owner title" || a.Cwd != "/work" || a.Agent != "codex" || a.Source != "spawned" || a.Via != "server/parent" {
				t.Fatalf("generic edit corrupted snapshot: %+v", a)
			}
		}
		if a.SessionID == "retired-handle" {
			historical = true
			if a.ReleasedAt == nil || a.Via != "server/parent" {
				t.Fatalf("generic edit corrupted history: %+v", a)
			}
		}
	}
	if !current || !historical {
		t.Fatal("generic write snapshot lost current or retired runtime identity")
	}
	projected, err := d.ListAllTodoAgents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(rows)
	b, _ := json.Marshal(projected)
	if !bytes.Equal(a, b) {
		t.Fatalf("generic write result differs from a fresh read: %s / %s", a, b)
	}
}

// Legacy space operations delete only their unkept fanout. Governed history is
// retained, but its list projection must match those exact legacy removals.
func TestTodoAgentProjectionSpaceRemovalParity(t *testing.T) {
	for _, mode := range []string{"transfer", "unlink", "void", "historical_alias"} {
		t.Run(mode, func(t *testing.T) {
			d := agentProjectionDB(t)
			ctx := t.Context()
			at := time.Now().UTC().Truncate(time.Microsecond)
			const task = linkstest.AgentReadTask
			const other = "todo_agent_read_other"
			if _, err := d.LinkTodoSpace(ctx, other, "server", "occupied", at, db.KeptLinks{}); err != nil {
				t.Fatal(err)
			}
			for _, sid := range []string{"kept", "removed", "released"} {
				if _, err := d.LinkTodoAgentWithSource(ctx, task, "server", sid, sid, "/work", "codex", "", "space", "server/work", at); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.ReleaseTodoAgent(ctx, task, "server", "released", at.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if mode == "historical_alias" {
				// durable-read is a historical space projection; its current runtime alias
				// remains manual and must keep its lifecycle when the old space is removed.
				if _, err := d.LinkTodoAgentWithSource(ctx, task, "server", "durable-read", "Old alias", "/work", "codex", "", "space", "server/work", at); err != nil {
					t.Fatal(err)
				}
				if _, err := d.LinkTodoAgentWithSource(ctx, task, "server", "later-resume-handle", "Current alias", "/work", "codex", "", "manual", "", at.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			keep := db.KeptLinks{Sessions: []string{"kept", "released"}, At: at.Add(2 * time.Second)}
			var err error
			switch mode {
			case "transfer":
				_, err = d.LinkTodoSpace(ctx, other, "server", "work", at.Add(2*time.Second), keep)
			case "void":
				var voided bool
				voided, err = d.RenameTodoSpace(ctx, "server", "work", "occupied", keep)
				if err == nil && !voided {
					t.Fatal("rename did not void the old space")
				}
			default:
				err = d.UnlinkTodoSpace(ctx, task, "server", "work", keep)
			}
			if err != nil {
				t.Fatal(err)
			}
			bySession := func() map[string]db.TodoAgentRow {
				t.Helper()
				projected, err := d.ListAllTodoAgents(ctx)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]db.TodoAgentRow{}
				for _, a := range projected {
					got[a.SessionID] = a
				}
				return got
			}
			got := bySession()
			for _, sid := range []string{"removed", "fanout"} {
				if _, ok := got[sid]; ok {
					t.Fatalf("%s: removed session %s is still visible", mode, sid)
				}
			}
			for _, sid := range []string{"kept", "released"} {
				a := got[sid]
				if a.Source != "manual" || a.Via != "" || a.DismissedAt == nil || a.ReleasedAt == nil || !a.DismissedAt.Equal(keep.At) {
					t.Fatalf("%s: kept session %s lost detached history: %+v", mode, sid, a)
				}
			}
			if !got["released"].ReleasedAt.Equal(at.Add(time.Second)) {
				t.Fatal("workspace edit reset an existing release time")
			}
			link, err := d.TaskLinks().Lookup(ctx, task, "session_tree_node", "server/removed")
			if err != nil {
				t.Fatal(err)
			}
			var meta struct {
				Snapshot db.TodoAgentSnapshot `json:"agent_snapshot"`
			}
			if err := json.Unmarshal(link.MetaJSON, &meta); err != nil || !meta.Snapshot.ProjectionRemoved || meta.Snapshot.Cwd != "/work" || meta.Snapshot.Source != "space" || meta.Snapshot.ReleasedAt == nil {
				t.Fatalf("removed row history was lost: %s %v", link.MetaJSON, err)
			}
			if mode == "historical_alias" {
				link, err := d.TaskLinks().Lookup(ctx, task, "session_tree_node", "server/durable-read")
				if err != nil {
					t.Fatal(err)
				}
				var meta struct {
					History  []db.TodoAgentSnapshot `json:"agent_history"`
					Session  string                 `json:"agent_session_id"`
					Released *time.Time             `json:"released_at"`
				}
				if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, a := range meta.History {
					if a.SessionID == "durable-read" {
						found = a.ProjectionRemoved && a.Cwd == "/work"
					}
				}
				if !found || meta.Session != "later-resume-handle" || meta.Released != nil || link.State != "confirmed" {
					t.Fatalf("historical omission changed current binding: %s", link.MetaJSON)
				}
				// A later update of another historical alias must preserve the omission bit.
				node, err := d.SessionTreeGet(ctx, "server", "durable-read")
				if err != nil || node == nil {
					t.Fatalf("node: %+v %v", node, err)
				}
				nextHandle := "next-handle"
				if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "server", Session: "durable-read", ResumeHandle: &nextHandle}, node.UpdatedAt); err != nil {
					t.Fatal(err)
				}
				if _, err := d.LinkTodoAgentWithSource(ctx, task, "server", nextHandle, "Next alias", "/work", "codex", "", "manual", "", at.Add(3*time.Second)); err != nil {
					t.Fatal(err)
				}
				got := bySession()
				if _, exists := got["durable-read"]; exists || got[nextHandle].ReleasedAt != nil || got[nextHandle].SessionID == "" {
					t.Fatalf("alias handoff lost the history omission or active membership: %+v", got)
				}
			}
			// Explicit binding recreates the row and clears its old omission marker.
			if _, err := d.LinkTodoAgentWithSource(ctx, task, "server", "removed", "Restored", "/work", "codex", "", "manual", "", at.Add(4*time.Second)); err != nil {
				t.Fatal(err)
			}
			if a := bySession()["removed"]; a.Title != "Restored" || a.ReleasedAt != nil || a.DismissedAt != nil {
				t.Fatalf("explicit rebind did not restore member: %+v", a)
			}
		})
	}
}

// Retired bindings on a shared node stay historical through every scoped read.
func TestTodoAgentProjectionGlobalAndScopedParity(t *testing.T) {
	d := agentProjectionDB(t)
	ctx := t.Context()
	const other = "todo_agent_read_other"
	if err := d.LinkTodoReviewer(ctx, other, "server", "durable-read", "Other review", "/review", "codex", "round-2", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	global, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := func(id string) []db.TodoAgentRow {
		out := []db.TodoAgentRow{}
		for _, a := range global {
			if a.TodoID == id {
				out = append(out, a)
			}
		}
		return out
	}
	check := func(name string, rows []db.TodoAgentRow, id string) {
		t.Helper()
		a, _ := json.Marshal(want(id))
		b, _ := json.Marshal(rows)
		if !bytes.Equal(a, b) {
			t.Fatalf("%s differs from global projection: %s / %s", name, a, b)
		}
	}
	for _, id := range []string{other, linkstest.AgentReadTask} {
		scoped, err := d.TaskLinks().TodoMemberships(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(scoped) != 1 {
			t.Fatalf("scope leaked other tasks: %+v", scoped)
		}
		check("TodoMemberships", scoped[id], id)
	}
	_, rows, err := d.TaskLinks().WithTodoAgents(ctx, other, func(st db.TaskLinkStore) (db.TaskLinkRow, error) {
		return st.CreateLink(ctx, db.TaskLinkRow{ID: "scope-context", TaskID: other, Kind: "artifact", ExternalRef: "context", State: "confirmed", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference()}})
	})
	if err != nil {
		t.Fatal(err)
	}
	check("WithTodoAgents unrelated edit", rows, other)
	for _, a := range rows {
		if a.ReleasedAt == nil {
			t.Fatalf("scoped refresh activated another task's node: %+v", a)
		}
	}
	node, err := d.TaskLinks().NodeTodoMemberships(ctx, "server", "durable-read", other)
	if err != nil {
		t.Fatal(err)
	}
	for id, rows := range node {
		check("NodeTodoMemberships", rows, id)
	}
}

func TestTodoAgentProjectionMalformedMetadataIsolated(t *testing.T) {
	d := agentProjectionDB(t)
	ctx := t.Context()
	beforeRows, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE task_links SET meta_json=meta_json||'{"agent_history":"old annotation"}'::jsonb
 WHERE task_id=$1 AND kind='session_tree_node' AND external_ref='server/active'`, linkstest.AgentReadTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := db.TodoAgentProjectionMalformedLinks()
	rows, err := d.ListAllTodoAgents(ctx)
	if err != nil || len(rows) != len(beforeRows) || db.TodoAgentProjectionMalformedLinks() != before+1 {
		t.Fatalf("display corruption removed execution membership: rows=%+v err=%v degraded=%d", rows, err, db.TodoAgentProjectionMalformedLinks()-before)
	}
	a, _ := json.Marshal(beforeRows)
	b, _ := json.Marshal(rows)
	if !bytes.Equal(a, b) {
		t.Fatalf("malformed optional history changed current execution: %s / %s", a, b)
	}
	scoped, err := d.TaskLinks().TodoMemberships(ctx, linkstest.AgentReadTask)
	if err != nil || len(scoped[linkstest.AgentReadTask]) != len(rows) {
		t.Fatalf("malformed metadata failed scoped load: %+v %v", scoped, err)
	}
	if err := d.TaskLinks().TodoAgentAutomaticGuard(ctx, linkstest.AgentReadTask, "", ""); err != nil {
		t.Fatalf("optional display was quarantined: %v", err)
	}

}

func TestTodoAgentProjectionExecutionQuarantineBlocksSends(t *testing.T) {
	d := agentProjectionDB(t)
	ctx := t.Context()
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE task_links SET meta_json=meta_json||'{"agent_session_id":42}'::jsonb WHERE task_id=$1 AND external_ref='server/active'`, linkstest.AgentReadTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if a.SessionID == "active" {
			t.Fatal("quarantined identity appeared in the projection")
		}
	}
	if err := d.TaskLinks().TodoAgentAutomaticGuard(ctx, linkstest.AgentReadTask, "", ""); !errors.Is(err, db.ErrTodoAgentIdentityQuarantined) {
		t.Fatalf("task send escaped quarantine: %v", err)
	}
	if err := d.TaskLinks().TodoAgentAutomaticGuard(ctx, "", "server", "active"); !errors.Is(err, db.ErrTodoAgentIdentityQuarantined) {
		t.Fatalf("due session wake escaped quarantine: %v", err)
	}
	if err := d.TaskLinks().TodoAgentAutomaticGuard(ctx, "todo_agent_read_other", "", ""); err != nil {
		t.Fatalf("unrelated identifiable task was blocked: %v", err)
	}
}
