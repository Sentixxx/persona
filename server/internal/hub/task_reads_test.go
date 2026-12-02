package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestCoreTaskReadsRouteAndMergeByManager(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	const personal = assistantwire.AssistantID
	const team = "m-1a2b3c"
	personalToken := busToken(t, h, personal, "Personal")
	teamToken := busToken(t, h, team, "Team")
	var personalCalls, teamCalls atomic.Int32
	var teamFails atomic.Bool
	at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	connect := func(id, token string, supports bool, calls *atomic.Int32) *rawBus {
		t.Helper()
		r := dialRawBusWith(t, srv, token, func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case extwire.MethodAuthorize:
				if id == team {
					var query extwire.Authorize
					if err := json.Unmarshal(params, &query); err != nil {
						return nil, err
					}
					scope := extwire.RouteScopes[query.Pattern]
					return extwire.Authorized{OK: scope == extwire.ScopeTodosRead, Extension: "task-reader", Scope: scope, Scopes: []string{extwire.ScopeTodosRead}}, nil
				}
				return extwire.Authorized{}, nil
			case assistantwire.MethodHTTP:
				calls.Add(1)
				var req assistantwire.HTTPRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				if id == team && teamFails.Load() {
					return assistantwire.HTTPResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"read_unavailable"}`)}, nil
				}
				var body any
				tag := `W/"` + id + `-rev"`
				response := assistantwire.HTTPResponse{Status: http.StatusOK, Header: http.Header{
					"Content-Type":                   {"application/json"},
					assistantwire.TaskRevisionHeader: {tag},
				}}
				switch req.Path {
				case "/api/v1/tasks":
					query, _ := url.ParseQuery(req.Query)
					page, err := assistantwire.ReadTaskPage(query)
					if err != nil {
						return nil, err
					}
					mid := assistantwire.TaskManagerID(id)
					rows, next := page.Slice([]assistantwire.TaskSummary{
						{ID: "same", Manager: mid, Title: assistantwire.TaskTitle(id), Phase: assistantwire.CoreTaskPhaseWorking, UpdatedAt: at},
						{ID: "older", Manager: mid, Title: "Finished", Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: at.Add(-time.Hour)},
					}, false)
					body = assistantwire.TaskList{Tasks: rows, Counts: assistantwire.TaskListCounts{Open: 1, Closed: 1}, NextCursor: next}
				case "/api/v1/tasks/revision":
					body = assistantwire.TaskRevision{Revision: tag}
				case "/api/v1/tasks/same/images/photo":
					response.Header["Content-Type"] = []string{"image/png"}
					response.Header["Cache-Control"] = []string{"private, no-store"}
					response.Body = []byte(id)
					return response, nil
				case "/api/v1/tasks/missing":
					response.Status = http.StatusNotFound
					body = struct{ Code string }{assistantwire.CodeTaskNotFound}
				default:
					body = struct {
						Manager assistantwire.TaskManagerID `json:"manager"`
						Role    string                      `json:"role"`
					}{assistantwire.TaskManagerID(id), http.Header(req.Header).Get(assistantwire.RoleHeader)}
				}
				var err error
				response.Body, err = json.Marshal(body)
				return response, err
			default:
				return nil, nil
			}
		})
		caps := []string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilityTaskContracts}
		if supports {
			caps = append(caps, assistantwire.CapabilityTaskReadRoutes)
		}
		if err := r.call(assistantwire.MethodHello, map[string]any{"id": id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
		return r
	}
	enable := func(r *rawBus, epoch string) {
		t.Helper()
		if err := r.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: epoch, Seq: 1, TasksKernel: true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	req := func(method, path, token, etag string) (int, http.Header, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response, err := srv.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header, raw
	}
	get := func(path string, status int, etag string) (http.Header, []byte) {
		t.Helper()
		code, headers, body := req(http.MethodGet, path, h.cfg.Token, etag)
		if code != status {
			t.Fatalf("%s = %d, want %d: %s", path, code, status, body)
		}
		return headers, body
	}

	enable(connect(personal, personalToken, true, &personalCalls), "personal")
	enable(connect(team, teamToken, false, &teamCalls), "older")
	get("/api/v1/tasks", http.StatusConflict, "")
	get("/api/v1/tasks/revision", http.StatusConflict, "")
	get("/api/v1/tasks/same?manager="+team, http.StatusConflict, "")
	if personalCalls.Load() != 0 || teamCalls.Load() != 0 {
		t.Fatal("a request was relayed without the common contract")
	}
	get("/api/v1/tasks?manager="+personal, http.StatusOK, "")
	if teamCalls.Load() != 0 {
		t.Fatal("a targeted request touched the older manager")
	}

	b := connect(team, teamToken, true, &teamCalls)
	get("/api/v1/tasks", http.StatusConflict, "")
	enable(b, "team")

	// No prior list read or global to-do owner lookup is required for a cold read.
	h.noteTodoOwner("same", personal)
	for _, suffix := range []string{"", "/timeline"} {
		_, body := get("/api/v1/tasks/same"+suffix+"?manager="+team, http.StatusOK, "")
		if !strings.Contains(string(body), `"manager":"`+team+`"`) {
			t.Fatalf("wrong detail target for %s: %s", suffix, body)
		}
	}
	headers, body := get("/api/v1/tasks/same/images/photo?manager="+team, http.StatusOK, "")
	if string(body) != team || headers.Get("Content-Type") != "image/png" || headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("image did not preserve the selected manager's bytes and headers: %s %v", body, headers)
	}
	_, body = get("/api/v1/tasks/missing?manager="+team, http.StatusNotFound, "")
	if !strings.Contains(string(body), assistantwire.CodeTaskNotFound) {
		t.Fatalf("missing task error changed: %s", body)
	}

	var pairs []string
	path, revision := "/api/v1/tasks?limit=1", ""
	for i := 0; path != "" && i < 5; i++ {
		headers, body := get(path, http.StatusOK, "")
		var list assistantwire.TaskList
		if err := json.Unmarshal(body, &list); err != nil || len(list.Tasks) != 1 || list.Counts.Open != 2 || list.Counts.Closed != 2 {
			t.Fatalf("merged page = %+v (%v)", list, err)
		}
		if headers.Get(assistantwire.TaskRevisionHeader) == "" {
			t.Fatal("merged page did not carry a revision")
		}
		if revision == "" {
			revision = headers.Get(assistantwire.TaskRevisionHeader)
			_, cached := get(path, http.StatusNotModified, headers.Get("ETag"))
			if len(cached) != 0 {
				t.Fatalf("conditional merged list returned a body: %s", cached)
			}
		} else if headers.Get(assistantwire.TaskRevisionHeader) != revision {
			t.Fatal("different pages carried different snapshot revisions")
		}
		row := list.Tasks[0]
		pairs = append(pairs, row.Manager.String()+"/"+row.ID.String())
		path = ""
		if list.NextCursor != "" {
			path = "/api/v1/tasks?limit=1&cursor=" + url.QueryEscape(list.NextCursor.String())
		}
	}
	if want := []string{personal + "/same", team + "/same", personal + "/older", team + "/older"}; !slices.Equal(pairs, want) || path != "" {
		t.Fatalf("merged cursor walked %v, want %v", pairs, want)
	}
	get("/api/v1/tasks/revision", http.StatusNotModified, revision)

	const extensionToken = extTokenPrefix + "bx-token"
	before := personalCalls.Load()
	code, _, body := req(http.MethodGet, "/api/v1/tasks/same", extensionToken, "")
	if code != http.StatusOK || !strings.Contains(string(body), `"manager":"`+team+`","role":"extension"`) || personalCalls.Load() != before {
		t.Fatalf("extension was not limited to its manager: %d %s", code, body)
	}
	for _, path := range []string{"/api/v1/tasks?limit=1", "/api/v1/tasks/same/timeline"} {
		if code, _, raw := req(http.MethodGet, path, extensionToken, ""); code != http.StatusOK ||
			!strings.Contains(string(raw), `"manager":"`+team+`"`) || personalCalls.Load() != before {
			t.Fatalf("extension read reached the wrong manager for %s: %d %s", path, code, raw)
		}
	}
	for _, path := range []string{
		"/api/v1/tasks?manager=" + personal, "/api/v1/tasks/revision", "/api/v1/tasks/same/images/photo",
	} {
		if code, _, raw := req(http.MethodGet, path, extensionToken, ""); code != http.StatusForbidden {
			t.Fatalf("extension reached %s: %d %s", path, code, raw)
		}
	}
	teamFails.Store(true)
	get("/api/v1/tasks?limit=1", http.StatusServiceUnavailable, "")
	get("/api/v1/tasks/revision", http.StatusConflict, revision)
	if code, _, raw := req(http.MethodPost, "/api/v1/tasks", h.cfg.Token, ""); code != http.StatusConflict {
		t.Fatalf("a Manager with read routes accepted a write: %d %s", code, raw)
	}

	targets, status := h.taskConnections([]string{team}, false)
	if status != http.StatusOK || len(targets) != 1 {
		t.Fatal("the capable manager was not selected")
	}
	var replacementCalls atomic.Int32
	enable(connect(team, teamToken, false, &replacementCalls), "schema-only")
	h.taskReadOn(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tasks/same", nil), targets[0])
	if replacementCalls.Load() != 0 {
		t.Fatal("a previously negotiated request reached a replacement without the read routes")
	}
}
