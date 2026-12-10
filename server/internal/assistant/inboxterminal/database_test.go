package inboxterminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxterminal"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type terminalHub struct{}

func (terminalHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en"}, nil
}
func (terminalHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return nil, errors.New("no test device")
}
func (terminalHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (terminalHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (terminalHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (terminalHub) Broadcast(context.Context, assistant.Broadcast) {}
func (terminalHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (terminalHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (terminalHub) Tell(string, any) error                                   { return nil }

func terminalDB(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d
}
func manager(st assistant.Store) *assistant.Service {
	return assistant.New(assistant.Options{Hub: terminalHub{}, Store: func() assistant.Store { return st }})
}
func request(t *testing.T, s *assistant.Service, method, path, body string) int {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w.Code
}
func storedItem(t *testing.T, d *db.DB) assistant.InboxItem {
	t.Helper()
	var raw []byte
	if err := d.QueryRow(t.Context(), `SELECT data FROM inbox_items WHERE id='example:terminal'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var it assistant.InboxItem
	if err := json.Unmarshal(raw, &it); err != nil {
		t.Fatal(err)
	}
	return it
}
func seed(t *testing.T, d *db.DB, mode string) {
	t.Helper()
	ctx := t.Context()
	at := time.Now().Add(-time.Minute).UTC()
	row := db.TodoRow{ID: "task", Title: "Terminal task", CreatedAt: at, UpdatedAt: at, DoneAt: &at}
	if mode == "reopened" || mode == "url-suggested" {
		row.DoneAt = nil
	}
	if mode == "url-suggested" {
		row.Notes = "https://github.com/example/project/issues/7"
	}
	switch mode {
	case "cancelled":
		row.DoneBy = db.DoneByCancelled
	case "failed":
		row.StartError = "launch failed"
	}
	if err := d.CreateTodo(ctx, row); err != nil {
		t.Fatal(err)
	}
	it := assistant.InboxItem{ID: "example:terminal", Source: "example", Kind: "dm", Title: "Work", Last: "1", UpdatedAt: at, SettledOf: "inbox-progress:v1:task"}
	if mode == "legacy" || mode == "suggested" || mode == "rejected" || mode == "url-suggested" {
		it.Agent = &assistant.InboxAgent{TodoID: "task"}
	}
	if mode == "url-suggested" {
		it.Connector = &assistant.InboxConnector{URL: row.Notes + "#comment-1"}
	}
	if mode == "draft" {
		it.Agent = &assistant.InboxAgent{Draft: "Reply still owed"}
	}
	if mode == "inflight" {
		it.Agent = &assistant.InboxAgent{SessionID: "processing0001"}
	}
	if mode == "unarchive" || mode == "bulk-unarchive" {
		it.DoneAt = &at
		it.DoneBy = "user"
	}
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutInboxItem(ctx, it.ID, raw, at, it.DoneAt); err != nil {
		t.Fatal(err)
	}
	if mode == "legacy" || mode == "url-suggested" {
		return
	} // old binding has no governed row
	source := "manual"
	if mode == "suggested" {
		source = "judge"
	}
	link, err := d.TaskLinks().CreateLink(ctx, db.TaskLinkRow{ID: "terminal-link", TaskID: "task", Kind: "inbox_item", ExternalRef: it.ID, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), SourceKind: source}, CreatedAt: at, UpdatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if mode == "rejected" {
		if _, err := d.TaskLinks().RejectLink(ctx, "task", link.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "other-open" {
		if err := d.CreateTodo(ctx, db.TodoRow{ID: "other", Title: "Other work", CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		link.ID, link.TaskID = "other-link", "other"
		if _, err := d.TaskLinks().CreateLink(ctx, link); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "promise" {
		if err := d.PutSetting(ctx, "assistant.outbound_commitments", []map[string]any{{"reply": map[string]any{"todo_id": "task", "id": "reply", "url": "https://example.com/topic"}, "promise": true, "sent_at": at}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGovernedTerminalStartupReplayPostgres(t *testing.T) {
	for _, mode := range []string{"done", "legacy", "cancelled", "failed", "reopened", "suggested", "rejected", "draft", "promise", "inflight", "other-open", "unarchive", "bulk-unarchive"} {
		t.Run(mode, func(t *testing.T) {
			d := terminalDB(t)
			seed(t, d, mode)
			s := manager(d)
			if mode == "reopened" {
				request(t, s, "PATCH", "/api/v1/todos/task", `{"done":true}`)
				request(t, s, "PATCH", "/api/v1/todos/task", `{"done":false}`)
				request(t, s, "PATCH", "/api/v1/todos/task", `{"done":true}`)
			}
			if mode == "unarchive" {
				request(t, s, "POST", "/api/v1/inbox/example:terminal/done", `{"done":false}`)
			}
			if mode == "bulk-unarchive" {
				request(t, s, "POST", "/api/v1/inbox/bulk", `{"action":"reopen","ids":["example:terminal"]}`)
			}
			// Same replay invoked immediately by the registered manager loop at startup.
			if err := inboxterminal.Replay(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			it := storedItem(t, d)
			if (it.DoneAt != nil) != (mode == "done" || mode == "legacy") {
				t.Fatalf("archived=%v", it.DoneAt != nil)
			}
			next := manager(d)
			if err := inboxterminal.Replay(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			it = storedItem(t, d)
			count := 0
			for _, entry := range it.Chain {
				if entry.Kind == "done" && entry.Link != nil && entry.Link.ID == "task" {
					count++
				}
			}
			if mode == "done" || mode == "legacy" {
				if it.DoneAt == nil || count != 1 || !inboxterminal.Settled(it.TaskTerminal, "task") {
					t.Fatalf("restart archive count=%d state=%+v", count, it.TaskTerminal)
				}
				request(t, next, "POST", "/api/v1/inbox/example:terminal/done", `{"done":false}`)
				if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
					t.Fatal(err)
				}
				if it := storedItem(t, d); it.DoneAt != nil || !it.TaskTerminal.OwnerUnarchived {
					t.Fatal("owner unarchive was overwritten")
				}
			} else if it.DoneAt != nil || count != 0 {
				t.Fatalf("held item archived after restart: %d", count)
			}
		})
	}
}

type failedInboxStore struct {
	*db.DB
	fail atomic.Bool
}

func (s *failedInboxStore) PutInboxItem(ctx context.Context, id string, data []byte, at time.Time, done *time.Time) error {
	if s.fail.Load() {
		return errors.New("injected inbox save failure")
	}
	return s.DB.PutInboxItem(ctx, id, data, at, done)
}
func (s *failedInboxStore) PutInboxItems(ctx context.Context, rows []db.InboxRow) error {
	if s.fail.Load() {
		return errors.New("injected inbox save failure")
	}
	return s.DB.PutInboxItems(ctx, rows)
}
func TestTerminalReceiptRollsBackWithFailedFilingPostgres(t *testing.T) {
	d := terminalDB(t)
	seed(t, d, "done")
	st := &failedInboxStore{DB: d}
	st.fail.Store(true)
	s := manager(st)
	if err := inboxterminal.Replay(t.Context(), s); err == nil {
		t.Fatal("failed filing reported success")
	}
	if it := storedItem(t, d); it.DoneAt != nil || it.TaskTerminal != nil {
		t.Fatal("failed filing persisted a receipt")
	}
	st.fail.Store(false)
	if err := inboxterminal.Replay(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if it := storedItem(t, d); it.DoneAt == nil {
		t.Fatal("failed filing poisoned the in-memory receipt")
	}
	// Source/progress settlement evidence can change without clearing this namespace.
	it := storedItem(t, d)
	it.DoneAt = nil
	it.DoneBy = ""
	it.SettledOf = "source-progress:changed"
	raw, _ := json.Marshal(it)
	if err := d.PutInboxItem(t.Context(), it.ID, raw, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if storedItem(t, d).DoneAt != nil {
		t.Fatal("source progress overwrote terminal dedup")
	}
}

func TestReplyHoldDefersWithoutTerminalReceiptPostgres(t *testing.T) {
	d := terminalDB(t)
	seed(t, d, "draft")
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	it := storedItem(t, d)
	if it.TaskTerminal != nil || it.DoneAt != nil {
		t.Fatal("held reply stamped terminal evidence")
	}
	it.Agent.Draft = ""
	raw, _ := json.Marshal(it)
	if err := d.PutInboxItem(t.Context(), it.ID, raw, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if storedItem(t, d).DoneAt == nil {
		t.Fatal("released reply hold did not retry on restart")
	}
}

// URL suggestions must never gain terminal authority from an old cached pointer.
// Owner confirmation and owner unarchive still work through the public APIs.
func TestURLSuggestionsAndTerminalReplayPostgres(t *testing.T) {
	d := terminalDB(t)
	seed(t, d, "url-suggested")
	if err := d.PutSetting(t.Context(), "assistant", map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	s := manager(d)
	row, err := d.GetTodo(t.Context(), "task")
	if err != nil {
		t.Fatal(err)
	}
	item := storedItem(t, d)
	approved, err := linksstore.SuggestURLs(t.Context(), d, d.TaskLinks(), map[string][]string{"task": {row.Notes}}, map[string][]string{item.ID: {item.Connector.URL}})
	if err != nil || approved.ForItem(item.ID) != "" || !approved.Blocks("task", item.ID) {
		t.Fatalf("suggestion acquired authority: %+v %v", approved, err)
	}
	request(t, s, "PATCH", "/api/v1/todos/task", `{"done":true}`)
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if storedItem(t, d).DoneAt != nil {
		t.Fatal("URL suggestion filed through its legacy pointer")
	}
	link, err := d.TaskLinks().Lookup(t.Context(), "task", "inbox_item", item.ID)
	if err != nil || link.SourceKind != "url" || link.State != "suggested" {
		t.Fatalf("suggestion=%+v %v", link, err)
	}
	path := "/api/v1/tasks/task/links/" + link.ID
	request(t, s, "POST", path+"/reject", "")
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if storedItem(t, d).DoneAt != nil {
		t.Fatal("rejected pair filed after restart")
	}
	request(t, s, "POST", path+"/confirm", "")
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if storedItem(t, d).DoneAt == nil {
		t.Fatal("confirmed URL link did not permit filing")
	}
	request(t, s, "POST", "/api/v1/inbox/"+item.ID+"/done", `{"done":false}`)
	if err := inboxterminal.Replay(t.Context(), manager(d)); err != nil {
		t.Fatal(err)
	}
	if it := storedItem(t, d); it.DoneAt != nil || !it.TaskTerminal.OwnerUnarchived {
		t.Fatal("URL replay overwrote owner unarchive")
	}
}
