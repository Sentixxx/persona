package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTaskLinkCRUD(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	store := d.TaskLinks()
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	want := TaskLinkRow{
		ID: "link", TaskID: "task", Kind: "artifact", ExternalRef: "result",
		TaskLinkAttributes: TaskLinkAttributes{
			SourceExtension: "example", Role: TaskLinkDelivery(), DeliveryState: "awaiting-review",
			Label: "Report", URL: "https://example.org/results/report",
			MetaJSON: json.RawMessage(`{"summary": {"ready": true}}`),
		},
		CreatedAt: at, UpdatedAt: at,
	}
	got, err := store.CreateLink(ctx, want)
	requireTaskLinkRow(t, got, err, want)
	got, err = store.GetLink(ctx, want.ID)
	requireTaskLinkRow(t, got, err, want)

	attributes := TaskLinkAttributes{SourceExtension: "reporting", Role: TaskLinkContext(), Label: "Background"}
	want.TaskLinkAttributes = attributes
	want.MetaJSON = json.RawMessage(`{}`)
	want.UpdatedAt = at.Add(time.Minute)
	got, err = store.UpdateLink(ctx, want.TaskID, want.ID, attributes, want.UpdatedAt)
	requireTaskLinkRow(t, got, err, want)
	got, err = store.GetLink(ctx, want.ID)
	requireTaskLinkRow(t, got, err, want)

	if err := store.DeleteLink(ctx, want.TaskID, want.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetLink(ctx, want.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("get removed link: %v", err)
	}
	if _, err := store.UpdateLink(ctx, want.TaskID, want.ID, attributes, at); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("update removed link: %v", err)
	}
	if err := store.DeleteLink(ctx, want.TaskID, want.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("delete removed link: %v", err)
	}
	if _, err := d.GetTodo(ctx, want.TaskID); err != nil {
		t.Fatalf("task after deleting its link: %v", err)
	}
}

func TestTaskLinkLookupsAndCascade(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "first", "second", "third")
	store := d.TaskLinks()
	at := time.Now().UTC()
	for _, fixture := range []struct {
		id, taskID, kind, externalRef string
		role                          TaskLinkRole
	}{
		{"a", "first", "artifact", "shared", TaskLinkDelivery()},
		{"b", "second", "artifact", "shared", TaskLinkReference()},
		{"c", "third", "artifact", "shared", TaskLinkContext()},
		{"d", "first", "document", "shared", TaskLinkReference()},
		{"e", "first", "artifact", "other", TaskLinkContext()},
	} {
		link := TaskLinkRow{
			ID: fixture.id, TaskID: fixture.taskID, Kind: fixture.kind, ExternalRef: fixture.externalRef,
			TaskLinkAttributes: TaskLinkAttributes{Role: fixture.role}, CreatedAt: at, UpdatedAt: at,
		}
		got, err := store.CreateLink(ctx, link)
		if err != nil || string(got.MetaJSON) != "{}" {
			t.Fatalf("create link %s: metadata = %s, err = %v", fixture.id, got.MetaJSON, err)
		}
	}

	delivery, reference, background := TaskLinkDelivery(), TaskLinkReference(), TaskLinkContext()
	for _, tc := range []struct {
		name             string
		role             *TaskLinkRole
		forward, reverse []string
	}{
		{"all", nil, []string{"a", "d", "e"}, []string{"a", "b", "c"}},
		{"delivery", &delivery, []string{"a"}, []string{"a"}},
		{"reference", &reference, []string{"d"}, []string{"b"}},
		{"context", &background, []string{"e"}, []string{"c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			links, err := store.ListForTask(t.Context(), "first", tc.role)
			requireTaskLinkIDs(t, links, err, tc.forward...)
			links, err = store.ListForExternalRef(t.Context(), "artifact", "shared", tc.role)
			requireTaskLinkIDs(t, links, err, tc.reverse...)
		})
	}

	if err := d.DeleteTodo(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	links, err := store.ListForTask(ctx, "first", nil)
	requireTaskLinkIDs(t, links, err)
	links, err = store.ListForExternalRef(ctx, "artifact", "shared", nil)
	requireTaskLinkIDs(t, links, err, "b", "c")
	links, err = store.ListForExternalRef(ctx, "artifact", "shared", &delivery)
	requireTaskLinkIDs(t, links, err)
}

func TestTaskLinkRejectsInvalidRoles(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	store := d.TaskLinks()
	at := time.Now().UTC()
	link := TaskLinkRow{ID: "link", TaskID: "task", Kind: "artifact", ExternalRef: "result", CreatedAt: at, UpdatedAt: at}
	link.Role = TaskLinkReference()
	if _, err := store.CreateLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "Delivery", "other"} {
		role := TaskLinkRole{name: name}
		invalid := link
		invalid.Role = role
		if _, err := store.CreateLink(ctx, invalid); !errors.Is(err, ErrInvalidTaskLinkRole) {
			t.Errorf("create with role %q: %v", name, err)
		}
		if _, err := store.UpdateLink(ctx, link.TaskID, link.ID, invalid.TaskLinkAttributes, at); !errors.Is(err, ErrInvalidTaskLinkRole) {
			t.Errorf("update with role %q: %v", name, err)
		}
		if _, err := store.ListForTask(ctx, link.TaskID, &role); !errors.Is(err, ErrInvalidTaskLinkRole) {
			t.Errorf("list by task with role %q: %v", name, err)
		}
		if _, err := store.ListForExternalRef(ctx, link.Kind, link.ExternalRef, &role); !errors.Is(err, ErrInvalidTaskLinkRole) {
			t.Errorf("list by external reference with role %q: %v", name, err)
		}
	}
	got, err := store.GetLink(ctx, link.ID)
	if err != nil || got.Role != TaskLinkReference() {
		t.Fatalf("role after rejected writes = %q, err = %v", got.Role.name, err)
	}
}

func TestTaskLinkStoreUsesCallerTransaction(t *testing.T) {
	d := openStrictSingleConnDB(t, ManagerSet)
	ctx := t.Context()
	at := time.Now().UTC()
	abort := errors.New("abort link transaction")
	err := d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := CreateTodoTx(ctx, tx, TodoRow{ID: "task", Title: "Task", CreatedAt: at, UpdatedAt: at}); err != nil {
			return err
		}
		store := TaskLinksTx(tx)
		link := TaskLinkRow{ID: "link", TaskID: "task", Kind: "artifact", ExternalRef: "result", CreatedAt: at, UpdatedAt: at}
		link.Role = TaskLinkReference()
		if _, err := store.CreateLink(ctx, link); err != nil {
			return err
		}
		links, err := store.ListForTask(ctx, link.TaskID, nil)
		if err != nil {
			return err
		}
		if len(links) != 1 || links[0].ID != link.ID {
			return fmt.Errorf("links inside transaction = %+v", links)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("transaction error = %v, want %v", err, abort)
	}
	if _, err := d.TaskLinks().GetLink(ctx, "link"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("link after rollback: %v", err)
	}
	if _, err := d.GetTodo(ctx, "task"); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("task after rollback: %v", err)
	}
}

func createLinkTestTodos(t *testing.T, d *DB, ids ...string) {
	t.Helper()
	at := time.Now().UTC()
	for _, id := range ids {
		if err := d.CreateTodo(t.Context(), TodoRow{ID: id, Title: "Task", CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
}

func requireTaskLinkRow(t *testing.T, got TaskLinkRow, err error, want TaskLinkRow) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	got.CreatedAt, got.UpdatedAt = got.CreatedAt.UTC(), got.UpdatedAt.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("link = %+v, want %+v", got, want)
	}
}

func requireTaskLinkIDs(t *testing.T, links []TaskLinkRow, err error, want ...string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, link := range links {
		ids = append(ids, link.ID)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("link IDs = %v, want %v", ids, want)
	}
}
