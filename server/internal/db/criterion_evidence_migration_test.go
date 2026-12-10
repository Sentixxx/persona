package db

import (
	"io/fs"
	"testing"
)

func TestMigrateCriterionIDsIsIdempotent(t *testing.T) {
	const version = 20261210160000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos(id,title) VALUES('old','Old'),('empty','Empty'); INSERT INTO todo_supervision(todo_id,supervisor,done_when,criteria) VALUES('old','main','["build","test"]','[{"criterion":"build","state":"met","evidence":"PASS"},{"criterion":"test","state":"pending","id":"crit_existing"}]'),('empty','main','["ship"]','[]')`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var raw string
		if err := d.pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('id',todo_id,'criteria',criteria) ORDER BY todo_id)::text FROM todo_supervision`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := snapshot()
	sql, err := fs.ReadFile(migrations, "migrations/manager/20261210160000_criterion_evidence.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	if snapshot() != before {
		t.Fatal("migration not idempotent")
	}
	var id, state, proof string
	if err := d.pool.QueryRow(ctx, `SELECT criteria->0->>'id',criteria->0->>'state',criteria->0->>'evidence' FROM todo_supervision WHERE todo_id='old'`).Scan(&id, &state, &proof); err != nil {
		t.Fatal(err)
	}
	if id != criterionID("build") || state != "met" || proof != "PASS" {
		t.Fatalf("lost legacy criterion: %s %s %s", id, state, proof)
	}
	if err := d.pool.QueryRow(ctx, `SELECT criteria->1->>'id' FROM todo_supervision WHERE todo_id='old'`).Scan(&id); err != nil || id != "crit_existing" {
		t.Fatalf("existing id overwritten: %s %v", id, err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT criteria->0->>'id' FROM todo_supervision WHERE todo_id='empty'`).Scan(&id); err != nil || id != criterionID("ship") {
		t.Fatalf("legacy text not migrated: %s %v", id, err)
	}
}
