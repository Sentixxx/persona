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
	"github.com/nwverse/persona/server/internal/proto"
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
	if want.State == "" {
		want.State = "confirmed"
	}
	if want.SourceKind == "" {
		want.SourceKind = "manual"
		if want.Kind == sessionTreeTodoLinkKind {
			want.SourceKind = "binding"
		}
	}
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

func TestTaskLinkTombstoneSurvivesStoreRestart(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	link := TaskLinkRow{ID: "match", TaskID: "task", Kind: "inbox_item", ExternalRef: "inbox:item",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkReference(), SourceKind: "judge", Confidence: "high"},
		CreatedAt:          at, UpdatedAt: at}
	store := d.TaskLinks()
	suggested, err := store.CreateLink(ctx, link)
	if err != nil || suggested.State != "suggested" {
		t.Fatalf("suggested link = %+v, err = %v", suggested, err)
	}
	if allowed, err := store.AllowsAutomation(ctx, link.TaskID, link.Kind, link.ExternalRef); err != nil || allowed {
		t.Fatalf("suggested automation = %v, %v", allowed, err)
	}
	rejected, err := store.RejectLink(ctx, link.TaskID, link.ID, at.Add(time.Minute))
	if err != nil || rejected.State != "rejected" || rejected.RejectedAt == nil {
		t.Fatalf("rejected link = %+v, err = %v", rejected, err)
	}
	repeated, err := store.RejectLink(ctx, link.TaskID, link.ID, at.Add(2*time.Minute))
	if err != nil || repeated.RejectedAt == nil || !repeated.RejectedAt.Equal(*rejected.RejectedAt) {
		t.Fatalf("repeated rejection = %+v, err = %v", repeated, err)
	}

	// A new pool observes the persisted tombstone; no in-memory decision cache is involved.
	other := connectTestDB(t)
	store = other.TaskLinks()
	for _, source := range []string{"judge", "url", "forward"} {
		link.SourceKind, link.ID, link.UpdatedAt = source, "retry-"+source, at.Add(3*time.Minute)
		if _, err := store.CreateLink(ctx, link); !errors.Is(err, ErrTaskLinkTombstone) {
			t.Fatalf("%s re-link = %v, want tombstone refusal", source, err)
		}
	}
	persisted, err := store.Lookup(ctx, link.TaskID, link.Kind, link.ExternalRef)
	if err != nil || persisted.State != "rejected" || persisted.SourceKind != "manual" ||
		persisted.RejectedAt == nil || !persisted.RejectedAt.Equal(*rejected.RejectedAt) || !persisted.UpdatedAt.Equal(rejected.UpdatedAt) {
		t.Fatalf("automatic retry changed tombstone: %+v, err = %v", persisted, err)
	}
	if _, err := store.GetLink(ctx, rejected.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetLink exposes tombstone: %v", err)
	}
	if _, err := store.UpdateLink(ctx, link.TaskID, rejected.ID, link.TaskLinkAttributes, at); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("UpdateLink exposes tombstone: %v", err)
	}
	rows, err := store.ListForTask(ctx, link.TaskID, nil)
	requireTaskLinkIDs(t, rows, err)
	rows, err = store.ListForExternalRef(ctx, link.Kind, link.ExternalRef, nil)
	requireTaskLinkIDs(t, rows, err)
	if allowed, err := store.AllowsAutomation(ctx, link.TaskID, link.Kind, link.ExternalRef); err != nil || allowed {
		t.Fatalf("rejected automation = %v, %v", allowed, err)
	}

	link.ID, link.SourceKind = "owner-retry", "manual"
	revived, err := store.CreateLink(ctx, link)
	if err != nil || revived.ID != rejected.ID || revived.State != "confirmed" || revived.SourceKind != "manual" ||
		revived.RejectedAt != nil || !revived.CreatedAt.Equal(suggested.CreatedAt) {
		t.Fatalf("owner revival = %+v, err = %v", revived, err)
	}
	if allowed, err := store.AllowsAutomation(ctx, link.TaskID, link.Kind, link.ExternalRef); err != nil || !allowed {
		t.Fatalf("confirmed automation = %v, %v", allowed, err)
	}
	for _, source := range []string{"judge", "url", "forward"} {
		link.SourceKind, link.Label = source, "automatic overwrite"
		preserved, err := store.UpsertLink(ctx, link)
		if err != nil || preserved.State != "confirmed" || preserved.SourceKind != "manual" || preserved.Label != revived.Label {
			t.Fatalf("%s changed confirmed link: %+v, err = %v", source, preserved, err)
		}
	}
}

func TestTaskLinkOwnerConfirmAndBinding(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	at := time.Now().UTC()
	store := d.TaskLinks()
	link, err := store.CreateLink(ctx, TaskLinkRow{ID: "binding", TaskID: "task", Kind: sessionTreeTodoLinkKind, ExternalRef: "computer/session",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkDelivery()}, CreatedAt: at, UpdatedAt: at})
	if err != nil || link.State != "confirmed" || link.SourceKind != "binding" {
		t.Fatalf("binding = %+v, err = %v", link, err)
	}
	if err := store.DeleteLink(ctx, link.TaskID, link.ID); err != nil {
		t.Fatal(err)
	}
	confirmed, err := store.ConfirmLink(ctx, link.TaskID, link.ID, at.Add(time.Minute))
	if err != nil || confirmed.State != "confirmed" || confirmed.SourceKind != "manual" || confirmed.RejectedAt != nil {
		t.Fatalf("confirmed binding = %+v, err = %v", confirmed, err)
	}
}

func TestTaskLinkGraphRejectionAndRevival(t *testing.T) {
	for _, kind := range []string{"artifact", sessionTreeTodoLinkKind} {
		t.Run(kind, func(t *testing.T) {
			d := open(t)
			ctx := t.Context()
			createLinkTestTodos(t, d, "task")
			at := time.Now().UTC()
			store := d.TaskLinks()
			link, err := store.CreateLink(ctx, TaskLinkRow{ID: "link", TaskID: "task", Kind: kind, ExternalRef: "computer/session",
				TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkReference()}, CreatedAt: at, UpdatedAt: at})
			if err != nil {
				t.Fatal(err)
			}
			check := func(want int) {
				t.Helper()
				var count int
				if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE meta->>'link_id' = $1`, link.ID).Scan(&count); err != nil || count != want {
					t.Fatalf("graph links = %d, want %d, err = %v", count, want, err)
				}
			}
			check(1)
			if _, err := store.RejectLink(ctx, link.TaskID, link.ID, at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			check(0)
			if _, err := store.ConfirmLink(ctx, link.TaskID, link.ID, at.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			check(1)
			if err := store.DeleteLink(ctx, link.TaskID, link.ID); err != nil {
				t.Fatal(err)
			}
			check(0)
		})
	}
}

func TestTaskLinkSessionNodeRoleChangeReplacesGraphEdge(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	at := time.Now().UTC()
	store := d.TaskLinks()
	link, err := store.CreateLink(ctx, TaskLinkRow{ID: "role-change", TaskID: "task", Kind: sessionTreeTodoLinkKind, ExternalRef: "computer/session",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkDelivery()}, CreatedAt: at, UpdatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role       TaskLinkRole
		kind, todo string
	}{
		{TaskLinkDelivery(), "works_on", "task"},
		{TaskLinkReference(), "attached_to", ""},
		{TaskLinkContext(), "attached_to", ""},
		{TaskLinkDelivery(), "works_on", "task"},
	} {
		if _, err := store.UpdateLink(ctx, "task", link.ID, TaskLinkAttributes{Role: tc.role}, at); err != nil {
			t.Fatal(err)
		}
		if tc.role == TaskLinkDelivery() {
			// Restoring execution is an explicit lifecycle action; changing
			// annotations or the role alone must preserve a recorded release.
			if _, err := store.ConfirmLink(ctx, "task", link.ID, at); err != nil {
				t.Fatal(err)
			}
		}
		var kinds []string
		if err := d.pool.QueryRow(ctx, `SELECT coalesce(array_agg(kind ORDER BY kind), '{}') FROM connections
			WHERE meta->>'link_id' = $1`, link.ID).Scan(&kinds); err != nil || !slices.Equal(kinds, []string{tc.kind}) {
			t.Fatalf("role %s left stale graph edges: %v, err=%v", tc.role.String(), kinds, err)
		}
		node, err := d.SessionTreeGet(ctx, "computer", "session")
		if err != nil || node == nil || node.TodoID != tc.todo {
			t.Fatalf("role %s execution projection = %+v, err=%v", tc.role.String(), node, err)
		}
		assertTodoNodeBindings(t, d)
	}
}

func TestTaskLinkSessionTreeGraphWriterRespectsTombstone(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "computer", SessionID: "session", TodoID: "task", Title: "Work",
	}); err != nil {
		t.Fatal(err)
	}
	store := d.TaskLinks()
	link, err := store.Lookup(ctx, "task", sessionTreeTodoLinkKind, SessionTreeTodoLinkRef("computer", "session"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RejectLink(ctx, link.TaskID, link.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return syncSessionTreeTodoLinkGraphTx(ctx, tx, "computer", "session", "task", "Refresh")
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE kind = 'works_on'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("session-tree writer recreated rejected edge: count=%d, err=%v", count, err)
	}
	// A root registration is also a refresh, not an explicit owner revival.
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "computer", SessionID: "session", TodoID: "task", Title: "Refresh",
	}); err != nil {
		t.Fatal(err)
	}
	link, err = store.GetLinkIncludingRejected(ctx, link.ID)
	if err != nil || link.State != "rejected" {
		t.Fatalf("root registration revived tombstone: %+v, err=%v", link, err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE kind = 'works_on'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("root registration recreated rejected edge: count=%d, err=%v", count, err)
	}
}

func TestTaskLinkGovernanceAndGraphRollbackTogether(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "task")
	at := time.Now().UTC()
	store := d.TaskLinks()
	link, err := store.CreateLink(ctx, TaskLinkRow{ID: "link", TaskID: "task", Kind: "artifact", ExternalRef: "report",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkReference()}, CreatedAt: at, UpdatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	abort := errors.New("abort governed link write")
	for _, reject := range []bool{true, false} {
		if !reject {
			if _, err := store.RejectLink(ctx, link.TaskID, link.ID, at); err != nil {
				t.Fatal(err)
			}
		}
		err := d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if reject {
				_, err = TaskLinksTx(tx).RejectLink(ctx, link.TaskID, link.ID, at)
			} else {
				_, err = TaskLinksTx(tx).ConfirmLink(ctx, link.TaskID, link.ID, at)
			}
			if err != nil {
				return err
			}
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM connections WHERE meta->>'link_id' = $1`, link.ID).Scan(&count); err != nil {
				return err
			}
			if (count == 0) != reject {
				return fmt.Errorf("graph not updated inside transaction: count=%d, reject=%v", count, reject)
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatalf("rollback error = %v", err)
		}
		persisted, err := store.GetLinkIncludingRejected(ctx, link.ID)
		if err != nil || (persisted.State == "confirmed") != reject {
			t.Fatalf("governance escaped rollback: %+v, err=%v", persisted, err)
		}
		var count int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE meta->>'link_id' = $1`, link.ID).Scan(&count); err != nil || (count == 1) != reject {
			t.Fatalf("graph escaped rollback: count=%d, reject=%v, err=%v", count, reject, err)
		}
	}
}

func TestTaskLinkProjectInboxTodoHidesRejected(t *testing.T) {
	for _, match := range []struct {
		name, kind, ref, linkURL, lookupURL string
	}{
		{"item ID", "inbox_item", "item", "", ""},
		{"external URL", "artifact", "https://example.org/items/1", "", "https://example.org/items/1"},
		{"link URL", "artifact", "report", "https://example.org/items/1", "https://example.org/items/1"},
	} {
		for _, source := range []string{"manual", "judge"} {
			t.Run(match.name+"/"+source, func(t *testing.T) {
				d := open(t)
				ctx := t.Context()
				createLinkTestTodos(t, d, "a", "b")
				at := time.Now().UTC()
				store := d.TaskLinks()
				link, err := store.CreateLink(ctx, TaskLinkRow{
					ID: "first", TaskID: "a", Kind: match.kind, ExternalRef: match.ref,
					TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkReference(), SourceKind: source, URL: match.linkURL},
					CreatedAt:          at, UpdatedAt: at,
				})
				if err != nil {
					t.Fatal(err)
				}
				check := func(want string) {
					t.Helper()
					if got, err := d.ProjectInboxTodo(ctx, "item", match.lookupURL); err != nil || got != want {
						t.Fatalf("project to-do = %q, want %q, err = %v", got, want, err)
					}
				}
				check("a")
				if _, err := store.RejectLink(ctx, link.TaskID, link.ID, at.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				check("")
				other := link
				other.ID, other.TaskID = "second", "b"
				if _, err := store.CreateLink(ctx, other); err != nil {
					t.Fatal(err)
				}
				// A rejected earlier ID must not mask a later visible association.
				check("b")
				if _, err := store.ConfirmLink(ctx, link.TaskID, link.ID, at.Add(2*time.Minute)); err != nil {
					t.Fatal(err)
				}
				check("a")
			})
		}
	}
}

func TestTaskLinkProjectInboxTodoPreservesTodoSource(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC()
	if err := d.CreateTodo(ctx, TodoRow{ID: "task", Title: "Task", InboxItem: "item", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	link, err := d.TaskLinks().CreateLink(ctx, TaskLinkRow{
		ID: "link", TaskID: "task", Kind: "inbox_item", ExternalRef: "item",
		TaskLinkAttributes: TaskLinkAttributes{Role: TaskLinkReference()}, CreatedAt: at, UpdatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.TaskLinks().RejectLink(ctx, link.TaskID, link.ID, at); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ProjectInboxTodo(ctx, "item", ""); err != nil || got != "task" {
		t.Fatalf("independent to-do source lost: got = %q, err = %v", got, err)
	}
}
