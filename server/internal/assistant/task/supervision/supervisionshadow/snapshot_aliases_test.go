package supervisionshadow_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionshadow"
)

// Reproduce an imported runtime parent outside exact durable ancestry, then add
// alias competitors unrelated to that ancestry. Both scoped observations and a
// complete audit must resolve from the same global current/historical alias set.
func TestSupervisorShadowScopedAliasesMatchFullAudit(t *testing.T) {
	for _, mode := range []string{"runtime_parent", "ambiguous_resume", "ambiguous_binding_history"} {
		t.Run(mode, func(t *testing.T) {
			d, _ := shadowDatabaseFixture(t)
			ctx := t.Context()
			if err := d.Transaction(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET runtime_machine='computer',resume_handle='manager-resume'
 WHERE machine_id='assistant' AND session_id='pn_shadow';
 UPDATE session_tree_nodes SET parent_machine='computer',parent_session='manager-resume'
 WHERE machine_id='computer' AND session_id='work-default';`); err != nil {
					return err
				}
				if mode == "runtime_parent" {
					return nil
				}
				handle := "manager-resume"
				if mode == "ambiguous_binding_history" {
					handle = "different-current-handle"
				}
				if _, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes(machine_id,session_id,root_machine,root_session,depth,kind,state,
 max_depth,max_active_children,max_tree_active,runtime_machine,resume_handle,created_at,updated_at)
 VALUES ('elsewhere','alias-collision','elsewhere','alias-collision',0,'session','active',5,8,20,'computer',$1,'2020-01-02','2020-01-02')`, handle); err != nil {
					return err
				}
				if mode == "ambiguous_binding_history" {
					_, err := tx.Exec(ctx, `INSERT INTO task_links(id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at)
 VALUES ('unrelated-history','shadow-closed','session_tree_node','elsewhere/alias-collision','delivery','confirmed','binding',
 '{"agent_machine_id":"elsewhere","agent_session_id":"different-actor","agent_history":[{"machine_id":"computer","session_id":"manager-resume"}]}','2020-01-02','2020-01-02')`)
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			global, err := d.SupervisorShadowSnapshot(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			scoped, err := d.SupervisorShadowSnapshot(ctx, "shadow-default")
			if err != nil {
				t.Fatal(err)
			}
			if len(scoped.Tasks) != 1 {
				t.Fatalf("task scope lost: %+v", scoped.Tasks)
			}
			if !reflect.DeepEqual(scoped.Nodes, global.Nodes) || !reflect.DeepEqual(scoped.Links, global.Links) || !reflect.DeepEqual(scoped.Settings, global.Settings) {
				t.Fatal("scoped snapshot omitted global alias evidence")
			}
			full, err := supervisionshadow.Report(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			one, err := supervisionshadow.Report(ctx, &snapshotStore{snapshot: scoped})
			if err != nil || len(one) != 1 {
				t.Fatalf("scoped report: %+v %v", one, err)
			}
			matched := false
			for _, row := range full {
				if row.TodoID == "shadow-default" {
					a, _ := json.Marshal(row)
					b, _ := json.Marshal(one[0])
					if string(a) != string(b) {
						t.Fatalf("scoped/full disagreement:\n%s\n%s", a, b)
					}
					matched = true
				}
			}
			if !matched {
				t.Fatal("full audit omitted selected task")
			}
			if mode == "runtime_parent" {
				if one[0].Tree != "pn_shadow" || one[0].TreeStatus != "chosen" {
					t.Fatalf("runtime parent did not resolve to assistant/pn_shadow: %+v", one[0])
				}
			} else if one[0].Tree != "" || one[0].TreeStatus != "broken_tree" {
				t.Fatalf("unrelated alias competitor was ignored: %+v", one[0])
			}
		})
	}
}
