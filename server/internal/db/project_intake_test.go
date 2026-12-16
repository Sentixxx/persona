package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectIntakeWakesStore(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	later := now.Add(time.Minute)
	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_a", Title: "A", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// The ledger is upserted per (project, to-do), skips to-dos that are gone and goes with its to-do.
	wakes := []ProjectIntakeWake{{TodoID: "todo_a", Revision: "1", WokenAt: now}, {TodoID: "todo_gone", Revision: "1", WokenAt: now}}
	if err := store.RecordProjectIntakeWakes(ctx, "alpha", wakes); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordProjectIntakeWakes(ctx, "alpha", []ProjectIntakeWake{{TodoID: "todo_a", Revision: "2", WokenAt: later}}); err != nil {
		t.Fatal(err)
	}
	ledger, err := store.ProjectIntakeWakes(ctx, "alpha")
	if err != nil || len(ledger) != 1 || ledger["todo_a"].Revision != "2" || !ledger["todo_a"].WokenAt.Equal(later) {
		t.Fatalf("ledger = %+v, %v", ledger, err)
	}
	if other, _ := store.ProjectIntakeWakes(ctx, assistantwire.ProjectID("beta")); len(other) != 0 {
		t.Fatalf("another project's ledger = %v", other)
	}
	if err := d.DeleteTodo(ctx, "todo_a"); err != nil {
		t.Fatal(err)
	}
	if ledger, _ = store.ProjectIntakeWakes(ctx, "alpha"); len(ledger) != 0 {
		t.Fatalf("ledger after the to-do was deleted = %v", ledger)
	}
}
