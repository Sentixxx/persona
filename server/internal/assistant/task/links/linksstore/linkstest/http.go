// Package linkstest exercises task-link HTTP behavior through the manager's real handler.
//
//persona:layer testkit
package linkstest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ReferenceCommands checks CRUD, task ownership, and exclusion from acceptance.
func ReferenceCommands(t *testing.T, request func(string, string, string) *httptest.ResponseRecorder, st db.TaskLinkStore, taskID, otherID string, checkAcceptance func() error) {
	t.Helper()
	URLCommands(t, request, st, taskID, otherID)
	must := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := request(method, path, body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	core := "/api/v1/tasks/" + taskID
	path := core + "/links"
	const body = `{"kind":"pull_request","external_ref":"example/project#3","url":"https://github.com/example/project/pull/3","meta":{"open":true}}`
	link := Decode[assistantwire.TaskLinkReply](t, must(http.MethodPost, path, body)).Link
	if link.ID == "" || link.Role != assistantwire.TaskLinkRoleReference || !json.Valid(link.Meta) {
		t.Fatalf("new link: %+v", link)
	}
	if w := request(http.MethodPost, path, body); w.Code != http.StatusConflict {
		t.Fatalf("duplicate association: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodDelete, "/api/v1/tasks/"+otherID+"/links?id="+string(link.ID), ""); w.Code != http.StatusNotFound {
		t.Fatalf("different task can remove this link: %d %s", w.Code, w.Body)
	}
	update := fmt.Sprintf(`{"id":%q,"role":"reference","delivery_state":"verified"}`, link.ID)
	if w := request(http.MethodPut, path, update); w.Code != http.StatusBadRequest {
		t.Fatalf("reference accepted delivery state: %d %s", w.Code, w.Body)
	}
	update = fmt.Sprintf(`{"id":%q,"role":"reference","label":"Background reading"}`, link.ID)
	must(http.MethodPut, path, update)
	got := Decode[assistantwire.TaskLinksReply](t, must(http.MethodGet, path, "")).Links
	detail := Decode[struct {
		Links []assistantwire.TaskLinkRecord `json:"links"`
	}](t, must(http.MethodGet, core, ""))
	acceptanceErr := checkAcceptance()
	if len(got) != 1 || len(detail.Links) != 1 || got[0].Label != "Background reading" || detail.Links[0].Label != got[0].Label ||
		acceptanceErr != nil {
		t.Fatalf("reference leaked into acceptance or was not saved: %+v, %+v (%v)", got, detail.Links, acceptanceErr)
	}
	must(http.MethodDelete, path+"?id="+string(link.ID), "")
	if rows, err := st.ListForTask(t.Context(), taskID, nil); err != nil || len(rows) != 0 {
		t.Fatalf("removed link remained in PostgreSQL: %+v (%v)", rows, err)
	}
}

// CachedDeliveryDeletion checks the cache at HTTP publication, then follows the
// actual task-card route and verifies that no removed worker receives a message.
func CachedDeliveryDeletion(t *testing.T, handler http.Handler, st db.TaskLinkStore, taskID string, cacheCleared func() bool, route func() error, sent func() int) {
	t.Helper()
	links, err := st.ListForTask(t.Context(), taskID, nil)
	if err != nil || len(links) != 2 {
		t.Fatalf("generated delivery links: %+v %v", links, err)
	}
	check := func() {
		t.Helper()
		if !cacheCleared() {
			t.Error("removed agents remain in the routing cache")
		}
	}
	for i, link := range links {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/tasks/"+taskID+"/links?id="+link.ID, nil)
		w := httptest.NewRecorder()
		var response http.ResponseWriter = w
		if i == len(links)-1 {
			response = responseProbe{ResponseRecorder: w, before: check}
		}
		handler.ServeHTTP(response, r)
		if w.Code != http.StatusOK {
			t.Fatalf("delete generated delivery: %d %s", w.Code, w.Body)
		}
	}
	check()
	before := sent()
	if err := route(); err == nil {
		t.Fatal("task-card message routed after every delivery was removed")
	}
	if after := sent(); after != before {
		t.Fatalf("task-card message reached a removed agent: sends %d -> %d", before, after)
	}
}

// Decode reads a task HTTP reply for manager integration tests.
func Decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode Task reply: %d %s (%v)", w.Code, w.Body, err)
	}
	return out
}

type responseProbe struct {
	*httptest.ResponseRecorder
	before func()
}

func (w responseProbe) Write(body []byte) (int, error) {
	w.before()
	return w.ResponseRecorder.Write(body)
}
func (w responseProbe) WriteHeader(code int) {
	w.before()
	w.ResponseRecorder.WriteHeader(code)
}

// ExtensionWriteVisibility checks that every write route keeps hidden tasks private.
func ExtensionWriteVisibility(t *testing.T, hidden, visible string, request func(string, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	core := "/api/v1/tasks/"
	legacy := "/api/v1/todos/"
	body := `{"title":"Extension edit"}`
	for _, prefix := range []string{legacy, core} {
		missing := request(http.MethodPatch, prefix+"missing", body)
		private := request(http.MethodPatch, prefix+hidden, body)
		if private.Code != http.StatusNotFound || private.Code != missing.Code {
			t.Fatalf("%s exposed private task: %d %s", prefix, private.Code, private.Body)
		}
		if prefix == core && private.Body.String() != missing.Body.String() {
			t.Fatalf("Core write distinguishes a private task from a missing one: %s vs %s", private.Body, missing.Body)
		}
	}
	if w := request(http.MethodPatch, core+visible, body); w.Code != http.StatusOK {
		t.Fatalf("extension could not edit a visible task: %d %s", w.Code, w.Body)
	}
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, "/decisions"}, {http.MethodPost, "/decisions"},
		{http.MethodPut, "/agents/server/worker"}, {http.MethodDelete, "/agents/server/worker"},
		{http.MethodPut, "/external-run"}, {http.MethodDelete, "/external-run"},
	} {
		missing := request(route.method, core+"missing"+route.suffix, "")
		private := request(route.method, core+hidden+route.suffix, "")
		if private.Code != http.StatusNotFound || missing.Code != private.Code || private.Body.String() != missing.Body.String() {
			t.Fatalf("%s %s distinguishes a private task from a missing one: %d %s vs %d %s", route.method, route.suffix, private.Code, private.Body, missing.Code, missing.Body)
		}
	}
	for _, suffix := range []string{"/links", "/gates", "/handoffs"} {
		if w := request(http.MethodGet, core+visible+suffix, ""); w.Code != http.StatusForbidden {
			t.Fatalf("extension could read private task records at %s: %d %s", suffix, w.Code, w.Body)
		}
	}
}

// URLCommands proves new URL suggestions are visible and owner decisions use the
// public API, including task ownership checks and repeat rejection.
func URLCommands(t *testing.T, request func(string, string, string) *httptest.ResponseRecorder, st db.TaskLinkStore, taskID, otherID string) {
	t.Helper()
	at := time.Now().UTC()
	l, err := st.CreateLink(t.Context(), db.TaskLinkRow{ID: "url-command", TaskID: taskID, Kind: "inbox_item", ExternalRef: "example:url-item", CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), SourceKind: "url"}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/tasks/" + taskID + "/links"
	w := request(http.MethodGet, path, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	listed := Decode[assistantwire.TaskLinksReply](t, w)
	found := false
	for _, row := range listed.Links {
		if string(row.ID) == l.ID {
			found = row.State == assistantwire.TaskLinkStateSuggested && row.SourceKind == "url"
		}
	}
	if !found {
		t.Fatalf("suggestion omitted or missing governance: %+v", listed)
	}
	if w := request(http.MethodPost, "/api/v1/tasks/"+otherID+"/links/"+l.ID+"/confirm", ""); w.Code != 404 {
		t.Fatalf("foreign confirm: %d %s", w.Code, w.Body)
	}
	for _, action := range []string{"confirm", "reject", "reject"} {
		w := request(http.MethodPost, path+"/"+l.ID+"/"+action, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		got := Decode[assistantwire.TaskLinkReply](t, w).Link
		want := assistantwire.TaskLinkStateRejected
		if action == "confirm" {
			want = assistantwire.TaskLinkStateConfirmed
		}
		if got.State != want {
			t.Fatalf("%s state=%q", action, got.State)
		}
		if ok, err := st.AllowsAutomation(t.Context(), taskID, "inbox_item", l.ExternalRef); err != nil || ok != (action == "confirm") {
			t.Fatalf("%s gate=%v %v", action, ok, err)
		}
	}
}

// URLSuggestionGate exercises the manager pass, including its legacy pointer:
// unconfirmed matches cannot route, confirmation can, and rejection clears it.
func URLSuggestionGate(t *testing.T, pass func(), st db.TaskLinkStore, task, item string, routes func() bool) {
	t.Helper()
	pass()
	l, err := st.Lookup(t.Context(), task, "inbox_item", item)
	if err != nil || l.State != "suggested" || routes() {
		t.Fatalf("suggestion routed: %+v %v", l, err)
	}
	if _, err := st.ConfirmLink(t.Context(), task, l.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	pass()
	if !routes() {
		t.Fatal("confirmed match did not route")
	}
	if _, err := st.RejectLink(t.Context(), task, l.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	pass()
	if routes() {
		t.Fatal("rejected association kept its cached pointer")
	}
}

// SuggestedURLs checks the additive read result without weakening the no-route guard.
func SuggestedURLs(t *testing.T, st db.TaskLinkStore, item string, count int, routed bool) {
	t.Helper()
	rows, err := st.ListForExternalRef(t.Context(), "inbox_item", item, nil)
	if err != nil || len(rows) != count || routed {
		t.Fatalf("URL suggestions=%+v err=%v routed=%v", rows, err, routed)
	}
	for _, l := range rows {
		if l.State != "suggested" || l.SourceKind != "url" {
			t.Fatalf("automatic URL link has authority: %+v", l)
		}
	}
}
