package supervisionshadow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionshadow"
	"github.com/nwverse/persona/server/internal/db"
)

// TestReadOnlySupervisorReport is an explicitly enabled operator helper. Attach
// never runs migrations; Report uses only a repeatable-read READ ONLY transaction.
// This helper deliberately does not use the writable fixture database variable.
func TestReadOnlySupervisorReport(t *testing.T) {
	if os.Getenv("PERSONA_SUPERVISOR_SHADOW_REPORT") != "1" {
		t.Skip("one-off report is not enabled")
	}
	connection := os.Getenv("PERSONA_SUPERVISOR_SHADOW_DATABASE_URL")
	if connection == "" {
		t.Fatal("PERSONA_SUPERVISOR_SHADOW_DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	d, err := db.Attach(ctx, connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := supervisionshadow.Report(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("supervisor shadow audit (%d open to-dos):\n%s", len(rows), encoded)
}

func shadowDatabaseFixture(t *testing.T) (*db.DB, string) {
	t.Helper()
	connection := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(t.Context(), connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	err = d.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO todos(id,title,created_at,updated_at,done_at,start_error) VALUES
 ('shadow-default','Default','2020-01-02','2020-01-02',NULL,''),
 ('shadow-override','Override','2020-01-02','2020-01-02',NULL,''),
 ('shadow-unbound','Unbound','2020-01-02','2020-01-02',NULL,''),
 ('shadow-closed','Closed','2020-01-02','2020-01-02','2020-01-03',''),
 ('shadow-failed','Failed start','2020-01-02','2020-01-02','2020-01-03','start failed');
 INSERT INTO todo_supervision(todo_id,supervisor,supervisor_source,updated_at) VALUES
 ('shadow-default','main','plan','2020-01-02'),('shadow-override','someone-else','explicit','2020-01-02');
 INSERT INTO session_tree_nodes(machine_id,session_id,parent_machine,parent_session,root_machine,root_session,depth,kind,state,max_depth,max_active_children,max_tree_active,created_at,updated_at) VALUES
 ('hub','main','','','hub','main',0,'session','active',5,8,20,'2020-01-02','2020-01-02'),
 ('assistant','pn_shadow','hub','main','hub','main',1,'project','active',5,8,20,'2020-01-02','2020-01-02'),
 ('computer','work-default','assistant','pn_shadow','hub','main',2,'session','active',5,8,20,'2020-01-02','2020-01-02'),
 ('computer','work-override','assistant','pn_shadow','hub','main',2,'session','active',5,8,20,'2020-01-02','2020-01-02');
 INSERT INTO task_links(id,task_id,kind,external_ref,role,state,source_kind,meta_json,created_at,updated_at) VALUES
 ('shadow-link-default','shadow-default','session_tree_node','computer/work-default','delivery','confirmed','binding','{"agent_history":"malformed display"}','2020-01-02','2020-01-02'),
 ('shadow-link-override','shadow-override','session_tree_node','computer/work-override','delivery','confirmed','binding','{}','2020-01-02','2020-01-02');
 INSERT INTO settings(key,value) VALUES('assistant','{"machine_id":"hub","main":"main"}') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value;`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, connection
}

func TestSupervisorShadowDatabaseReportIsReadOnly(t *testing.T) {
	d, connection := shadowDatabaseFixture(t)
	before, err := d.SupervisorShadowSnapshot(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	// Force the entire helper connection read-only as well, catching accidental
	// migrations or writes outside the snapshot's own READ ONLY transaction.
	u, err := url.Parse(connection)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("default_transaction_read_only", "on")
	u.RawQuery = q.Encode()
	readOnly, err := db.Attach(t.Context(), u.String(), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	rows, err := supervisionshadow.Report(t.Context(), readOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("report skipped an open unbound task or included a closed one: %+v", rows)
	}
	for _, row := range rows {
		switch row.TodoID {
		case "shadow-default":
			if row.Tree != "pn_shadow" || row.Stored != "main" || row.Class != "a_dispatch_default" {
				t.Fatalf("default: %+v", row)
			}
		case "shadow-override":
			if row.Tree != "pn_shadow" || row.Stored != "someone-else" || row.Class != "b_explicit_override" {
				t.Fatalf("override: %+v", row)
			}
		case "shadow-unbound", "shadow-failed":
			if row.Tree != "" || row.TreeStatus != "unbound" {
				t.Fatalf("unbound: %+v", row)
			}
		default:
			t.Fatalf("unexpected task: %+v", row)
		}
	}
	// Scoped diagnostics retain the full alias universe and have no 500/2000
	// SessionTreeListAll cap. No registration, mirror backfill or node activation ran.
	scoped, err := d.SupervisorShadowSnapshot(t.Context(), "shadow-default")
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.Tasks) != 1 || len(scoped.Nodes) != len(before.Nodes) {
		t.Fatalf("scoped ancestry: %+v", scoped)
	}
	after, err := d.SupervisorShadowSnapshot(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if !bytes.Equal(a, b) {
		t.Fatal("read-only report changed persisted state")
	}
}
