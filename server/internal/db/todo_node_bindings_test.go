package db

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/proto"
)

// assertTodoNodeBindings compares the open governed links with the active
// public projection and checks that retired links leave no execution edges.
func assertTodoNodeBindings(t *testing.T, d *DB) {
	t.Helper()
	ctx := t.Context()
	rows, err := d.pool.Query(ctx, `SELECT l.task_id,`+todoAgentMachineSQL+`,`+todoAgentSessionSQL+`
 FROM task_links l WHERE l.kind='session_tree_node' AND l.role='delivery' AND l.state='confirmed'
 AND NULLIF(l.meta_json->>'released_at','') IS NULL AND NULLIF(l.meta_json->>'dismissed_at','') IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	open := map[[3]string]bool{}
	for rows.Next() {
		var key [3]string
		if err := rows.Scan(&key[0], &key[1], &key[2]); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if open[key] {
			rows.Close()
			t.Fatalf("duplicate open runtime membership: %v", key)
		}
		open[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	projected, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range projected {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		key := [3]string{a.TodoID, a.MachineID, a.SessionID}
		if !open[key] {
			t.Fatalf("projected member has no open governed delivery: %+v", a)
		}
		delete(open, key)
	}
	if len(open) != 0 {
		t.Fatalf("open governed deliveries missing from the projection: %v", open)
	}
	var staleEdges int
	if err := d.pool.QueryRow(t.Context(), `SELECT count(*) FROM connections c JOIN task_links l
      ON c.src_node_id='session:'||split_part(l.external_ref,'/',1)||':'||substr(l.external_ref,strpos(l.external_ref,'/')+1)
       AND c.dst_node_id='todo::'||l.task_id
      WHERE c.kind='works_on' AND l.kind='session_tree_node'
       AND (l.state<>'confirmed' OR l.role<>'delivery' OR NULLIF(l.meta_json->>'released_at','') IS NOT NULL)`).Scan(&staleEdges); err != nil || staleEdges != 0 {
		t.Fatalf("released bindings still project current graph edges: count=%d, err=%v", staleEdges, err)
	}
}

func TestTodoNodeBindingInvariant(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "first", "next")
	at := time.Now().UTC().Truncate(time.Microsecond)
	// These sources cover task_plan, agent_start, task_spawn, A2A, and manual/adoption paths.
	for _, source := range []string{"leader", "worker", "manual", "spawned", "assistant_start", "a2a"} {
		if _, err := d.LinkTodoAgentWithSource(ctx, "first", "computer", source, "Work", "/work", "codex", "", source, "parent", at); err != nil {
			t.Fatal(err)
		}
		assertTodoNodeBindings(t, d)
		if err := d.UpdateTodoAgentSnapshot(ctx, "computer", source, "Updated", "startup failed"); err != nil {
			t.Fatal(err)
		}
		link, err := d.TaskLinks().Lookup(ctx, "first", sessionTreeTodoLinkKind, "computer/"+source)
		var meta map[string]any
		if err != nil || json.Unmarshal(link.MetaJSON, &meta) != nil || meta["source"] != source || meta["via"] != "parent" || meta["start_error"] != "startup failed" {
			t.Fatalf("metadata=%s, err=%v", link.MetaJSON, err)
		}
		if _, err := d.LinkTodoAgent(ctx, "next", "computer", source, "Next", "/work", "codex", "", at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		assertTodoNodeBindings(t, d)
		old, err := d.TaskLinks().Lookup(ctx, "first", sessionTreeTodoLinkKind, "computer/"+source)
		if err != nil || !bindingReleased(old.MetaJSON) || old.State != "confirmed" {
			t.Fatalf("lost history: %+v, %v", old, err)
		}
		if err := d.ReleaseTodoAgent(ctx, "next", "computer", source, at.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		assertTodoNodeBindings(t, d)
	}
	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "computer", SessionID: "root", Title: "Root", TodoID: "first"})
	if err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, MachineID: "computer", SessionID: "child", Title: "Child", TodoID: "first"}); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	empty := ""
	if _, err := d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "computer", SessionID: "child", TodoID: &empty}); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	if err := d.LinkTodoReviewer(ctx, "first", "computer", "review", "Review", "/work", "codex", "review-round", at); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
}

func TestTodoNodeUniqueOpenDelivery(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "first", "second")
	if _, err := d.LinkTodoAgent(ctx, "first", "computer", "worker", "Work", "/work", "codex", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"confirmed", "suggested"} {
		_, err := d.pool.Exec(ctx, `INSERT INTO task_links (id,task_id,kind,external_ref,role,source_kind,state,created_at,updated_at)
          VALUES ('duplicate','second','session_tree_node','computer/worker','delivery','binding',$1,now(),now())`, state)
		var conflict *pgconn.PgError
		if !errors.As(err, &conflict) || conflict.Code != "23505" || conflict.ConstraintName != "task_links_one_open_node_delivery" {
			t.Fatalf("second open %s delivery was not rejected by index: %v", state, err)
		}
	}
	assertTodoNodeBindings(t, d)
}

func TestTodoNodeNormalizationPreservesGovernedProvenance(t *testing.T) {
	for _, source := range []string{"manual", "binding", "handoff", "plan"} {
		original := TaskLinkRow{Kind: sessionTreeTodoLinkKind, ExternalRef: "computer/session", State: "confirmed",
			TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkDelivery(), SourceKind: source, Confidence: "high"}}
		normalized, err := normalizeTodoNodeLink(original)
		if err != nil || taskLinkLifecycle(normalized) != taskLinkLifecycle(original) {
			t.Fatalf("normalization overrode %s governance: %+v, err=%v", source, normalized, err)
		}
	}
}

func TestTodoNodeOwnerTombstoneBlocksRegistration(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "first")
	if _, err := d.LinkTodoAgent(ctx, "first", "computer", "worker", "Work", "/work", "codex", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := d.UnlinkTodoAgent(ctx, "first", "computer", "worker"); err != nil {
		t.Fatal(err)
	}
	before, err := d.TaskLinks().Lookup(ctx, "first", sessionTreeTodoLinkKind, "computer/worker")
	if err != nil || before.State != "rejected" || before.RejectedAt == nil || !bindingReleased(before.MetaJSON) {
		t.Fatalf("tombstone=%+v, err=%v", before, err)
	}
	// A durable tombstone still blocks registration if workspace maintenance
	// has hidden its projected membership.
	if _, err := d.pool.Exec(ctx, `UPDATE task_links SET meta_json=jsonb_set(meta_json,'{agent_snapshot,projection_removed}','true')
 WHERE task_id='first' AND kind='session_tree_node' AND external_ref='computer/worker'`); err != nil {
		t.Fatal(err)
	}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		return syncSessionTreeTodoLink(ctx, tx, "computer", "worker", "first", "Registration")
	}); err != nil {
		t.Fatal(err)
	}
	if inserted, _, err := d.AutoLinkTodoAgent(ctx, "first", "computer", "worker", "Work", "/work", "codex", "", "space", "computer/work", time.Now()); err != nil || inserted {
		t.Fatalf("registration restored rejected pair: inserted=%v, err=%v", inserted, err)
	}
	after, err := d.TaskLinks().Lookup(ctx, "first", sessionTreeTodoLinkKind, "computer/worker")
	if err != nil || after.State != "rejected" || !after.RejectedAt.Equal(*before.RejectedAt) {
		t.Fatalf("tombstone changed: %+v, %v", after, err)
	}
	assertTodoNodeBindings(t, d)
	// An explicit owner re-link can restore the pair.
	if _, err := d.LinkTodoAgent(ctx, "first", "computer", "worker", "Restored", "/work", "codex", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
}

func TestTodoNodeBindingUsesPersistentKey(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task", "next")
	node, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "computer", SessionID: "durable", Title: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "live-handle"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "computer", Session: "durable", ResumeHandle: &handle}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgent(ctx, "task", "computer", handle, "Work", "/work", "codex", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "computer/durable"); err != nil {
		t.Fatal(err)
	}
	current, err := d.SessionTreeGet(ctx, "computer", "durable")
	if err != nil || current == nil {
		t.Fatal(err)
	}
	replacementHandle := "replacement-handle"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "computer", Session: "durable", ResumeHandle: &replacementHandle}, current.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateTodoAgentSnapshot(ctx, "computer", handle, "After resume", ""); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	if inserted, _, err := d.AutoLinkUnlinkedTodoAgent(ctx, "next", "computer", "durable", "Other", "/work", "codex", "", "space", "computer/work", time.Now(), nil); err != nil || inserted {
		t.Fatalf("registration stole a node through its other handle: %v, %v", inserted, err)
	}
	if _, err := d.LinkTodoAgent(ctx, "next", "computer", "durable", "Next", "/work", "codex", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	empty := ""
	if _, err := d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "computer", SessionID: "durable", TodoID: &empty}); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	tombstone, err := d.TaskLinks().Lookup(ctx, "next", sessionTreeTodoLinkKind, "computer/durable")
	if err != nil || tombstone.State != "rejected" {
		t.Fatalf("tree unlink lost owner tombstone: %+v, %v", tombstone, err)
	}
}

func TestMigrateTodoNodeBindingsIsIdempotent(t *testing.T) {
	const version = 20261208150000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id,title) VALUES ('active','Active'),('released','Released'),('dismissed','Dismissed'),('tree','Tree'),('rejected','Rejected'),('suggested','Suggested'),('reference','Reference');
  INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,released_at,dismissed_at,source,via,start_error) VALUES
   ('active','computer','working','2026-12-01',NULL,NULL,'spawned','computer/parent',''),
   ('released','computer','old','2026-12-01','2026-12-02',NULL,'manual','','failed start'),
   ('dismissed','computer','removed','2026-12-01','2026-12-02','2026-12-02','space','computer/work',''),
   ('rejected','computer','tombstoned','2026-12-01',NULL,NULL,'manual','','');
  INSERT INTO task_links (id,task_id,kind,external_ref,role,source_kind,state,rejected_at,created_at,updated_at) VALUES
   ('tree-link','tree','session_tree_node','computer/tree','delivery','binding','confirmed',NULL,now(),now()),
   ('tombstone','rejected','session_tree_node','computer/tombstoned','delivery','binding','rejected','2026-12-02',now(),now()),
   ('suggestion','suggested','session_tree_node','computer/suggested','delivery','judge','suggested',NULL,now(),now()),
   ('reference','reference','session_tree_node','computer/reference','reference','manual','confirmed',NULL,now(),now())`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertTodoNodeBindings(t, d)
	released, err := d.TaskLinks().Lookup(ctx, "released", sessionTreeTodoLinkKind, "computer/old")
	if err != nil || !bindingReleased(released.MetaJSON) {
		t.Fatalf("released backfill=%+v, %v", released, err)
	}
	rejected, err := d.TaskLinks().Lookup(ctx, "rejected", sessionTreeTodoLinkKind, "computer/tombstoned")
	if err != nil || rejected.State != "rejected" {
		t.Fatalf("revived backfill tombstone=%+v, %v", rejected, err)
	}
	snapshot := func() string {
		t.Helper()
		var rows string
		if err := d.pool.QueryRow(ctx, `SELECT jsonb_build_object(
   'agents',(SELECT jsonb_agg(to_jsonb(a) ORDER BY todo_id,machine_id,session_id) FROM todo_agents a),
   'links',(SELECT jsonb_agg(to_jsonb(l) ORDER BY id) FROM task_links l),
   'nodes',(SELECT jsonb_agg(to_jsonb(n) ORDER BY machine_id,session_id) FROM session_tree_nodes n),
   'graph_nodes',(SELECT jsonb_agg(to_jsonb(n) ORDER BY node_id) FROM nodes n),
   'connections',(SELECT jsonb_agg(to_jsonb(c) ORDER BY id) FROM connections c))::text`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := snapshot()
	migration, err := fs.ReadFile(migrations, "migrations/manager/20261208150000_todo_node_binding_writer.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(context.Background(), string(migration)); return err }); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("backfill changed on replay:\nbefore %s\nafter %s", before, after)
	}
	assertTodoNodeBindings(t, d)
}

func TestTodoNodeBindingRollsBackWithNodeCreation(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "computer", SessionID: "parent", Title: "Parent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `CREATE FUNCTION reject_test_binding() RETURNS trigger LANGUAGE plpgsql AS $$
  BEGIN RAISE EXCEPTION 'binding write refused'; END; $$;
  CREATE TRIGGER reject_test_binding BEFORE INSERT ON task_links FOR EACH ROW
  WHEN (NEW.kind='session_tree_node') EXECUTE FUNCTION reject_test_binding()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS reject_test_binding ON task_links; DROP FUNCTION IF EXISTS reject_test_binding()`)
	})
	if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "computer", ParentSessionID: "parent", MachineID: "computer", SessionID: "child", Title: "Child", TodoID: "task"}); err == nil || !strings.Contains(err.Error(), "binding write refused") {
		t.Fatalf("expected injected binding failure, got %v", err)
	}
	var nodes, links int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM session_tree_nodes WHERE session_id='child'),
  (SELECT count(*) FROM task_links)`).Scan(&nodes, &links); err != nil || nodes != 0 || links != 0 {
		t.Fatalf("non-atomic binding: nodes=%d links=%d, err=%v", nodes, links, err)
	}
}

func TestMigrateTodoNodeBindingsExactNodeShadowsResumeHandle(t *testing.T) {
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < 20261208150000 }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id,title) VALUES ('A','A'),('B','B'),('released','Released');
	INSERT INTO session_tree_nodes (machine_id,session_id,root_machine,root_session,depth,max_depth,max_active_children,max_tree_active,resume_handle)
	VALUES ('m','d','m','d',0,3,4,12,'h'),('m','h','m','h',0,3,4,12,''),('m','old','m','old',0,3,4,12,'');
	INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,released_at) VALUES
	('A','m','d','2026-12-01',NULL),('B','m','h','2026-12-02',NULL),('B','m','d','2026-11-01','2026-11-02'),
	('released','m','old','2026-11-01',NULL);
	INSERT INTO task_links (id,task_id,kind,external_ref,role,source_kind,state,meta_json,created_at,updated_at) VALUES
	('legacy','B','session_tree_node','m/d','delivery','binding','confirmed','{}','2026-11-01','2026-11-02'),
	('stored-release','released','session_tree_node','m/old','delivery','binding','confirmed',
	'{"released_at":"2026-11-03T00:00:00Z"}','2026-11-01','2026-11-03')`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	migration, err := fs.ReadFile(migrations, "migrations/manager/20261208150000_todo_node_binding_writer.sql")
	if err != nil {
		t.Fatal(err)
	}
	var before string
	for pass := 0; pass < 2; pass++ {
		var activeA, activeB, releasedB, storedRelease, projectedRelease, indexed bool
		err := d.pool.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM task_links WHERE task_id='A' AND external_ref='m/d' AND state='confirmed' AND NULLIF(meta_json->>'released_at','') IS NULL),
		EXISTS(SELECT 1 FROM task_links WHERE task_id='B' AND external_ref='m/h' AND state='confirmed' AND NULLIF(meta_json->>'released_at','') IS NULL),
		EXISTS(SELECT 1 FROM task_links WHERE task_id='B' AND external_ref='m/d' AND (meta_json->>'released_at')::timestamptz='2026-11-02'),
		EXISTS(SELECT 1 FROM task_links WHERE id='stored-release' AND (meta_json->>'released_at')::timestamptz='2026-11-03'),
		EXISTS(SELECT 1 FROM todo_agents WHERE todo_id='released' AND released_at='2026-11-03'),
		to_regclass('task_links_one_open_node_delivery') IS NOT NULL`).Scan(&activeA, &activeB, &releasedB, &storedRelease, &projectedRelease, &indexed)
		if err != nil || !activeA || !activeB || !releasedB || !storedRelease || !projectedRelease || !indexed {
			t.Fatalf("pass %d: A=%v B=%v history=%v stored=%v projection=%v index=%v err=%v", pass, activeA, activeB, releasedB, storedRelease, projectedRelease, indexed, err)
		}
		assertTodoNodeBindings(t, d)
		var snapshot string
		if err := d.pool.QueryRow(ctx, `SELECT jsonb_build_object(
		'agents',(SELECT jsonb_agg(to_jsonb(a) ORDER BY todo_id,machine_id,session_id) FROM todo_agents a),
		'links',(SELECT jsonb_agg(to_jsonb(l) ORDER BY id) FROM task_links l))::text`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		if pass == 1 && snapshot != before {
			t.Fatalf("replay changed bindings:\n%s\n%s", before, snapshot)
		}
		before = snapshot
		if pass == 0 {
			if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, string(migration)); return err }); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func bindTodoTestResumeHandle(t *testing.T, d *DB) time.Time {
	t.Helper()
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	node, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "m", SessionID: "d", Title: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "h"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "m", Session: "d", ResumeHandle: &handle}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

func TestTodoNodeHistoricalAliasWorkspaceRenamePreservesLiveBinding(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := bindTodoTestResumeHandle(t, d)
	if _, err := d.LinkTodoSpace(ctx, "task", "m", "old", at, KeptLinks{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgentWithSource(ctx, "task", "m", "d", "Work", "/work", "codex", "", "space", "m/old", at); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgentWithSource(ctx, "task", "m", "h", "Live", "/work", "codex", "", "manual", "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	before, err := d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/d")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RenameTodoSpace(ctx, "m", "old", "new", KeptLinks{}); err != nil {
		t.Fatal(err)
	}
	after, err := d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/d")
	if err != nil || currentAgentBindingMetadata(t, before.MetaJSON) != currentAgentBindingMetadata(t, after.MetaJSON) || after.State != "confirmed" || bindingReleased(after.MetaJSON) {
		t.Fatalf("historical rename changed current binding: before=%+v after=%+v err=%v", before, after, err)
	}
	var live, history bool
	if err := d.pool.QueryRow(ctx, `SELECT
	meta_json @> '{"agent_session_id":"h","source":"manual"}' AND state='confirmed'
	  AND meta_json->>'released_at' IS NULL AND meta_json->>'dismissed_at' IS NULL,
	meta_json->'agent_history' @> '[{"session_id":"d","via":"m/new"}]'
	FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/d'`).Scan(&live, &history); err != nil || !live || !history {
		t.Fatalf("live=%v history=%v err=%v", live, history, err)
	}
	// History display provenance follows the workspace rename while current
	// identity, generation, lifecycle and display snapshot remain untouched.
	projected, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range projected {
		if a.SessionID == "d" && a.Via != "m/new" {
			t.Fatalf("historical read provenance not refreshed: %+v", a)
		}
	}
	// An older generation of the current identity is history too.
	released := at.Add(2 * time.Second)
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		return syncTodoNodeBindingTx(ctx, tx, TodoAgentRow{TodoID: "task", MachineID: "m", SessionID: "h", LinkedAt: at, ReleasedAt: &released, Source: "space", Via: "m/old"}, true)
	}); err != nil {
		t.Fatal(err)
	}
	after, err = d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/d")
	if err != nil || currentAgentBindingMetadata(t, before.MetaJSON) != currentAgentBindingMetadata(t, after.MetaJSON) {
		t.Fatalf("historical generation changed current binding: %+v %v", after, err)
	}
	assertTodoNodeBindings(t, d)
}

func TestTodoNodeGenericEditsPreserveHandleIdentityThroughRejection(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := bindTodoTestResumeHandle(t, d)
	// Switching the projection owner must retire the previous identity atomically.
	if _, err := d.LinkTodoAgent(ctx, "task", "m", "d", "Work", "/work", "codex", "", at); err != nil {
		t.Fatal(err)
	}
	abort := errors.New("abort projection handoff")
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := syncTodoNodeBindingTx(ctx, tx, TodoAgentRow{TodoID: "task", MachineID: "m", SessionID: "h", LinkedAt: at.Add(time.Second)}, false); err != nil {
			return err
		}
		var previousReleased, nextActive bool
		if err := tx.QueryRow(ctx, `SELECT
          EXISTS(SELECT 1 FROM jsonb_array_elements(meta_json->'agent_history') a WHERE a->>'session_id'='d' AND a->>'released_at' IS NOT NULL),
          meta_json->>'agent_session_id'='h' AND state='confirmed' AND meta_json->>'released_at' IS NULL
          FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/d'`).Scan(&previousReleased, &nextActive); err != nil {
			return err
		}
		if !previousReleased || !nextActive {
			return errors.New("handoff was not reconciled inside the transaction")
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	var originalActive, rollbackClean bool
	if err := d.pool.QueryRow(ctx, `SELECT
      meta_json->>'agent_session_id'='d' AND state='confirmed' AND meta_json->>'released_at' IS NULL,
      NOT COALESCE(meta_json->'agent_history' @> '[{"session_id":"h"}]',false)
      FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/d'`).Scan(&originalActive, &rollbackClean); err != nil || !originalActive || !rollbackClean {
		t.Fatalf("projection handoff escaped rollback: original=%v clean=%v err=%v", originalActive, rollbackClean, err)
	}
	if _, err := d.LinkTodoAgent(ctx, "task", "m", "h", "Work", "/work", "codex", "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	store := d.TaskLinks()
	link, err := store.Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/d")
	if err != nil {
		t.Fatal(err)
	}
	var history bool
	if err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM jsonb_array_elements(meta_json->'agent_history') a
 WHERE a->>'session_id'='d' AND a->>'released_at' IS NOT NULL)
 FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/d'`).Scan(&history); err != nil || !history {
		t.Fatalf("previous projection was not retired: %v %v", history, err)
	}
	for _, meta := range []json.RawMessage{nil, json.RawMessage(`{"agent_machine_id":"spoof","agent_session_id":"spoof","linked_at":"2000-01-01T00:00:00Z","source":"space","via":"m/old","start_error":"spoof","annotation":true}`)} {
		updated, err := store.UpdateLink(ctx, "task", link.ID, TaskLinkAttributes{Role: TaskLinkDelivery(), Label: "Renamed", MetaJSON: meta}, at.Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(updated.MetaJSON, &fields); err != nil {
			t.Fatal(err)
		}
		var original map[string]json.RawMessage
		if err := json.Unmarshal(link.MetaJSON, &original); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"agent_machine_id", "agent_session_id", "linked_at", "source", "via", "start_error", "released_at", "dismissed_at"} {
			if string(fields[key]) != string(original[key]) {
				t.Fatalf("generic edit replaced %s: %s -> %s", key, original[key], fields[key])
			}
		}
	}
	// Generic upsert has the same protected identity contract as UpdateLink.
	candidate := link
	candidate.MetaJSON = nil
	candidate.Label = "Upserted"
	candidate.UpdatedAt = at.Add(2 * time.Second)
	upserted, err := store.UpsertLink(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	var owner struct {
		SessionID string `json:"agent_session_id"`
	}
	if err := json.Unmarshal(upserted.MetaJSON, &owner); err != nil || owner.SessionID != "h" {
		t.Fatalf("generic upsert dropped projection owner: %s %v", upserted.MetaJSON, err)
	}
	// A generic role edit cannot implicitly erase the release it created.
	if _, err := store.UpdateLink(ctx, "task", link.ID, TaskLinkAttributes{Role: TaskLinkReference()}, at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	updated, err := store.UpdateLink(ctx, "task", link.ID, TaskLinkAttributes{Role: TaskLinkDelivery()}, at.Add(4*time.Second))
	if err != nil || !bindingReleased(updated.MetaJSON) {
		t.Fatalf("role edit revived released binding: %+v %v", updated, err)
	}
	if _, err := store.ConfirmLink(ctx, "task", link.ID, at.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RejectLink(ctx, "task", link.ID, at.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	reopened := connectTestDB(t)
	var active int
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM task_links WHERE task_id='task' AND kind='session_tree_node'
 AND state='confirmed' AND role='delivery' AND meta_json->>'released_at' IS NULL`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("tombstone left active projection after reopen: %d %v", active, err)
	}
	var dismissed bool
	if err := reopened.pool.QueryRow(ctx, `SELECT state='rejected' AND meta_json->>'agent_session_id'='h' AND meta_json->>'dismissed_at' IS NOT NULL
 FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/d'`).Scan(&dismissed); err != nil || !dismissed {
		t.Fatalf("live handle escaped dismissal: %v %v", dismissed, err)
	}
	assertTodoNodeBindings(t, reopened)
}

func TestTodoNodeGenericCreateCannotForgeProjectionIdentity(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := bindTodoTestResumeHandle(t, d).Add(123 * time.Nanosecond)
	link, err := d.TaskLinks().CreateLink(ctx, TaskLinkRow{ID: "generic", TaskID: "task", Kind: sessionTreeTodoLinkKind, ExternalRef: "m/h",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkDelivery(), MetaJSON: json.RawMessage(`{"agent_machine_id":"spoof","agent_session_id":"spoof","source":"space","via":"m/old","released_at":"2026-01-01T00:00:00Z","annotation":true}`)}, CreatedAt: at, UpdatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		MachineID  string `json:"agent_machine_id"`
		SessionID  string `json:"agent_session_id"`
		Source     string `json:"source"`
		Via        string `json:"via"`
		Annotation bool   `json:"annotation"`
	}
	if err := json.Unmarshal(link.MetaJSON, &meta); err != nil || link.ExternalRef != "m/d" || meta.MachineID != "m" || meta.SessionID != "h" || meta.Source != "binding" || meta.Via != "" || !meta.Annotation || bindingReleased(link.MetaJSON) {
		t.Fatalf("generic create trusted identity/provenance metadata: %+v %s %v", link, link.MetaJSON, err)
	}
	assertTodoNodeBindings(t, d)
	// JSON can carry nanoseconds; the projection round-trips through Postgres
	// microseconds. Releasing that same generation must still affect the link.
	if err := d.ReleaseTodoAgent(ctx, "task", "m", "h", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	released, err := d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/d")
	if err != nil || !bindingReleased(released.MetaJSON) {
		t.Fatalf("timestamp precision made the current generation look historical: %+v %v", released, err)
	}
	assertTodoNodeBindings(t, d)
}

func TestNodeTodoMembershipSnapshotKeepsOtherAgents(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "A", "B", "empty")
	at := time.Now().UTC()
	node, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "m", SessionID: "d"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "h"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "m", Session: "d", ResumeHandle: &handle}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	for _, binding := range []struct{ task, session string }{{"A", "h"}, {"A", "other"}, {"B", "d"}} {
		if _, err := d.LinkTodoAgent(ctx, binding.task, "m", binding.session, "Work", "/work", "codex", "", at); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := d.TaskLinks().NodeTodoMemberships(ctx, "m", "d", "empty")
	if err != nil {
		t.Fatal(err)
	}
	activeOther, retiredAlias, current := false, false, false
	for _, row := range snapshot["A"] {
		if row.SessionID == "other" {
			activeOther = row.ReleasedAt == nil
		}
		if row.SessionID == "h" {
			retiredAlias = row.ReleasedAt != nil
		}
	}
	for _, row := range snapshot["B"] {
		if row.SessionID == "d" {
			current = row.ReleasedAt == nil
		}
	}
	empty, present := snapshot["empty"]
	if !activeOther || !retiredAlias || !current || !present || len(empty) != 0 {
		t.Fatalf("incomplete task membership snapshot: %+v", snapshot)
	}
	assertTodoNodeBindings(t, d)
}

// Historical display snapshots are now maintained on the link, so comparisons
// of the execution owner's metadata exclude only that historical collection.
func currentAgentBindingMetadata(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "agent_history")
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
