package linkstest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type ledgerLegacyReply struct {
	Todo *struct {
		ID, Notes string
		SeenAt    *time.Time `json:"seen_at"`
		UpdatedAt time.Time  `json:"updated_at"`
	} `json:"todo"`
}
type ledgerDetailReply struct {
	Task struct {
		assistantwire.TaskSummary
		Notes  string     `json:"notes"`
		Quiet  bool       `json:"quiet"`
		DoneAt *time.Time `json:"done_at"`
	} `json:"task"`
}

// CoreTaskLedger checks alternating legacy and Core writes against one ledger.
func CoreTaskLedger(t *testing.T, request func(string, string, string) *httptest.ResponseRecorder, enable func(), st interface {
	GetTodo(context.Context, string) (*db.TodoRow, error)
}) {
	t.Helper()
	must := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := request(method, path, body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	const tasks = "/api/v1/tasks"
	if w := request(http.MethodPost, tasks, `{"title":"Disabled task"}`); w.Code != http.StatusConflict {
		t.Fatalf("disabled create: %d %s", w.Code, w.Body)
	}
	enable()
	created := Decode[assistantwire.TaskWriteReply](t, must(http.MethodPost, tasks, `{"title":"Review the schedule","notes":"Initial draft"}`)).Task
	if created.ID == "" || created.Manager != assistantwire.AssistantID {
		t.Fatalf("create receipt: %+v", created)
	}
	id := created.ID.String()
	old, core := "/api/v1/todos/"+id, tasks+"/"+id
	edit := `{"notes":"Revised draft"}`
	for range 2 { // Replay the same queued legacy edit.
		legacy := Decode[ledgerLegacyReply](t, must(http.MethodPatch, old, edit))
		if legacy.Todo == nil || legacy.Todo.ID != id || legacy.Todo.Notes != "Revised draft" {
			t.Fatalf("legacy edit receipt: %+v", legacy.Todo)
		}
	}
	quiet := Decode[assistantwire.TaskWriteReply](t, must(http.MethodPut, core+"/quiet", `{"quiet":true}`)).Task
	if !quiet.Quiet {
		t.Fatalf("quiet receipt: %+v", quiet)
	}
	done := Decode[assistantwire.TaskWriteReply](t, must(http.MethodPatch, core, `{"done":true}`)).Task
	state := Decode[ledgerDetailReply](t, must(http.MethodGet, core, "")).Task
	if state.Phase != assistantwire.CoreTaskPhaseDone || state.Notes != "Revised draft" || !state.Quiet ||
		done.DoneAt.IsZero() || state.DoneAt == nil || !state.DoneAt.Equal(done.DoneAt) {
		t.Fatalf("Core detail after alternating writes: %+v, receipt %+v", state, done)
	}
	row, err := st.GetTodo(t.Context(), id)
	if err != nil || row.DoneAt == nil || !row.DoneAt.Equal(state.DoneAt.Truncate(time.Microsecond)) ||
		row.Notes != state.Notes || !row.Quiet || row.ItemType != db.ItemTypeTask {
		t.Fatalf("persisted row: %+v (%v)", row, err)
	}
	seen := Decode[assistantwire.TaskWriteReply](t, must(http.MethodPut, core+"/seen", "")).Task
	unseen := Decode[ledgerLegacyReply](t, must(http.MethodDelete, old+"/seen", "")).Todo
	if seen.SeenAt.IsZero() || unseen == nil || unseen.SeenAt != nil || !unseen.UpdatedAt.Equal(seen.UpdatedAt) ||
		!seen.UpdatedAt.Equal(row.UpdatedAt) {
		t.Fatalf("seen and undo changed update time or failed to persist: %+v, %+v, %v", seen, unseen, row.UpdatedAt)
	}
	must(http.MethodPatch, old, `{"done":false}`)
	restored := Decode[assistantwire.TaskWriteReply](t, must(http.MethodPut, core+"/quiet", `{"quiet":false}`)).Task
	if restored.Quiet || !restored.DoneAt.IsZero() || restored.ReopenedAt.IsZero() {
		t.Fatalf("reopen and quiet undo: %+v", restored)
	}
	must(http.MethodDelete, core, "")
	if w := request(http.MethodGet, old, ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted Task survived on the legacy route: %d %s", w.Code, w.Body)
	}
}
