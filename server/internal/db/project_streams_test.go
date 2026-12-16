package db

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectStreamsStore(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []assistantwire.ProjectID{"alpha", "beta"} {
		if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Name: string(id), Status: "active"}, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	stream := func(id, project, name string) assistantwire.ProjectStream {
		return assistantwire.ProjectStream{ID: assistantwire.ProjectStreamID(id), ProjectID: assistantwire.ProjectID(project), Name: name,
			Status: assistantwire.ProjectStreamActive, CreatedAt: now}
	}
	first, err := store.CreateProjectStream(ctx, stream("ps_1", "alpha", "  Sidebar "))
	if err != nil || first.Name != "Sidebar" || first.SortOrder != 1 || !first.UpdatedAt.Equal(now) {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if second, err := store.CreateProjectStream(ctx, stream("ps_2", "alpha", "Permissions")); err != nil || second.SortOrder != 2 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if _, err := store.CreateProjectStream(ctx, stream("ps_3", "alpha", "SIDEBAR")); !errors.Is(err, ErrProjectStreamConflict) {
		t.Fatalf("duplicate active name = %v", err)
	}
	if _, err := store.CreateProjectStream(ctx, stream("ps_4", "missing", "X")); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing project = %v", err)
	}
	if _, err := store.CreateProjectStream(ctx, stream("ps_5", "beta", "Sidebar")); err != nil {
		t.Fatalf("same name in another project = %v", err)
	}
	archived, later := assistantwire.ProjectStreamArchived, now.Add(time.Minute)
	got, err := store.UpdateProjectStream(ctx, "alpha", "ps_1", assistantwire.ProjectStreamPatch{Status: &archived}, later)
	if err != nil || got.Status != archived || got.Name != "Sidebar" || !got.UpdatedAt.Equal(later) {
		t.Fatalf("archive = %+v, %v", got, err)
	}
	if _, err := store.UpdateProjectStream(ctx, "beta", "ps_2", assistantwire.ProjectStreamPatch{Status: &archived}, later); !errors.Is(err, ErrProjectStreamNotFound) {
		t.Fatalf("another project's stream = %v", err)
	}
	if _, err := store.CreateProjectStream(ctx, stream("ps_6", "alpha", "Sidebar")); err != nil {
		t.Fatalf("name of an archived stream = %v", err)
	}
	active := assistantwire.ProjectStreamActive
	if _, err := store.UpdateProjectStream(ctx, "alpha", "ps_1", assistantwire.ProjectStreamPatch{Status: &active}, later); !errors.Is(err, ErrProjectStreamConflict) {
		t.Fatalf("restoring onto a taken name = %v", err)
	}
	list, err := store.ListProjectStreams(ctx, "alpha")
	if err != nil || len(list) != 3 || list[0].ID != "ps_1" || list[2].ID != "ps_6" {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Issue membership: nullable, active streams only, cleared with "" and by deleting the stream.
	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_a", Title: "A", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_b", Title: "B", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_a", "ps_2"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_b", "ps_1"); !errors.Is(err, ErrProjectStreamArchived) {
		t.Fatalf("archived stream = %v", err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_b", "ps_none"); !errors.Is(err, ErrProjectStreamNotFound) {
		t.Fatalf("missing stream = %v", err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_none", "ps_2"); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing to-do = %v", err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_b", "ps_6"); err != nil {
		t.Fatal(err)
	}
	members, err := store.TodoProjectStreams(ctx)
	if err != nil || len(members) != 2 || members["todo_a"] != "ps_2" || members["todo_b"] != "ps_6" {
		t.Fatalf("members = %v, %v", members, err)
	}
	// Ordinary to-do reads and edits are unaffected by the new column.
	row, err := d.GetTodo(ctx, "todo_a")
	if err != nil || row.Title != "A" {
		t.Fatalf("todo read = %+v, %v", row, err)
	}
	title := "A2"
	if _, err := d.EditTodo(ctx, "todo_a", TodoEdit{Title: &title}, later); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTodoProjectStream(ctx, "todo_a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM project_streams WHERE id = 'ps_6'`); err != nil {
		t.Fatal(err)
	}
	if members, _ = store.TodoProjectStreams(ctx); len(members) != 0 {
		t.Fatalf("members after clear and delete = %v", members)
	}

	// The intake ledger: upserted per (project, to-do), skipping to-dos gone, removed with its to-do.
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
	if other, _ := store.ProjectIntakeWakes(ctx, "beta"); len(other) != 0 {
		t.Fatalf("another project's ledger = %v", other)
	}
	if err := d.DeleteTodo(ctx, "todo_a"); err != nil {
		t.Fatal(err)
	}
	if ledger, _ = store.ProjectIntakeWakes(ctx, "alpha"); len(ledger) != 0 {
		t.Fatalf("ledger after the to-do was deleted = %v", ledger)
	}
}
