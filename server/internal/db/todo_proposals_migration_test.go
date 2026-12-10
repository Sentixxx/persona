package db

import (
	"io/fs"
	"testing"
)

func TestMigrateTodoProposalsIsIdempotent(t *testing.T) {
	const version = 20261210170000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos(id,title) VALUES('proposal-migration','Migration');INSERT INTO criterion_observations(todo_id,criterion_id,artifact_key,observed_state,head_oid,observed_at,version_changed_at)VALUES('proposal-migration','crit_old','pr','merged','a','2026-12-10 12:00:00Z','1970-01-01')`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := fs.ReadFile(migrations, "migrations/manager/20261210170000_todo_close_proposals.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE criterion_observations SET observed_at='2026-12-11' WHERE todo_id='proposal-migration'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := d.pool.Exec(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	var same bool
	if err := d.pool.QueryRow(ctx, `SELECT state_changed_at='2026-12-10 12:00:00Z'::timestamptz FROM criterion_observations WHERE todo_id='proposal-migration'`).Scan(&same); err != nil || !same {
		t.Fatalf("migration refreshed old evidence: %v %v", same, err)
	}
}

// The previous manager binary must keep writing observations during an upgrade.
func TestCriterionStateClockSupportsLegacyWriters(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos(id,title)VALUES('legacy-clock','Clock');
 INSERT INTO criterion_observations(todo_id,criterion_id,artifact_key,observed_state,head_oid,observed_at,version_changed_at)
 VALUES('legacy-clock','crit','pr','open','a','2026-12-10','1970-01-01');
 UPDATE criterion_observations SET observed_state='merged',observed_at='2026-12-11' WHERE todo_id='legacy-clock';
 UPDATE criterion_observations SET observed_at='2026-12-12' WHERE todo_id='legacy-clock'`); err != nil {
		t.Fatal(err)
	}
	var semantic, collection string
	if err := d.pool.QueryRow(ctx, `SELECT state_changed_at::date::text,observed_at::date::text FROM criterion_observations WHERE todo_id='legacy-clock'`).Scan(&semantic, &collection); err != nil {
		t.Fatal(err)
	}
	if semantic != "2026-12-11" || collection != "2026-12-12" {
		t.Fatalf("poll refreshed semantic proof: %s %s", semantic, collection)
	}
}
