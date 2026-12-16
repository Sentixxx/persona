package db

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"testing"
	"time"
)

func TestTodoWatchesMigrationIsIdempotent(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	raw, err := fs.ReadFile(migrations, "migrations/manager/20261216120000_todo_watches.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos(id,title) VALUES('watch-migration','Migration')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	if _, _, err := d.BindTodoWatch(ctx, TodoWatchRow{ID: "tw_m", TodoID: "watch-migration", Kind: "mr_status", TargetKey: "k",
		Target: json.RawMessage(`{"url":"u"}`), CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := d.pool.Exec(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := d.TodoWatches(ctx, "watch-migration"); err != nil || len(got) != 1 {
		t.Fatalf("replay lost rows: %v %v", got, err)
	}
}

func TestTodoWatchLifecycle(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos(id,title) VALUES('t1','One'),('t2','Two')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	row := TodoWatchRow{ID: "tw_1", TodoID: "t1", Kind: "lark_thread", TargetKey: "oc/omt", Target: json.RawMessage(`{"chat_id":"oc"}`),
		Condition: json.RawMessage(`{"on":["reply"]}`), CreatedBy: "conv", CreatedAt: at}
	w, created, err := d.BindTodoWatch(ctx, row)
	if err != nil || !created || w.Status != TodoWatchActive || w.Version != 1 || string(w.Cursor) != "{}" || w.Pending != nil {
		t.Fatalf("bind %+v %v %v", w, created, err)
	}
	if _, _, err := d.BindTodoWatch(ctx, TodoWatchRow{ID: "tw_x", TodoID: "missing", Kind: "k", TargetKey: "k", CreatedAt: at}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing task: %v", err)
	}
	// Another task may bind the same target: bindings are per task.
	if _, created, err := d.BindTodoWatch(ctx, TodoWatchRow{ID: "tw_2", TodoID: "t2", Kind: row.Kind, TargetKey: row.TargetKey, Target: row.Target, CreatedAt: at}); err != nil || !created {
		t.Fatalf("second task: %v %v", created, err)
	}
	ok, err := d.AdvanceTodoWatch(ctx, TodoWatchAdvance{ID: "tw_1", Version: 1, Cursor: json.RawMessage(`{"since":"x"}`),
		Pending: json.RawMessage(`{"key":"e1"}`), CheckedAt: at.Add(time.Minute), Fired: true})
	if err != nil || !ok {
		t.Fatalf("advance: %v %v", ok, err)
	}
	if ok, err := d.AdvanceTodoWatch(ctx, TodoWatchAdvance{ID: "tw_1", Version: 1, CheckedAt: at.Add(2 * time.Minute), Fired: true}); err != nil || ok {
		t.Fatalf("a stale version advanced: %v %v", ok, err)
	}
	got, err := d.TodoWatch(ctx, "t1", "tw_1")
	if err != nil || got.Version != 2 || got.Fires != 1 || got.FiredAt == nil || string(got.Pending) != `{"key": "e1"}` || got.CheckedAt == nil {
		t.Fatalf("after advance %+v %v (pending %s)", got, err, got.Pending)
	}
	// Rebinding an active target keeps the cursor and takes the new condition.
	again, created, err := d.BindTodoWatch(ctx, TodoWatchRow{ID: "tw_new", TodoID: "t1", Kind: row.Kind, TargetKey: row.TargetKey,
		Target: row.Target, Condition: json.RawMessage(`{}`), CreatedAt: at.Add(time.Hour)})
	if err != nil || created || again.ID != "tw_1" || string(again.Cursor) != `{"since": "x"}` || string(again.Condition) != "{}" {
		t.Fatalf("rebind %+v %v %v", again, created, err)
	}
	active, err := d.ActiveTodoWatches(ctx, 10)
	if err != nil || len(active) != 2 || active[0].ID != "tw_2" {
		t.Fatalf("active (never checked first) %+v %v", active, err)
	}
	if ok, err := d.EndTodoWatch(ctx, "t2", "tw_1", 0, "wrong task", at); err != nil || ok {
		t.Fatalf("ended another task's watch: %v %v", ok, err)
	}
	if ok, err := d.EndTodoWatch(ctx, "t1", "tw_1", 0, "unbound", at); err != nil || !ok {
		t.Fatalf("end: %v %v", ok, err)
	}
	if ok, err := d.AdvanceTodoWatch(ctx, TodoWatchAdvance{ID: "tw_1", Version: again.Version + 1, CheckedAt: at}); err != nil || ok {
		t.Fatalf("an ended watch advanced: %v %v", ok, err)
	}
	// Rebinding an ended target restarts it from a fresh baseline.
	restarted, created, err := d.BindTodoWatch(ctx, TodoWatchRow{ID: "tw_r", TodoID: "t1", Kind: row.Kind, TargetKey: row.TargetKey,
		Target: row.Target, CreatedAt: at.Add(2 * time.Hour)})
	if err != nil || !created || restarted.ID != "tw_1" || restarted.Status != TodoWatchActive || string(restarted.Cursor) != "{}" ||
		restarted.Pending != nil || restarted.CheckedAt != nil || !restarted.CreatedAt.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("restart %+v %v %v", restarted, created, err)
	}
	// Deleting the task deletes its watches.
	if _, err := d.pool.Exec(ctx, `DELETE FROM todos WHERE id='t1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TodoWatch(ctx, "t1", "tw_1"); !errors.Is(err, ErrTodoWatchNotFound) {
		t.Fatalf("cascade: %v", err)
	}
}
