package linkstest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
)

type inboxStorage interface {
	PutInboxItem(context.Context, string, []byte, time.Time, *time.Time) error
	InboxItems(context.Context, time.Time, func([]byte) error) error
	StoredInboxSources(context.Context) ([]string, error)
	DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error)
	DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error)
	DoneInboxItemsByID(context.Context, []string) ([][]byte, error)
	PurgeInboxItems(context.Context, time.Time) (int64, error)
	DeleteInboxSource(context.Context, string, []string) ([]string, error)
}

type urlFixture struct {
	platform.Store
	inboxStorage
	db *db.DB
}

func (s *urlFixture) TaskLinks() db.TaskLinkStore { return s.db.TaskLinks() }

// URLFixture keeps the existing in-memory task/Inbox fixtures but supplies real
// governed links. It deliberately does not expose SQL task readers: tests that
// retain memory-only task snapshots across restart keep doing so explicitly.
func URLFixture(t *testing.T, st platform.Store) platform.Store {
	t.Helper()
	address := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if address == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(t.Context(), address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	inbox, _ := st.(inboxStorage)
	return &urlFixture{Store: st, inboxStorage: inbox, db: d}
}

// ConfirmURL records the owner intent required by notification/age/dedup tests.
// URL discovery itself is tested separately and never supplies this authority.
func ConfirmURL(t *testing.T, st platform.Store, task string, items ...string) {
	t.Helper()
	at := time.Now().UTC()
	if f, ok := st.(*urlFixture); ok {
		var exists bool
		if err := f.db.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM todos WHERE id=$1)`, task).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			if err := f.db.CreateTodo(t.Context(), db.TodoRow{ID: task, Title: task, CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
	}
	links := st.(interface{ TaskLinks() db.TaskLinkStore }).TaskLinks()
	for _, item := range items {
		if _, err := links.UpsertLink(t.Context(), db.TaskLinkRow{ID: "fixture-" + task + "-" + item, TaskID: task, Kind: "inbox_item", ExternalRef: item, CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), SourceKind: "manual"}}); err != nil {
			t.Fatal(err)
		}
	}
}

// URLCase retains the confirmed-routing regression matrix. Discovery/gating
// has separate tests; these cases explicitly supply owner confirmation.
type URLCase struct {
	Name, Field, Link                                       string
	Enabled, NoMatch, Done, Ambiguous, Existing, SignalsOff bool
}

func URLCases() []URLCase {
	const pr = "https://github.com/example/project/pull/123"
	return []URLCase{
		{Name: "PR URL with twin off", Field: "pr_url", Link: pr + "#issuecomment-456"},
		{Name: "PR from title only", Field: "title", Link: pr + "?notification_referrer_id=1#discussion_r456", NoMatch: true},
		{Name: "PR from notes only", Field: "notes", Link: pr + "/", NoMatch: true},
		{Name: "issue", Field: "issue", Link: "https://github.com/example/project/issues/456#issuecomment-789"},
		{Name: "context", Field: "context", Link: pr},
		{Name: "preview", Field: "preview", Link: pr},
		{Name: "item title", Field: "item title", Link: pr},
		{Name: "delivery with markdown punctuation", Field: "pr_url", Link: pr + "#discussion_r456)."},
		{Name: "stale link from PR notes", Field: "notes", Link: pr, Existing: true, NoMatch: true},
		{Name: "twin on skips judge", Field: "pr_url", Link: pr, Enabled: true},
		{Name: "completed", Field: "pr_url", Link: pr, Done: true, NoMatch: true},
		{Name: "different repository", Field: "pr_url", Link: "https://github.com/other/project/pull/123", NoMatch: true},
		{Name: "different host", Field: "pr_url", Link: "https://git.example.com/example/project/pull/123", NoMatch: true},
		{Name: "issue and PR routes need an exact URL match", Field: "pr_url", Link: "https://github.com/example/project/issues/123", NoMatch: true},
		{Name: "number boundary", Field: "pr_url", Link: pr + "4", NoMatch: true},
		{Name: "bare number", Field: "pr_url", Link: "#123", NoMatch: true},
		{Name: "ambiguous tasks", Field: "pr_url", Link: pr, Ambiguous: true, NoMatch: true},
		{Name: "forwarding off still links", Field: "pr_url", Link: pr, SignalsOff: true},
		{Name: "existing link receives new content", Field: "pr_url", Link: pr, Existing: true},
	}
}
