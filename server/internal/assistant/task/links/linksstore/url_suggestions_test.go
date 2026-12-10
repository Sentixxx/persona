package linksstore_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/db"
)

type urlSettings struct{ fail bool }

func (s urlSettings) Setting(context.Context, string, any) (bool, error) {
	if s.fail {
		return false, errors.New("settings unavailable")
	}
	return false, nil
}

func TestURLSuggestionGateAndUnreadableConfig(t *testing.T) {
	p := linksstore.Policy{}
	d, err := p.Decide(nil, "url", "high", false, time.Now())
	if err != nil || d.Lifecycle.State != "suggested" || d.Lifecycle.SourceKind != "url" {
		t.Fatalf("URL decision=%+v %v", d, err)
	}
	if ok, err := p.AllowsAutomation(d.Lifecycle.State); err != nil || ok {
		t.Fatalf("suggestion authorized automation: %v %v", ok, err)
	}
	if allowed, err := linksstore.SuggestURLs(t.Context(), urlSettings{fail: true}, db.TaskLinkStore{}, nil, nil); err == nil || allowed.ForItem("item") != "" {
		t.Fatalf("config outage authorized automation: %v %v", allowed, err)
	}
}

func TestURLSuggestionTombstoneAfterRestartPostgres(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	linksstore.Install()
	at := time.Now().UTC()
	for _, id := range []string{"task", "other"} {
		if err := d.CreateTodo(ctx, db.TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	const entity = "https://github.com/example/repo/pull/7"
	tasks, items := map[string][]string{"task": {entity}}, map[string][]string{"item": {entity + "?noise=1#comment"}}
	check := func(st *db.DB, want string) {
		t.Helper()
		allowed, err := linksstore.SuggestURLs(ctx, st, st.TaskLinks(), tasks, items)
		if err != nil || allowed.ForItem("item") != want {
			t.Fatalf("allowed=%v err=%v", allowed, err)
		}
	}
	check(d, "")
	if linksstore.InboxAutomation(ctx, d.TaskLinks(), "task", "item") {
		t.Fatal("judge bypassed suggested link")
	}
	rows, err := d.TaskLinks().ListForTask(ctx, "task", nil)
	if err != nil || len(rows) != 1 || rows[0].State != "suggested" || rows[0].SourceKind != "url" {
		t.Fatalf("links=%+v %v", rows, err)
	}
	l := rows[0]
	check(d, "")
	if ok, err := d.TaskLinks().AllowsAutomation(ctx, "task", "inbox_item", "item"); err != nil || ok {
		t.Fatalf("gate=%v %v", ok, err)
	}
	if _, err := linksstore.GovernLink(ctx, d.TaskLinks(), "other", l.ID, true, at); err == nil {
		t.Fatal("foreign task confirmed link")
	}
	if _, err := linksstore.GovernLink(ctx, d.TaskLinks(), "task", l.ID, true, at); err != nil {
		t.Fatal(err)
	}
	check(d, "task")
	if _, err := linksstore.GovernLink(ctx, d.TaskLinks(), "task", l.ID, false, at); err != nil {
		t.Fatal(err)
	}
	check(d, "")
	// A separate pool has no process-local receipt or cached link identity.
	next, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	check(next, "")
	if linksstore.InboxAutomation(ctx, next.TaskLinks(), "task", "item") {
		t.Fatal("judge bypassed restarted tombstone")
	}
	if rows, err := next.TaskLinks().ListForTask(ctx, "task", nil); err != nil || len(rows) != 0 {
		t.Fatalf("tombstone listed: %+v %v", rows, err)
	}
	persisted, err := next.TaskLinks().Lookup(ctx, "task", "inbox_item", "item")
	if err != nil || persisted.ID != l.ID || persisted.State != "rejected" || persisted.RejectedAt == nil {
		t.Fatalf("lost tombstone: %+v %v", persisted, err)
	}
	if _, err := linksstore.GovernLink(ctx, next.TaskLinks(), "task", l.ID, false, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	persisted, _ = next.TaskLinks().Lookup(ctx, "task", "inbox_item", "item")
	if !persisted.RejectedAt.Equal(at.Truncate(time.Microsecond)) {
		t.Fatal("repeat rejection replaced tombstone time")
	}
	// Existing confirmed associations retain their identity and provenance.
	if _, err := linksstore.GovernLink(ctx, next.TaskLinks(), "task", l.ID, true, at); err != nil {
		t.Fatal(err)
	}
	check(next, "task")
	persisted, _ = next.TaskLinks().Lookup(ctx, "task", "inbox_item", "item")
	if persisted.ID != l.ID || persisted.SourceKind != "manual" {
		t.Fatalf("automatic pass rewrote confirmation: %+v", persisted)
	}
}

func TestRepositoryReferenceIsConfirmedAndRespectsRestartedTombstone(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	linksstore.Install()
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err := d.CreateTodo(ctx, db.TodoRow{ID: "reference-task", Title: "Follow own issue", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	tasks := map[string][]string{"reference-task": {"Follow #7 in example/repo"}}
	items := map[string][]string{"reference-item": {"https://github.com/example/repo/issues/7"}}
	refs := map[string]string{"reference-item": "reference-task"}
	allowed, err := linksstore.SuggestURLs(ctx, d, d.TaskLinks(), tasks, items, refs)
	if err != nil || allowed.ForItem("reference-item") != "reference-task" {
		t.Fatalf("legacy reference lost: %+v %v", allowed, err)
	}
	link, err := d.TaskLinks().Lookup(ctx, "reference-task", "inbox_item", "reference-item")
	if err != nil || link.State != "confirmed" || link.SourceKind != "forward" {
		t.Fatalf("reference not confirmed: %+v %v", link, err)
	}
	// The URL-only pass cannot downgrade a confirmed repository reference.
	tasks["reference-task"] = []string{items["reference-item"][0]}
	if _, err := linksstore.SuggestURLs(ctx, d, d.TaskLinks(), tasks, items); err != nil {
		t.Fatal(err)
	}
	kept, err := d.TaskLinks().Lookup(ctx, "reference-task", "inbox_item", "reference-item")
	if err != nil || kept.ID != link.ID || kept.State != "confirmed" || kept.SourceKind != "forward" {
		t.Fatalf("URL pass downgraded reference: %+v %v", kept, err)
	}
	if _, err := d.TaskLinks().RejectLink(ctx, "reference-task", link.ID, at); err != nil {
		t.Fatal(err)
	}
	next, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	allowed, err = linksstore.SuggestURLs(ctx, next, next.TaskLinks(), tasks, items, refs)
	if err != nil || allowed.ForItem("reference-item") != "" || !allowed.Blocks("reference-task", "reference-item") {
		t.Fatalf("reference resurrected tombstone: %+v %v", allowed, err)
	}
	persisted, err := next.TaskLinks().Lookup(ctx, "reference-task", "inbox_item", "reference-item")
	if err != nil || persisted.ID != link.ID || persisted.State != "rejected" {
		t.Fatalf("tombstone changed: %+v %v", persisted, err)
	}
}
