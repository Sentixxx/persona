package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxSourceLabelFiltersOnlyListedRows(t *testing.T) {
	h := postHub(t)
	if _, err := h.Service.toolInboxPost(t.Context(), "m1", "s1", json.RawMessage(`{"title":"Report","summary":"One result","reason":"Requested","source_label":"Reports"}`)); err != nil {
		t.Fatal(err)
	}
	h.inbox.mu.Lock()
	for _, item := range []*InboxItem{
		{ID: "hidden", Source: "hidden", SourceLabel: "Secret", MergedInto: "visible"},
		{ID: "visible", Source: "mail", SourceLabel: "Visible"},
	} {
		h.inbox.items[item.ID] = item
	}
	h.inbox.mu.Unlock()
	get := func(path, role string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/inbox"+path, nil)
		req.Header.Set(assistantwire.RoleHeader, role)
		h.Service.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for _, path := range []string{"?source_label=%09Reports", "/done?source_label=Reports%0D", "/done/days?tz=UTC&source_label=%0A"} {
		get(path, "full", 400)
	}
	get("/sources?sources=all", "answer", 403)
	for _, query := range []string{"", "?sources=all"} {
		body := get("/sources"+query, "full", 200)
		if strings.Contains(body, "Secret") || !strings.Contains(body, "Visible") || strings.Contains(body, "Reports") != (query != "") {
			t.Fatalf("source choices %q: %s", query, body)
		}
	}
	list := func(query string, count int) inboxSince {
		t.Helper()
		body := get("?"+query, "full", 200)
		var out inboxSince
		if json.Unmarshal([]byte(body), &out) != nil || len(out.Items) != count {
			t.Fatalf("%s: %s", query, body)
		}
		return out
	}
	list("source_label=Reports", 0)
	list("sources=all&source=assistant&source_label=Reports", 1)
	list("sources=all&source=github&source_label=Reports", 0)
	list("sources=all&source_label=Secret", 0)
	first := list("sources=all&source_label=Reports&since=0", 1)
	if first.Cursor == "" || !list("sources=all&source_label=Reports&since="+first.Cursor, 0).Delta {
		t.Fatal("unchanged filtered list did not return an empty delta")
	}
	next := list("sources=all&source_label=Visible&since="+first.Cursor, 1)
	if next.Delta || byID(t, next.Items)["visible"] == "" {
		t.Fatalf("reused another source's cursor: %+v", next)
	}
	change(h, "visible", func(item *InboxItem) { item.SourceLabel = "Other" })
	if delta := list("sources=all&source_label=Visible&since="+next.Cursor, 0); !delta.Delta || len(delta.Removed) != 1 || delta.Removed[0].ID != "visible" {
		t.Fatalf("changed label should remove the row: %+v", delta)
	}
}

func TestInboxSourceLabelIncludesStoredHistory(t *testing.T) {
	h := postHub(t)
	done := time.Now().AddDate(0, 0, -30)
	for id, raw := range map[string]string{
		"older": `{"id":"older","source":"assistant","source_label":"Archive","connector":{}}`,
		"other": `{"id":"other","source":"mail","source_label":"Other"}`,
	} {
		if err := h.st.PutInboxItem(t.Context(), id, []byte(raw), done, &done); err != nil {
			t.Fatal(err)
		}
	}
	for _, check := range []struct{ path, contains string }{
		{"/done?source_label=Archive", `"items":[]`},
		{"/done?sources=all&source_label=Archive", `"id":"older"`},
		{"/done/days?tz=UTC&source_label=Archive", `"days":[]`},
		{"/done/days?tz=UTC&sources=all&source_label=Archive", `"count":1`},
		{"/sources?sources=all", `"source_label":"Archive"`},
	} {
		rec := httptest.NewRecorder()
		h.Service.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/inbox"+check.path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), check.contains) {
			t.Fatalf("%s: %d %s", check.path, rec.Code, rec.Body)
		}
	}
}

func readInboxStoredSources(t *testing.T, h *inboxHub, query string) (*assistantwire.InboxStoredSources, int) {
	t.Helper()
	w := httptest.NewRecorder()
	h.Service.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/inbox"+query, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", query, w.Code, w.Body.String())
	}
	var out struct {
		StoredSources *assistantwire.InboxStoredSources `json:"stored_sources"`
		Items         []json.RawMessage                 `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.StoredSources, len(out.Items)
}

func TestInboxStoredSourcesCoverAllRetainedHistory(t *testing.T) {
	h := newInboxHub(t)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := h.st.PutInboxItem(context.Background(), "larkcli:old", []byte(`{"id":"larkcli:old","source":"larkcli","kind":"dm"}`), old, &old); err != nil {
		t.Fatal(err)
	}
	if err := h.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.inbox.items) != 0 {
		t.Fatal("the completed item older than inboxForget is unexpectedly in memory")
	}
	stored, listed := readInboxStoredSources(t, h, "?sources=all")
	if listed != 0 || stored == nil || !stored.Lark || stored.Mail {
		t.Fatalf("listed %d, stored_sources %+v; want no listed items and Lark only", listed, stored)
	}

	now := time.Now()
	mail := &InboxItem{ID: "mail:open", Source: "mail", Kind: KindMail, UpdatedAt: now}
	h.inbox.mu.Lock()
	h.inbox.items[mail.ID] = mail
	h.inbox.mu.Unlock()
	h.saveInbox(context.Background(), []*InboxItem{mail})
	stored, _ = readInboxStoredSources(t, h, "?sources=all")
	if stored == nil || !stored.Lark || !stored.Mail {
		t.Fatalf("stored_sources %+v, want Lark and mail", stored)
	}

	for _, query := range []string{"?sources=all&since=0", "?sources=all&since=0&chain=last"} {
		stored, _ = readInboxStoredSources(t, h, query)
		if stored == nil || !stored.Lark || !stored.Mail {
			t.Fatalf("%s: stored_sources %+v, want Lark and mail", query, stored)
		}
	}
}

func TestInboxStoredSourcesEmptyAndUnknown(t *testing.T) {
	h := newInboxHub(t)
	if err := h.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	stored, _ := readInboxStoredSources(t, h, "")
	if stored == nil || stored.Lark || stored.Mail {
		t.Fatalf("empty hub: stored_sources %+v, want known false/false", stored)
	}

	h.st.fail = errors.New("synthetic store failure")
	stored, _ = readInboxStoredSources(t, h, "")
	if stored != nil {
		t.Fatalf("failed source read: stored_sources %+v, want absent (unknown)", stored)
	}
}
