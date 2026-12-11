package db

import (
	"encoding/json"
	"testing"
)

// A one-task refresh only materializes that task's governed links.
func TestTodoAgentProjection1000TodosExplain(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id,title,created_at,updated_at)
  SELECT 'plan-'||i,'Work '||i,'2020-01-02','2020-01-02' FROM generate_series(1,1000) i;
 INSERT INTO session_tree_nodes (machine_id,session_id,root_machine,root_session,depth,title,workspace_path,workspace_base_cwd,max_depth,max_active_children,max_tree_active,observed,created_at,updated_at)
  SELECT 'computer','session-'||i,'computer','session-'||i,0,'Work '||i,'/work','/work',3,4,12,true,'2020-01-02','2020-01-02' FROM generate_series(1,1000) i;
 INSERT INTO task_links (id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at)
  SELECT 'plan-link-'||i,'plan-'||i,'session_tree_node','computer/session-'||i,'delivery','confirmed','binding',
   jsonb_build_object('source','manual','agent_snapshot',jsonb_build_object('machine_id','computer','session_id','session-'||i,
    'title','Work '||i,'cwd','/work','agent','codex')),
   '2020-01-02','2020-01-02' FROM generate_series(1,1000) i;
 ANALYZE todos; ANALYZE session_tree_nodes; ANALYZE task_links;`); err != nil {
		t.Fatal(err)
	}
	projected, err := d.ListAllTodoAgents(ctx)
	if err != nil || len(projected) != 1000 {
		t.Fatalf("1000-row governed projection returned %d records: %v", len(projected), err)
	}
	for _, a := range projected {
		if a.Agent != "codex" || a.Cwd != "/work" || a.Source != "manual" || a.ReleasedAt != nil {
			t.Fatalf("governed display or lifecycle changed: %+v", a)
		}
	}
	fullBefore := TodoAgentProjectionLinksRead()
	scoped, err := d.TaskLinks().TodoMemberships(ctx, "plan-1")
	if err != nil || len(scoped) != 1 || len(scoped["plan-1"]) != 1 {
		t.Fatalf("1000-row scoped read: %+v %v", scoped, err)
	}
	if delta := TodoAgentProjectionLinksRead() - fullBefore; delta != 1 {
		t.Fatalf("one-task refresh materialized %d full projection records, want 1", delta)
	}
	for _, q := range []struct {
		name, sql string
		args      []any
	}{
		{"links", todoAgentProjectionLinksQuery + todoAgentProjectionOrder, nil},
		{"nodes", todoAgentProjectionNodesQuery, []any{[]string{"computer/session-1"}}},
		{"scoped-links", todoAgentProjectionLinksQuery + ` AND task_id=ANY($1::text[])` + todoAgentProjectionOrder, []any{[]string{"plan-1"}}},
	} {
		var plan json.RawMessage
		if err := d.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+q.sql, q.args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		t.Logf("1000 todos, %s EXPLAIN (ANALYZE, BUFFERS): %s", q.name, plan)
	}
}
