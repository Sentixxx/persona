package conversationhistory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// logicalIndexFixture is the same physical-to-logical mapping shape as the manager's cached index. The lookup
// counts calls so a history page cannot silently degrade into one database read per row.
type logicalIndexFixture struct {
	convs map[[2]string]*db.LogicalConversation
	err   error
	calls int
}

func (f *logicalIndexFixture) lookup(machine, session string) (*db.LogicalConversation, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.convs[[2]string{machine, session}], nil
}

func logicalFixtureConversation(machine, id string, updated time.Time, deleted bool) *db.LogicalConversation {
	var c db.LogicalConversation
	c.MachineID, c.SessionID, c.UpdatedAt, c.Deleted = machine, id, updated, deleted
	return &c
}

func historyCallFor(rows []sessionhistory.Row) CallFunc {
	return func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*sessionhistory.Answer)
		ans.Rows = rows
		ans.Complete = true
		return nil
	}
}

func TestStoredOnlyConversationsKeepMachineAndVisibilityChecks(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	root := logicalFixtureConversation("server", "root", now, false)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"server", "private"}: root,
	}}
	copies := &keeper{stored: map[string]time.Time{}}
	for id, machine := range map[string]string{
		"foreign": "elsewhere", "local": "alias", "guest": "server", "private": "server", "hidden": "server",
	} {
		copies.book = append(copies.book, proto.Session{MachineID: machine, SessionID: id, Assistant: true})
		copies.stored[id] = now
	}
	opts := Window(now.Add(-30*24*time.Hour), time.Time{}, 50, 0).WithArchived(true).
		WithMachines([]string{"server"}, func(machine string) string {
			if machine == "alias" {
				return "server"
			}
			return machine
		}).WithLogical(index.lookup, nil).WithVisibility(
		func(_ context.Context, _, id string) bool { return id == "guest" },
		func(_ context.Context, row proto.Session) bool { return row.SessionID == "hidden" },
	).Kept(copies)
	if got := Run(ctx, opts, nil); got.Total != 1 || len(got.Items) != 1 || got.Items[0].ID != "local" {
		t.Fatalf("expected only the local alias, got %+v", got)
	}
	if row, err := Find(ctx, opts, nil, "local"); err != nil || row.MachineID != "alias" {
		t.Fatalf("local alias: %+v, %v", row, err)
	}
	for _, id := range []string{"guest", "private", "hidden", "foreign"} {
		if _, err := Find(ctx, opts, nil, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%s) = %v, want ErrNotFound", id, err)
		}
	}
	if containsID(copies.asked, "foreign") {
		t.Fatal("read history on a machine outside the permitted inventory")
	}
	private := testRow("private", now, nil)
	private.Session.MachineID = "server"
	opts = opts.WithReader(historyCallFor([]sessionhistory.Row{private}), time.Now)
	for _, live := range [][]proto.Session{nil, {private.Session}} {
		if _, err := Find(ctx, opts, live, "private"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("private segment visible after it returned to inventory: %v", err)
		}
	}
}

func TestRunFoldsPrivateSegmentsAndHidesDeletedConversations(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	root := logicalFixtureConversation("machine-a", "root-chat", time.Time{}, false)
	deleted := logicalFixtureConversation("machine-a", "deleted-root", time.Time{}, true)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"machine-a", "root-chat"}:       root,
		{"machine-a", "segment-two"}:     root,
		{"machine-a", "deleted-root"}:    deleted,
		{"machine-a", "deleted-segment"}: deleted,
	}}
	liveRoot := proto.Session{
		MachineID: "machine-a", SessionID: "root-chat", Title: "Root title",
		UpdatedAt: now.Add(-40 * 24 * time.Hour),
	}
	rows := []sessionhistory.Row{
		testRow("segment-two", now.Add(-20*24*time.Hour), func(r *sessionhistory.Row) {
			r.Session.MachineID = "machine-a"
			r.Session.Title = "Private segment title"
		}),
		testRow("deleted-segment", now.Add(-19*24*time.Hour), nil),
		testRow("plain-chat", now.Add(-25*24*time.Hour), nil),
	}
	for _, includeArchived := range []bool{false, true} {
		t.Run(map[bool]string{false: "old-window", true: "include-archived"}[includeArchived], func(t *testing.T) {
			index.calls = 0
			opts := Window(since, time.Time{}, 50, 0).WithArchived(includeArchived).WithMachines([]string{"machine-a"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, func(a, b string) bool { return a == b })
			res := Run(context.Background(), opts, []proto.Session{liveRoot})
			if res.Total != 2 || len(res.Items) != 2 {
				t.Fatalf("total/items = %d/%d, want 2: %+v", res.Total, len(res.Items), res.Items)
			}
			if res.Items[0].ID != "root-chat" || res.Items[1].ID != "plain-chat" {
				t.Fatalf("ids = %s, %s; want root-chat, plain-chat", res.Items[0].ID, res.Items[1].ID)
			}
			if !res.Items[0].Updated.Equal(now.Add(-20 * 24 * time.Hour)) {
				t.Errorf("root updated = %v, want the private segment's newer activity", res.Items[0].Updated)
			}
			if res.Items[0].Title != "Root title" {
				t.Errorf("root title = %q, live decoration must win", res.Items[0].Title)
			}
			for _, item := range res.Items {
				switch item.ID {
				case "segment-two", "deleted-segment", "deleted-root":
					t.Errorf("private/deleted id leaked: %s", item.ID)
				}
			}
			if index.calls == 0 {
				t.Fatal("logical index was not consulted")
			}
		})
	}
}

func TestRunKeepsOneRootWhenHistoryUsesAMachineAlias(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	root := logicalFixtureConversation("machine-a", "root-chat", now.Add(-26*24*time.Hour), false)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"machine-old", "root-chat"}:   root,
		{"machine-old", "segment-two"}: root,
	}}
	rows := []sessionhistory.Row{
		testRow("root-chat", now.Add(-24*24*time.Hour), nil),
		testRow("segment-two", now.Add(-23*24*time.Hour), nil),
	}
	sameMachine := func(a, b string) bool {
		return (a == "machine-old" && b == "machine-a") || (a == b)
	}
	opts := Window(since, time.Time{}, 50, 0).WithArchived(false).WithMachines([]string{"machine-old"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, sameMachine)
	live := []proto.Session{{MachineID: "machine-a", SessionID: "root-chat", UpdatedAt: now.Add(-26 * 24 * time.Hour)}}
	res := Run(context.Background(), opts, live)
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" {
		t.Fatalf("alias root result = %+v, want exactly one root-chat", res.Items)
	}
	if !res.Items[0].Updated.Equal(now.Add(-23 * 24 * time.Hour)) {
		t.Errorf("root updated = %v, want newest segment activity", res.Items[0].Updated)
	}
	live = append(live, proto.Session{MachineID: "machine-old", SessionID: "root-chat", UpdatedAt: now.Add(-time.Hour)})
	res = Run(context.Background(), opts, live)
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" || !res.Items[0].Updated.Equal(live[1].UpdatedAt) {
		t.Fatalf("duplicate live alias did not fold onto its root: %+v", res.Items)
	}
}

func TestRunFailsClosedWhenTheLogicalIndexIsUnavailable(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	index := &logicalIndexFixture{err: errors.New("index unavailable")}
	rows := []sessionhistory.Row{testRow("plain-chat", now.Add(-20*24*time.Hour), nil)}
	opts := Window(now.Add(-30*24*time.Hour), time.Time{}, 50, 0).WithArchived(true).WithMachines([]string{"machine-a"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, nil)
	res := Run(context.Background(), opts, nil)
	if res.Total != 0 || len(res.Items) != 0 {
		t.Fatalf("history rows leaked with an unavailable index: %+v", res.Items)
	}
}

func TestRunFoldsLogicalAndPrivateActivityForHistoryOnlyAndOutOfOrderRoots(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)

	t.Run("history_private_segment_before_root", func(t *testing.T) {
		root := logicalFixtureConversation("machine-a", "root-chat", time.Time{}, false)
		index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
			{"machine-a", "root-chat"}:   root,
			{"machine-a", "segment-two"}: root,
		}}
		// sessions.history returns rows newest-first, so the newer continuation segment arrives before the older root.
		rows := []sessionhistory.Row{
			testRow("segment-two", now.Add(-20*24*time.Hour), func(r *sessionhistory.Row) {
				r.Session.MachineID = "machine-a"
			}),
			testRow("root-chat", now.Add(-40*24*time.Hour), func(r *sessionhistory.Row) {
				r.Session.MachineID = "machine-a"
				r.Session.Title = "Archived root"
			}),
		}
		opts := Window(since, time.Time{}, 50, 0).WithArchived(true).WithMachines([]string{"machine-a"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, func(a, b string) bool { return a == b })
		res := Run(context.Background(), opts, nil)
		if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" {
			t.Fatalf("result = %+v, want [root-chat]", res.Items)
		}
		if !res.Items[0].Updated.Equal(now.Add(-20 * 24 * time.Hour)) {
			t.Fatalf("updated = %v, want private segment timestamp %v", res.Items[0].Updated, now.Add(-20*24*time.Hour))
		}
	})

	t.Run("history_root_folds_logical_index_updated_at", func(t *testing.T) {
		indexedAt := now.Add(-10 * 24 * time.Hour)
		root := logicalFixtureConversation("machine-a", "root-chat", indexedAt, false)
		index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
			{"machine-a", "root-chat"}: root,
		}}
		rows := []sessionhistory.Row{
			testRow("root-chat", now.Add(-40*24*time.Hour), func(r *sessionhistory.Row) {
				r.Session.MachineID = "machine-a"
				r.Session.Title = "History root"
			}),
		}
		opts := Window(since, time.Time{}, 50, 0).WithArchived(true).WithMachines([]string{"machine-a"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, func(a, b string) bool { return a == b })
		res := Run(context.Background(), opts, nil)
		if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" {
			t.Fatalf("result = %+v, want [root-chat]", res.Items)
		}
		if !res.Items[0].Updated.Equal(indexedAt) {
			t.Fatalf("updated = %v, want logical index timestamp %v", res.Items[0].Updated, indexedAt)
		}
	})

	t.Run("live_private_segment_folds_onto_history_root", func(t *testing.T) {
		root := logicalFixtureConversation("machine-a", "root-chat", time.Time{}, false)
		index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
			{"machine-a", "root-chat"}:   root,
			{"machine-a", "segment-two"}: root,
		}}
		liveAt := now.Add(-2 * time.Hour)
		live := []proto.Session{
			{MachineID: "machine-a", SessionID: "segment-two", UpdatedAt: liveAt},
		}
		rows := []sessionhistory.Row{
			testRow("root-chat", now.Add(-40*24*time.Hour), func(r *sessionhistory.Row) {
				r.Session.MachineID = "machine-a"
				r.Session.Title = "Old root"
			}),
		}
		opts := Window(since, time.Time{}, 50, 0).WithArchived(true).WithMachines([]string{"machine-a"}, func(m string) string { return m }).WithReader(historyCallFor(rows), func() time.Time { return now }).WithLogical(index.lookup, func(a, b string) bool { return a == b })
		res := Run(context.Background(), opts, live)
		if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" {
			t.Fatalf("result = %+v, want [root-chat]", res.Items)
		}
		if !res.Items[0].Updated.Equal(liveAt) {
			t.Fatalf("updated = %v, want live private segment timestamp %v", res.Items[0].Updated, liveAt)
		}
	})
}
