package db

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Core made the NodeGraph tables before upstream's files existed; 20261207162320_nodegraph_reconcile.sql brings them
// to upstream's schema. A core database migrated before upstream's files arrived (they run after everything else
// there) and a fresh one (core's files sort first) must both end up with the tables upstream's two files alone make.
func TestNodeGraphReconcileMatchesUpstream(t *testing.T) {
	ctx := t.Context()
	const (
		upstreamL0   = "20261206100000_nodegraph_l0.sql"
		upstreamJSON = "20261207044519_nodegraph_json_checks.sql"
		reconcile    = 20261207162320
		l0Version    = 20261206100000
		jsonVersion  = 20261207044519
	)

	// The reference: only upstream's two files, on an empty database.
	upstream := attachFresh(t)
	for _, name := range []string{upstreamL0, upstreamJSON} {
		sql, err := fs.ReadFile(migrations, "migrations/manager/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := upstream.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	want := nodeGraphSchema(t, upstream)
	if len(want) < 40 {
		t.Fatalf("upstream schema has %d entries: the catalog query found too little", len(want))
	}

	// A live core database: core's files ran, upstream's and the reconcile had not, and it holds a signal without a
	// destination (one from its sender, one from nowhere) that upstream's NOT NULL refuses.
	live := attachFresh(t)
	before := func(v int64) bool { return v != l0Version && v != jsonVersion && v != reconcile }
	if err := live.migrateFrom(ctx, buildOf(t, before, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := live.pool.Exec(ctx, `
		INSERT INTO nodes (node_id, kind, entity_id) VALUES ('todo::a', 'todo', 'a');
		INSERT INTO nodegraph_signals (id, kind, src_node_id, deliver_at, idempotency_key, created_at, updated_at)
			VALUES ('from-sender', 'retry_due', 'todo::a', now(), 'k1', now(), now()),
			       ('from-nowhere', 'retry_due', NULL, now(), 'k2', now(), now())`); err != nil {
		t.Fatal(err)
	}
	if err := live.migrateFrom(ctx, migrationsFS()); err != nil {
		t.Fatal(err)
	}
	if got := nodeGraphSchema(t, live); !slices.Equal(got, want) {
		t.Errorf("live core database after the reconcile differs from upstream's schema:\n%s", schemaDiff(got, want))
	}
	var dsts []string
	if err := pgx.BeginFunc(ctx, live.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id || '>' || dst_node_id FROM nodegraph_signals ORDER BY id`)
		if err != nil {
			return err
		}
		dsts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dsts, []string{"from-sender>todo::a"}) {
		t.Errorf("signals after the reconcile = %v, want the sender's addressed to itself and the other gone", dsts)
	}

	// A fresh database runs every file in name order.
	fresh := attachFresh(t)
	if err := fresh.migrateFrom(ctx, migrationsFS()); err != nil {
		t.Fatal(err)
	}
	if got := nodeGraphSchema(t, fresh); !slices.Equal(got, want) {
		t.Errorf("fresh database differs from upstream's schema:\n%s", schemaDiff(got, want))
	}
}

func attachFresh(t *testing.T) *DB {
	t.Helper()
	d, err := Attach(t.Context(), freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

// migrationsFS is the build's own migrations, as migrate runs them.
func migrationsFS() fs.FS { return migrations }

// nodeGraphSchema is a sorted description of the three NodeGraph tables: columns (type, nullability, default),
// constraints (definition and whether validated), indexes and column comments.
func nodeGraphSchema(t *testing.T, d *DB) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows, err := d.pool.Query(ctx, `
		SELECT 'column ' || c.table_name || '.' || c.column_name || ' ' || c.data_type || ' null=' || c.is_nullable ||
			' default=' || coalesce(c.column_default, '')
		FROM information_schema.columns c
		WHERE c.table_schema = current_schema() AND c.table_name IN ('nodes', 'connections', 'nodegraph_signals')
		UNION ALL
		SELECT 'constraint ' || conrelid::regclass::text || '.' || conname || ' ' || pg_get_constraintdef(oid) ||
			' validated=' || convalidated
		FROM pg_constraint
		WHERE conrelid IN ('nodes'::regclass, 'connections'::regclass, 'nodegraph_signals'::regclass)
		UNION ALL
		SELECT 'index ' || indexdef FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename IN ('nodes', 'connections', 'nodegraph_signals')
		UNION ALL
		SELECT 'comment ' || c.relname || '.' || a.attname || ' ' || d.description
		FROM pg_description d
		JOIN pg_class c ON c.oid = d.objoid
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.objsubid
		WHERE c.relname IN ('nodes', 'connections', 'nodegraph_signals')
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func schemaDiff(got, want []string) string {
	var s string
	for _, g := range got {
		if !slices.Contains(want, g) {
			s += "  extra:   " + g + "\n"
		}
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			s += "  missing: " + w + "\n"
		}
	}
	return s
}
