package db

import (
	"encoding/json"
	"io/fs"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigrateTodoAgentReadSnapshotsPreservesAliasesAndLifecycle(t *testing.T) {
	const version = 20261209100000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id,title) VALUES ('task','Task'),('removed','Removed'),('space-removed','Removed workspace');
 INSERT INTO session_tree_nodes (machine_id,session_id,root_machine,root_session,depth,resume_handle,max_depth,max_active_children,max_tree_active,created_at,updated_at)
 VALUES ('computer','durable','computer','durable',0,'handle',3,4,12,'2020-01-02','2020-01-02'),
 ('computer','removed','computer','removed',0,'',3,4,12,'2020-01-02','2020-01-02'),
 ('computer','space-removed','computer','space-removed',0,'',3,4,12,'2020-01-02','2020-01-02');
 INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,released_at,title,cwd,agent,source,via,start_error,dismissed_at) VALUES
 ('task','computer','durable','2020-01-02','2020-01-03','Earlier','/old','claude','space','computer/work','',NULL),
 ('task','computer','handle','2020-01-03',NULL,'Current','/current','codex','spawned','computer/parent','failed',NULL),
 ('removed','computer','removed','2020-01-02','2020-01-03','Removed','/removed','codex','manual','','','2020-01-03');
 INSERT INTO task_links (id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at,rejected_at) VALUES
 ('binding','task','session_tree_node','computer/durable','delivery','confirmed','binding',
 '{"agent_machine_id":"computer","agent_session_id":"handle","linked_at":"2020-01-03T00:00:00Z","source":"spawned","via":"computer/parent","start_error":"failed","annotation":"keep","agent_snapshot":{"projection_removed":true,"note":"older label"},"agent_history":"annotation","agent_projection_prior_annotations":"older archive annotation","agent_projection_version":1}',
 '2020-01-02','2020-01-03',NULL),
 ('tombstone','removed','session_tree_node','computer/removed','delivery','rejected','manual',
 '{"agent_machine_id":"computer","agent_session_id":"removed","linked_at":"2020-01-02T00:00:00Z","released_at":"2020-01-03T00:00:00Z","dismissed_at":"2020-01-03T00:00:00Z","source":"manual"}',
 '2020-01-02','2020-01-03','2020-01-03'),
 ('space-removed','space-removed','session_tree_node','computer/space-removed','delivery','rejected','binding',
 '{"agent_machine_id":"computer","agent_session_id":"space-removed","linked_at":"2020-01-02T00:00:00Z","released_at":"2020-01-03T00:00:00Z","dismissed_at":"2020-01-03T00:00:00Z","source":"space","via":"computer/old"}',
 '2020-01-02','2020-01-03','2020-01-03'),
 ('reference-annotation','removed','session_tree_node','computer/reference','reference','confirmed','manual',
 '{"agent_snapshot":"prior label","agent_history":23}', '2020-01-02','2020-01-03',NULL),
 ('reference-opaque','removed','session_tree_node','computer/opaque','reference','confirmed','manual',
 '["old opaque annotation"]', '2020-01-02','2020-01-03',NULL);`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var legacy []TodoAgentRow
	if err := d.pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(a)) FROM todo_agents a`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	projected, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The legacy writer's order differs; compare identities and full row contents.
	byIdentity := func(rows []TodoAgentRow) map[[3]string]TodoAgentRow {
		out := map[[3]string]TodoAgentRow{}
		for _, a := range rows {
			a.LinkedAt = a.LinkedAt.UTC()
			if a.ReleasedAt != nil {
				at := a.ReleasedAt.UTC()
				a.ReleasedAt = &at
			}
			if a.DismissedAt != nil {
				at := a.DismissedAt.UTC()
				a.DismissedAt = &at
			}
			out[[3]string{a.TodoID, a.MachineID, a.SessionID}] = a
		}
		return out
	}
	if !reflect.DeepEqual(byIdentity(legacy), byIdentity(projected)) {
		t.Fatalf("migration changed agents\nlegacy: %+v\nlinks: %+v", legacy, projected)
	}
	snapshot := func() string {
		t.Helper()
		var raw string
		if err := d.pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(l) ORDER BY id)::text FROM task_links l`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := snapshot()
	sql, err := fs.ReadFile(migrations, "migrations/manager/20261209100000_todo_agent_read_snapshots.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, string(sql)); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if after := snapshot(); after != before {
		t.Fatalf("snapshot migration not idempotent\nbefore: %s\nafter: %s", before, after)
	}
	link, err := d.TaskLinks().Lookup(ctx, "task", "session_tree_node", "computer/durable")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Annotation string            `json:"annotation"`
		History    []TodoAgentRow    `json:"agent_history"`
		Snapshot   TodoAgentSnapshot `json:"agent_snapshot"`
		Prior      struct {
			Previous string                     `json:"previous_value"`
			Fields   map[string]json.RawMessage `json:"reserved_fields"`
		} `json:"agent_projection_prior_annotations"`
	}
	if err := json.Unmarshal(link.MetaJSON, &meta); err != nil || meta.Annotation != "keep" || len(meta.History) != 1 || meta.Snapshot.Cwd != "/current" {
		t.Fatalf("snapshots missing: %s %v", link.MetaJSON, err)
	}
	if meta.Snapshot.ProjectionRemoved || meta.Prior.Previous != "older archive annotation" || string(meta.Prior.Fields["agent_history"]) != `"annotation"` || len(meta.Prior.Fields["agent_snapshot"]) == 0 {
		t.Fatalf("old annotations were not archived before authoritative initialization: %s", link.MetaJSON)
	}
	reference, err := d.TaskLinks().Lookup(ctx, "removed", "session_tree_node", "computer/reference")
	if err != nil {
		t.Fatal(err)
	}
	var prior struct {
		Fields map[string]json.RawMessage `json:"reserved_fields"`
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(reference.MetaJSON, &fields); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fields["agent_projection_prior_annotations"], &prior); err != nil || string(prior.Fields["agent_history"]) != "23" || string(prior.Fields["agent_snapshot"]) != `"prior label"` {
		t.Fatalf("reference annotations were lost: %s %v", reference.MetaJSON, err)
	}
	opaque, err := d.TaskLinks().Lookup(ctx, "removed", "session_tree_node", "computer/opaque")
	if err != nil || string(opaque.MetaJSON) != `["old opaque annotation"]` {
		t.Fatalf("opaque pre-existing metadata was lost: %s %v", opaque.MetaJSON, err)
	}
	tombstone, err := d.TaskLinks().Lookup(ctx, "removed", "session_tree_node", "computer/removed")
	if err != nil || tombstone.State != "rejected" || !bindingReleased(tombstone.MetaJSON) {
		t.Fatalf("migration changed lifecycle: %+v %v", tombstone, err)
	}
	removed, err := d.TaskLinks().Lookup(ctx, "space-removed", "session_tree_node", "computer/space-removed")
	var hidden struct {
		Snapshot TodoAgentSnapshot `json:"agent_snapshot"`
	}
	if err != nil || json.Unmarshal(removed.MetaJSON, &hidden) != nil || !hidden.Snapshot.ProjectionRemoved || removed.State != "rejected" || !bindingReleased(removed.MetaJSON) {
		t.Fatalf("upgrade lost removed workspace history/visibility: %+v %v", removed, err)
	}
}
