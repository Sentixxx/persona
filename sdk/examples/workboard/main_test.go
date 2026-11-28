package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
)

var fixedNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func TestConformance(t *testing.T) {
	t.Setenv("PERSONA_EXTENSION_DATA", t.TempDir())
	exttest.Check(t, manifest, exttest.Serve(t, program(&app{now: time.Now})))
}

func TestWorkboardCRUDAndBatchAggregation(t *testing.T) {
	dir := t.TempDir()
	a := &app{store: OpenStore(dir), now: func() time.Time { return fixedNow }}
	h := a.routes()

	call := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, strings.TrimSpace(w.Body.String())
	}

	if code, _ := call("PUT", "/api/v1/workboard/projects/persona", `{"name":"Persona Core","zone":"corp-lan","machine_dirs":{"devbox-01":"/work/persona","mac-studio":"/Users/dev/persona"},"default_pool":"coding-pool"}`); code != http.StatusOK {
		t.Fatalf("put project: %d", code)
	}
	// Two standalone direct sessions under project (no issue yet)
	if code, _ := call("PUT", "/api/v1/workboard/sessions/s1", `{"project":"persona","title":"Investigate flake","machine":"devbox-01","runtime":"codex"}`); code != http.StatusOK {
		t.Fatalf("put s1: %d", code)
	}
	if code, _ := call("PUT", "/api/v1/workboard/sessions/s2", `{"project":"persona","title":"Fix cache invalidation","machine":"mac-studio","runtime":"claude"}`); code != http.StatusOK {
		t.Fatalf("put s2: %d", code)
	}
	// Attach PR artifact to s2
	if code, _ := call("PUT", "/api/v1/workboard/resources/r1", `{"target_kind":"session","target_ref":"s2","kind":"mr","title":"PR #17648","status":"open"}`); code != http.StatusOK {
		t.Fatalf("put resource: %d", code)
	}
	// Batch aggregate both standalone sessions into a new Kanban Issue in one call
	if code, body := call("POST", "/api/v1/workboard/sessions/aggregate", `{"project":"persona","session_ids":["s1","s2"],"new_issue_id":"ci-fix","new_issue_title":"Stabilize CI cache","status":"in_progress"}`); code != http.StatusOK {
		t.Fatalf("aggregate: %d %s", code, body)
	}

	// Verify snapshot persisted across store reopen
	reopened := OpenStore(dir)
	snap, err := reopened.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Projects) != 1 || len(snap.Issues) != 1 || len(snap.Sessions) != 2 || len(snap.Resources) != 1 {
		t.Fatalf("unexpected snapshot counts: %+v", snap)
	}
	for _, s := range snap.Sessions {
		if s.Issue != "ci-fix" {
			t.Fatalf("expected session %s aggregated under ci-fix, got %q", s.ID, s.Issue)
		}
	}

	// Deleting the Issue detaches sessions back to direct-under-Project without deleting them
	if code, body := call("DELETE", "/api/v1/workboard/issues/ci-fix", ""); code != http.StatusOK {
		t.Fatalf("delete issue: %d %s", code, body)
	}
	code, body := call("GET", "/api/v1/workboard/board", "")
	if code != http.StatusOK {
		t.Fatalf("get board: %d", code)
	}
	var got BoardSnapshot
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Issues) != 0 || len(got.Sessions) != 2 {
		t.Fatalf("deleting issue should preserve sessions: %+v", got)
	}
	for _, s := range got.Sessions {
		if s.Project != "persona" || s.Issue != "" {
			t.Fatalf("detached session mismatch: %+v", s)
		}
	}
}
