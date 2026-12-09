package db

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The fixture deliberately inserts non-lexical identities with tied timestamps.
// Besides exposing the actual query plans, it checks legacy scan-order parity
// and proves a complete 1000-row mirror performs no fallback alias lookups.
func TestTodoAgentProjection1000TodosExplain(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id,title,created_at,updated_at)
  SELECT 'plan-'||i,'Work '||i,'2020-01-02','2020-01-02' FROM generate_series(1,1000) i;
 INSERT INTO session_tree_nodes (machine_id,session_id,root_machine,root_session,depth,title,workspace_path,workspace_base_cwd,max_depth,max_active_children,max_tree_active,observed,created_at,updated_at)
  SELECT 'computer','session-'||i,'computer','session-'||i,0,'Work '||i,'/work','/work',3,4,12,true,'2020-01-02','2020-01-02' FROM generate_series(1,1000) i;
 INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,title,cwd,agent,source)
  SELECT 'plan-'||i,'computer','session-'||i,'2020-01-02','Work '||i,'/work','codex','manual' FROM generate_series(1,1000) i ORDER BY i DESC;
 INSERT INTO task_links (id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at)
  SELECT 'plan-link-'||a.todo_id,a.todo_id,'session_tree_node',a.machine_id||'/'||a.session_id,'delivery','confirmed','binding',
   jsonb_build_object('agent_machine_id',a.machine_id,'agent_session_id',a.session_id,'linked_at',a.linked_at,'source',a.source,'via',a.via,'start_error',a.start_error,'agent_snapshot',to_jsonb(a),'agent_history','[]'::jsonb),
   a.linked_at,a.linked_at FROM todo_agents a;
 ANALYZE todos; ANALYZE session_tree_nodes; ANALYZE todo_agents; ANALYZE task_links;`); err != nil {
		t.Fatal(err)
	}
	var legacy []TodoAgentRow
	// Independent oracle: the original reader had no ORDER BY.
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at FROM todo_agents`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a TodoAgentRow
			if err := rows.Scan(&a.TodoID, &a.MachineID, &a.SessionID, &a.LinkedAt, &a.ReleasedAt, &a.Title, &a.Cwd, &a.Agent, &a.StartError, &a.Source, &a.Via, &a.DismissedAt); err != nil {
				return err
			}
			legacy = append(legacy, a)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	resolutions, fallbacks := TodoAgentProjectionAliasResolutions(), TodoAgentProjectionFallbacks()
	projected, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(legacy)
	b, _ := json.Marshal(projected)
	if len(projected) != 1000 || !bytes.Equal(a, b) {
		t.Fatalf("1000-row legacy parity failed: legacy=%d projected=%d", len(legacy), len(projected))
	}
	if TodoAgentProjectionAliasResolutions() != resolutions || TodoAgentProjectionFallbacks() != fallbacks {
		t.Fatal("complete projection resolved aliases or used fallbacks")
	}
	fullBefore := TodoAgentProjectionLinksRead()
	scoped, err := d.TaskLinks().TodoMemberships(ctx, "plan-1")
	if err != nil || len(scoped) != 1 || len(scoped["plan-1"]) != 1 {
		t.Fatalf("1000-row scoped read: %+v %v", scoped, err)
	}
	if TodoAgentProjectionAliasResolutions() != resolutions {
		t.Fatal("scoped healthy read resolved legacy aliases")
	}
	if delta := TodoAgentProjectionLinksRead() - fullBefore; delta != 1 {
		t.Fatalf("one-task refresh materialized %d full projection records, want 1", delta)
	}
	for _, q := range []struct {
		name, sql string
		args      []any
	}{
		{"links", todoAgentProjectionLinksQuery, nil},
		{"nodes", todoAgentProjectionNodesQuery, nil},
		{"legacy-order", todoAgentProjectionLegacyQuery, nil},
		{"scoped-links", todoAgentProjectionScopedLinksQuery, []any{[]string{"plan-1"}}},
		{"scoped-nodes", todoAgentProjectionScopedNodesQuery, []any{[]string{"plan-1"}}},
		{"competing-owners", todoAgentProjectionOwnersQuery, []any{[]string{"computer/session-1"}, []string{"plan-1"}}},
	} {
		var plan json.RawMessage
		if err := d.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+q.sql, q.args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		t.Logf("1000 todos, %s EXPLAIN (ANALYZE, BUFFERS): %s", q.name, plan)
	}
	t.Logf("1000 todos: alias resolutions=%d, fallback rows=%d", TodoAgentProjectionAliasResolutions()-resolutions, TodoAgentProjectionFallbacks()-fallbacks)
}
