package db

import (
	"bytes"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigrateTaskLinks(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/manager/*_task_links.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("task_links manager migration: files = %v, err = %v", files, err)
	}
	version, err := migrationVersion(path.Base(files[0]))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('existing-task', 'Existing task')`); err != nil {
		t.Fatal(err)
	}
	const readTodo = `SELECT to_jsonb(todos) FROM todos WHERE id = 'existing-task'`
	var before, after []byte
	if err := d.pool.QueryRow(ctx, readTodo).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= version }, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, readTodo).Scan(&after); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing task changed after upgrade: before = %s, after = %s, err = %v", before, after, err)
	}

	var defaults []string
	var emptyMetadata bool
	err = d.pool.QueryRow(ctx, `INSERT INTO task_links (id, task_id, kind, external_ref, created_at, updated_at)
		VALUES ('link', 'existing-task', 'artifact', 'result', now(), now())
		RETURNING ARRAY[source_extension, role, delivery_state, label, url], meta_json = '{}'::jsonb`).Scan(&defaults, &emptyMetadata)
	if err != nil || !slices.Equal(defaults, []string{"", "reference", "", "", ""}) || !emptyMetadata {
		t.Fatalf("task link defaults: values = %q, empty metadata = %v, err = %v", defaults, emptyMetadata, err)
	}

	for _, tc := range []struct {
		name                                                         string
		id, taskID, kind, externalRef, role, deliveryState, sqlState string
	}{
		{"duplicate ID", "link", "existing-task", "artifact", "other-result", "reference", "", "23505"},
		{"duplicate association", "other-link", "existing-task", "artifact", "result", "delivery", "", "23505"},
		{"missing task", "other-link", "missing-task", "artifact", "other-result", "reference", "", "23503"},
		{"empty kind", "other-link", "existing-task", "", "other-result", "reference", "", "23514"},
		{"invalid role", "other-link", "existing-task", "artifact", "other-result", "other", "", "23514"},
		{"reference with delivery state", "other-link", "existing-task", "artifact", "other-result", "reference", "accepted", "23514"},
		{"context with delivery state", "other-link", "existing-task", "artifact", "other-result", "context", "accepted", "23514"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.pool.Exec(t.Context(), `INSERT INTO task_links (id, task_id, kind, external_ref, role, delivery_state, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, now(), now())`, tc.id, tc.taskID, tc.kind, tc.externalRef, tc.role, tc.deliveryState)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.sqlState {
				t.Fatalf("insert error = %v, want SQLSTATE %s", err, tc.sqlState)
			}
		})
	}
	var index string
	err = d.pool.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema()
		AND tablename = 'task_links' AND indexname = 'idx_task_links_reverse'`).Scan(&index)
	if err != nil || !strings.HasSuffix(index, " USING btree (kind, external_ref)") {
		t.Fatalf("reverse index = %q, err = %v", index, err)
	}
}
