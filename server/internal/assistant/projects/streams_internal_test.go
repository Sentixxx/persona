package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// streamIssueHost answers the Issue to-dos the tests set, with the rest of memProjectHost.
type streamIssueHost struct {
	*memProjectHost
	mu     sync.Mutex
	issues []IssueTodo
}

func (h *streamIssueHost) IssueTodos(context.Context) ([]IssueTodo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.issues), nil
}

func (h *streamIssueHost) set(issues ...IssueTodo) {
	h.mu.Lock()
	h.issues = issues
	h.mu.Unlock()
}

var streamT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// testIssue is an open Issue of project in section, created at minute n.
func testIssue(id, project string, section assistantwire.TodoBoardSectionKey, n int, runs ...db.TodoAgentRow) IssueTodo {
	at := streamT0.Add(time.Duration(n) * time.Minute)
	t := NewIssueTodo(db.TodoRow{ID: id, Title: "Issue " + id, Notes: "Notes of " + id + "\nsecond line", CreatedAt: at, UpdatedAt: at},
		assistantwire.ProjectID(project), section, "", "", runs, nil, db.ItemTypeTask)
	if section == assistantwire.TodoBoardSectionKeyDone {
		t.doneAt = &at
	}
	return t
}

func newStreamComponent(t *testing.T, projects ...string) (*Component, *streamIssueHost, *http.ServeMux) {
	t.Helper()
	h := &streamIssueHost{memProjectHost: newMemProjectHost(t)}
	h.noAutoStart = true
	c, mux := newTestProjectsComponent(t, h.memProjectHost)
	c.host = h
	for _, id := range projects {
		if _, err := c.projectStore().CreateProject(t.Context(), assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: assistantwire.ProjectID(id), Name: strings.ToUpper(id[:1]) + id[1:], Status: "active"}}); err != nil {
			t.Fatal(err)
		}
	}
	return c, h, mux
}

func TestProjectStreamCRUD(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newStreamComponent(t, "alpha", "beta")
	first, err := c.CreateStream(ctx, "alpha", "  Sidebar  ", "Navigation", 0)
	if err != nil || first.Name != "Sidebar" || first.Status != assistantwire.ProjectStreamActive || first.SortOrder != 1 || first.ProjectID != "alpha" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	second, err := c.CreateStream(ctx, "Alpha", "Permissions", "", 0) // by name
	if err != nil || second.SortOrder != 2 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if _, err := c.CreateStream(ctx, "alpha", "sidebar", "", 0); !errors.Is(err, errStreamConflict) {
		t.Fatalf("duplicate active name = %v", err)
	}
	if _, err := c.CreateStream(ctx, "beta", "Sidebar", "", 0); err != nil {
		t.Fatalf("same name in another project = %v", err)
	}
	for _, bad := range []string{"", "  ", "two\nlines", strings.Repeat("x", streamNameLimit+1)} {
		if _, err := c.CreateStream(ctx, "alpha", bad, "", 0); !errors.Is(err, errStreamInput) {
			t.Fatalf("name %q = %v", bad, err)
		}
	}
	if _, err := c.CreateStream(ctx, "missing", "X", "", 0); !errors.Is(err, errStreamNotFound) {
		t.Fatalf("missing project = %v", err)
	}
	archived := assistantwire.ProjectStreamArchived
	if _, err := c.UpdateStream(ctx, "alpha", first.ID, assistantwire.ProjectStreamPatch{Status: &archived}); err != nil {
		t.Fatal(err)
	}
	// An archived name is free again.
	if _, err := c.CreateStream(ctx, "alpha", "Sidebar", "", 0); err != nil {
		t.Fatalf("name of an archived stream = %v", err)
	}
	_, active, err := c.ListStreams(ctx, "alpha", false)
	if err != nil || len(active) != 2 || slices.ContainsFunc(active, func(s assistantwire.ProjectStream) bool { return s.ID == first.ID }) {
		t.Fatalf("active = %+v, %v", active, err)
	}
	_, all, _ := c.ListStreams(ctx, "alpha", true)
	if len(all) != 3 || all[0].ID != first.ID {
		t.Fatalf("all = %+v", all)
	}
	name, order := "Access", 9
	renamed, err := c.UpdateStream(ctx, "alpha", second.ID, assistantwire.ProjectStreamPatch{Name: &name, SortOrder: &order})
	if err != nil || renamed.Name != "Access" || renamed.SortOrder != 9 {
		t.Fatalf("renamed = %+v, %v", renamed, err)
	}
	if _, err := c.UpdateStream(ctx, "beta", second.ID, assistantwire.ProjectStreamPatch{Name: &name}); !errors.Is(err, errStreamNotFound) {
		t.Fatalf("another project's stream = %v", err)
	}
	if _, err := c.UpdateStream(ctx, "alpha", second.ID, assistantwire.ProjectStreamPatch{}); !errors.Is(err, errStreamInput) {
		t.Fatalf("empty patch = %v", err)
	}
	bogus := assistantwire.ProjectStreamStatus("paused")
	if _, err := c.UpdateStream(ctx, "alpha", second.ID, assistantwire.ProjectStreamPatch{Status: &bogus}); !errors.Is(err, errStreamInput) {
		t.Fatalf("bad status = %v", err)
	}
	for i := len(all) + 1; i < assistantwire.ProjectStreamLimit+1; i++ {
		if _, err := c.CreateStream(ctx, "alpha", "s"+time.Duration(i).String(), "", 0); err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
	}
	if _, err := c.CreateStream(ctx, "alpha", "one too many", "", 0); !errors.Is(err, errStreamLimit) {
		t.Fatalf("limit = %v", err)
	}
}

func TestProjectIssueStreamMembership(t *testing.T) {
	ctx := t.Context()
	c, h, _ := newStreamComponent(t, "alpha", "beta")
	h.set(testIssue("a1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1), testIssue("b1", "beta", assistantwire.TodoBoardSectionKeyTodo, 2))
	s, _ := c.CreateStream(ctx, "alpha", "Sidebar", "", 0)
	if err := c.SetIssueStream(ctx, "a1", s.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.SetIssueStream(ctx, "b1", s.ID); !errors.Is(err, errStreamOtherProject) {
		t.Fatalf("another project's Issue = %v", err)
	}
	if err := c.SetIssueStream(ctx, "nope", s.ID); !errors.Is(err, errIssueNotFound) {
		t.Fatalf("unknown Issue = %v", err)
	}
	if err := c.SetIssueStream(ctx, "a1", "ps_missing"); !errors.Is(err, errStreamNotFound) {
		t.Fatalf("unknown stream = %v", err)
	}
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil || ws.Issues["alpha"][0].StreamID != string(s.ID) {
		t.Fatalf("workspace stream = %+v, %v", ws.Issues["alpha"], err)
	}
	archived := assistantwire.ProjectStreamArchived
	if _, err := c.UpdateStream(ctx, "alpha", s.ID, assistantwire.ProjectStreamPatch{Status: &archived}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetIssueStream(ctx, "a1", s.ID); !errors.Is(err, errStreamArchived) {
		t.Fatalf("archived stream = %v", err)
	}
	if set, err := c.SetTodoStreamArg(ctx, "a1", json.RawMessage(`""`)); !set || err != nil {
		t.Fatalf("clear = %v, %v", set, err)
	}
	if set, err := c.SetTodoStreamArg(ctx, "a1", nil); set || err != nil {
		t.Fatalf("absent = %v, %v", set, err)
	}
	members, _ := c.streamStore().TodoProjectStreams(ctx)
	if _, ok := members["a1"]; ok {
		t.Fatalf("cleared membership = %v", members)
	}
}

func TestProjectBoardProjection(t *testing.T) {
	ctx := t.Context()
	c, h, mux := newStreamComponent(t, "alpha")
	sidebar, _ := c.CreateStream(ctx, "alpha", "Sidebar", "", 0)
	perms, _ := c.CreateStream(ctx, "alpha", "Permissions", "", 0)
	released := streamT0
	active := db.TodoAgentRow{MachineID: "box", SessionID: "s1", Title: "Fix the sidebar\nmore", Agent: "claude", LinkedAt: streamT0}
	gone := db.TodoAgentRow{MachineID: "box", SessionID: "s0", Title: "earlier", LinkedAt: streamT0, ReleasedAt: &released}
	working := testIssue("w", "alpha", assistantwire.TodoBoardSectionKeyInProgress, 1, active, gone).WithProgress("Waiting for CI on the PR\nlong log")
	h.set(
		working,
		testIssue("n", "alpha", assistantwire.TodoBoardSectionKeyTodo, 2),
		testIssue("q", "alpha", assistantwire.TodoBoardSectionKeyNeedsYou, 3),
		testIssue("cw", "alpha", assistantwire.TodoBoardSectionKeyCanWait, 4),
		testIssue("r", "alpha", assistantwire.TodoBoardSectionKeyPendingReview, 5),
		testIssue("d1", "alpha", assistantwire.TodoBoardSectionKeyDone, 6),
		testIssue("d2", "alpha", assistantwire.TodoBoardSectionKeyDone, 7),
	)
	for id, s := range map[string]assistantwire.ProjectStreamID{"w": sidebar.ID, "d1": sidebar.ID, "d2": sidebar.ID, "q": perms.ID} {
		if err := c.SetIssueStream(ctx, id, s); err != nil {
			t.Fatal(err)
		}
	}
	board, err := c.projectBoard(ctx, "alpha", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if board.Project.ID != "alpha" || len(board.Streams) != 2 || board.Streams[0].Stream.ID != sidebar.ID {
		t.Fatalf("board = %+v", board)
	}
	want := boardCounts{Intake: 1, InProgress: 2, NeedsUser: 2, Done: 2, Open: 5}
	if board.Counts != want {
		t.Fatalf("counts = %+v, want %+v", board.Counts, want)
	}
	side := board.Streams[0]
	if side.Counts != (boardCounts{InProgress: 1, Done: 2, Open: 1}) || len(side.Issues) != 2 || side.DoneHidden != 1 {
		t.Fatalf("sidebar group = %+v", side)
	}
	w := side.Issues[0]
	if w.ID != "w" || w.Lane != assistantwire.ProjectIssueInProgress || w.StreamID != sidebar.ID || w.Summary != "Waiting for CI on the PR" ||
		w.Agents.Count != 1 || w.Agents.DormantCount != 1 || !slices.Equal(w.Agents.Labels, []string{"Fix the sidebar"}) {
		t.Fatalf("working Issue = %+v", w)
	}
	if side.Issues[1].ID != "d2" { // the newest done Issue stays
		t.Fatalf("done kept = %+v", side.Issues[1])
	}
	lanes := map[string]assistantwire.ProjectIssueLane{}
	for _, bi := range board.Unfiled.Issues {
		lanes[bi.ID] = bi.Lane
		if bi.ID == "n" && bi.Summary != "Notes of n" {
			t.Fatalf("summary from notes = %q", bi.Summary)
		}
	}
	if lanes["n"] != assistantwire.ProjectIssueIntake || lanes["cw"] != assistantwire.ProjectIssueNeedsUser || lanes["r"] != assistantwire.ProjectIssueInProgress {
		t.Fatalf("unfiled lanes = %v", lanes)
	}
	// Archiving a stream moves its Issues to the unfiled group.
	archived := assistantwire.ProjectStreamArchived
	if _, err := c.UpdateStream(ctx, "alpha", perms.ID, assistantwire.ProjectStreamPatch{Status: &archived}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/alpha/board?done_limit=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET board = %d %s", rec.Code, rec.Body)
	}
	var got projectBoard
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Streams) != 1 || !slices.ContainsFunc(got.Unfiled.Issues, func(bi boardIssue) bool { return bi.ID == "q" && bi.StreamID == perms.ID }) {
		t.Fatalf("after archive = %+v", got)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/alpha/board?done_limit=-1", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad done_limit = %d", rec.Code)
	}
}

func TestProjectStreamRoutes(t *testing.T) {
	c, h, mux := newStreamComponent(t, "alpha")
	h.set(testIssue("a1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1))
	do := func(method, path, body string) (int, map[string]json.RawMessage) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var out map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, out := do("POST", "/api/v1/projects/alpha/streams", `{"name":"Sidebar","description":"Layout"}`)
	var s assistantwire.ProjectStream
	if code != http.StatusOK || json.Unmarshal(out["stream"], &s) != nil || s.Name != "Sidebar" {
		t.Fatalf("create = %d %v", code, out)
	}
	if code, _ := do("POST", "/api/v1/projects/alpha/streams", `{"name":"sidebar"}`); code != http.StatusConflict {
		t.Fatalf("duplicate = %d", code)
	}
	if code, _ := do("POST", "/api/v1/projects/alpha/streams", `{"name":""}`); code != http.StatusBadRequest {
		t.Fatalf("empty name = %d", code)
	}
	if code, _ := do("PATCH", "/api/v1/projects/alpha/streams/"+string(s.ID), `{"description":"Navigation"}`); code != http.StatusOK {
		t.Fatalf("update = %d", code)
	}
	if code, _ := do("PUT", "/api/v1/projects/alpha/issues/a1/stream", `{"stream_id":"`+string(s.ID)+`"}`); code != http.StatusOK {
		t.Fatalf("file Issue = %d", code)
	}
	if code, _ := do("PUT", "/api/v1/projects/alpha/issues/zz/stream", `{"stream_id":"`+string(s.ID)+`"}`); code != http.StatusNotFound {
		t.Fatalf("unknown Issue = %d", code)
	}
	if code, _ := do("POST", "/api/v1/projects/alpha/streams/"+string(s.ID)+"/archive", ``); code != http.StatusOK {
		t.Fatalf("archive = %d", code)
	}
	code, out = do("GET", "/api/v1/projects/alpha/streams?include_archived=1", "")
	var list []assistantwire.ProjectStream
	if code != http.StatusOK || json.Unmarshal(out["streams"], &list) != nil || len(list) != 1 || list[0].Status != assistantwire.ProjectStreamArchived || list[0].Description != "Navigation" {
		t.Fatalf("list = %d %s", code, out["streams"])
	}
	if code, out := do("GET", "/api/v1/projects/alpha/streams", ""); code != http.StatusOK || string(out["streams"]) != "[]" {
		t.Fatalf("active list = %d %s", code, out["streams"])
	}
	if code, _ := do("GET", "/api/v1/projects/missing/streams", ""); code != http.StatusNotFound {
		t.Fatalf("missing project = %d", code)
	}
	if code, out := do("PUT", "/api/v1/projects/intake-settings", `{"interval_minutes":10,"cooldown_minutes":60}`); code != http.StatusOK || !strings.Contains(string(out["effective"]), `"interval_minutes":10`) {
		t.Fatalf("intake settings = %d %v", code, out)
	}
	if code, _ := do("PUT", "/api/v1/projects/intake-settings", `{"cooldown_minutes":1}`); code != http.StatusBadRequest {
		t.Fatalf("too short cooldown = %d", code)
	}
	if got, _ := c.IntakeSettings(t.Context()); got.IntervalMinutes != 10 || got.CooldownMinutes != 60 {
		t.Fatalf("saved = %+v", got)
	}
}

func TestProjectStreamTool(t *testing.T) {
	ctx := t.Context()
	c, h, _ := newStreamComponent(t, "alpha")
	h.set(testIssue("a1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1))
	out, err := c.StreamTool(ctx, StreamCreateTool, json.RawMessage(`{"project_id":"alpha","name":"Sidebar"}`))
	var s assistantwire.ProjectStream
	if err != nil || json.Unmarshal([]byte(out), &s) != nil || s.ID == "" {
		t.Fatalf("create = %s, %v", out, err)
	}
	if _, err := c.StreamTool(ctx, StreamCreateTool, json.RawMessage(`{"project_id":"alpha","name":"X","color":"red"}`)); err == nil {
		t.Fatal("unknown argument accepted")
	}
	if out, err := c.StreamTool(ctx, StreamUpdateTool, json.RawMessage(`{"project_id":"alpha","stream_id":"`+string(s.ID)+`","status":"archived"}`)); err != nil || !strings.Contains(out, `"archived"`) {
		t.Fatalf("archive = %s, %v", out, err)
	}
	if out, err := c.StreamTool(ctx, StreamListTool, json.RawMessage(`{"project_id":"alpha","include_archived":true}`)); err != nil || !strings.Contains(out, string(s.ID)) {
		t.Fatalf("list = %s, %v", out, err)
	}
	if out, err := c.StreamTool(ctx, StreamListTool, json.RawMessage(`{"project_id":"alpha","include_issues":true}`)); err != nil || !strings.Contains(out, `"unfiled"`) || !strings.Contains(out, `"a1"`) {
		t.Fatalf("board = %s, %v", out, err)
	}
}

// intakeRecorder stands in for the project manager's delivery.
type intakeRecorder struct {
	mu    sync.Mutex
	texts map[assistantwire.ProjectID][]string
	once  []string
	fail  error
}

func (r *intakeRecorder) wake(_ context.Context, p assistantwire.ProjectRecord, onceID, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	if r.texts == nil {
		r.texts = map[assistantwire.ProjectID][]string{}
	}
	r.texts[p.ID] = append(r.texts[p.ID], text)
	r.once = append(r.once, onceID)
	return nil
}

func TestIntakePatrolPicksUnclaimedIssuesWithCooldown(t *testing.T) {
	ctx := t.Context()
	c, h, _ := newStreamComponent(t, "alpha", "beta", "old")
	rec := &intakeRecorder{}
	c.intake.wake = rec.wake
	if _, err := c.CreateStream(ctx, "alpha", "Sidebar", "Navigation", 0); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveIntakeSettings(ctx, assistantwire.ProjectIntakeSettings{MaxIssuesPerWake: 2, CooldownMinutes: 60}); err != nil {
		t.Fatal(err)
	}
	old, _ := c.projectStore().GetProject(ctx, "old")
	old.Status = "archived"
	if _, err := c.projectStore().UpdateProject(ctx, old); err != nil {
		t.Fatal(err)
	}
	live := db.TodoAgentRow{MachineID: "box", SessionID: "s1", LinkedAt: streamT0}
	released := streamT0
	ended := db.TodoAgentRow{MachineID: "box", SessionID: "s0", LinkedAt: streamT0, ReleasedAt: &released}
	h.set(
		testIssue("new1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1),
		testIssue("new2", "alpha", assistantwire.TodoBoardSectionKeyTodo, 2, ended), // a finished run is no claim
		testIssue("new3", "alpha", assistantwire.TodoBoardSectionKeyTodo, 3),
		testIssue("busy", "alpha", assistantwire.TodoBoardSectionKeyTodo, 0, live),
		testIssue("ask", "alpha", assistantwire.TodoBoardSectionKeyNeedsYou, 0),
		testIssue("wait", "alpha", assistantwire.TodoBoardSectionKeyCanWait, 0),
		testIssue("later", "alpha", assistantwire.TodoBoardSectionKeySomeday, 0),
		testIssue("closed", "alpha", assistantwire.TodoBoardSectionKeyDone, 0),
		testIssue("b1", "beta", assistantwire.TodoBoardSectionKeyTodo, 4),
		testIssue("o1", "old", assistantwire.TodoBoardSectionKeyTodo, 5),
	)
	// A hand-off already sent claims an Issue too.
	if err := c.saveIssueRecords(ctx, map[string]projectIssueRecord{"b1": {TodoID: "b1", ProjectID: "beta", AssigneeKind: pool, DispatchedAt: &released}}); err != nil {
		t.Fatal(err)
	}
	now := streamT0.Add(time.Hour)
	told, err := c.intakePatrol(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || !slices.Equal(told["alpha"], []string{"new1", "new2"}) {
		t.Fatalf("told = %v", told)
	}
	text := rec.texts["alpha"][0]
	for _, want := range []string{"new1", "new2", "Sidebar", "task_plan", "project_stream_id", "project_stream_create"} {
		if !strings.Contains(text, want) {
			t.Fatalf("intake text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "busy") || strings.Contains(text, "new3") {
		t.Fatalf("intake text lists a claimed or later Issue:\n%s", text)
	}
	// Inside the cooldown only the Issue not yet told about is sent; then nothing.
	told, _ = c.intakePatrol(ctx, now.Add(5*time.Minute))
	if !slices.Equal(told["alpha"], []string{"new3"}) {
		t.Fatalf("second turn = %v", told)
	}
	if told, _ = c.intakePatrol(ctx, now.Add(10*time.Minute)); len(told) != 0 {
		t.Fatalf("third turn = %v", told)
	}
	// A manager editing an Issue it cannot take yet does not wake itself again.
	h.mu.Lock()
	h.issues[0].updatedAt = now.Add(11 * time.Minute)
	h.mu.Unlock()
	if told, _ = c.intakePatrol(ctx, now.Add(12*time.Minute)); len(told) != 0 {
		t.Fatalf("edited inside cooldown = %v", told)
	}
	// Past the cooldown the still-unclaimed Issues come back.
	told, _ = c.intakePatrol(ctx, now.Add(61*time.Minute))
	if !slices.Equal(told["alpha"], []string{"new1", "new2"}) {
		t.Fatalf("after cooldown = %v", told)
	}
	if len(rec.once) != 3 || rec.once[0] == rec.once[2] {
		t.Fatalf("once ids = %v", rec.once)
	}
	// Turned off, nothing is sent.
	if err := c.SaveIntakeSettings(ctx, assistantwire.ProjectIntakeSettings{Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if told, _ = c.intakePatrol(ctx, now.Add(300*time.Minute)); len(told) != 0 {
		t.Fatalf("disabled = %v", told)
	}
}

func TestIntakePatrolFailedDeliveryIsRetriedLater(t *testing.T) {
	ctx := t.Context()
	c, h, _ := newStreamComponent(t, "alpha")
	rec := &intakeRecorder{fail: errors.New("manager offline")}
	c.intake.wake = rec.wake
	h.set(testIssue("n1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1))
	now := streamT0.Add(time.Hour)
	if told, err := c.intakePatrol(ctx, now); err != nil || len(told) != 0 {
		t.Fatalf("failed turn = %v, %v", told, err)
	}
	if wakes, _ := c.streamStore().ProjectIntakeWakes(ctx, "alpha"); len(wakes) != 0 {
		t.Fatalf("a failed delivery was recorded: %v", wakes)
	}
	rec.fail = nil
	// Held for a quarter of the default cooldown (30 minutes).
	if told, _ := c.intakePatrol(ctx, now.Add(10*time.Minute)); len(told) != 0 {
		t.Fatalf("retried too soon: %v", told)
	}
	if told, _ := c.intakePatrol(ctx, now.Add(31*time.Minute)); !slices.Equal(told["alpha"], []string{"n1"}) {
		t.Fatalf("retry = %v", told)
	}
}

func TestIntakeSettingsPlan(t *testing.T) {
	p := planOf(assistantwire.ProjectIntakeSettings{})
	if !p.on || p.interval != 5*time.Minute || p.cooldown != 2*time.Hour || p.max != 8 {
		t.Fatalf("defaults = %+v", p)
	}
	for _, bad := range []assistantwire.ProjectIntakeSettings{{IntervalMinutes: -1}, {IntervalMinutes: intakeMaxInterval + 1},
		{CooldownMinutes: 4}, {CooldownMinutes: intakeMaxCooldown + 1}, {MaxIssuesPerWake: intakeMaxIssues + 1}} {
		if validIntakeSettings(bad) {
			t.Fatalf("%+v accepted", bad)
		}
	}
}

func TestRunIntakePatrolStopsAndHonoursStandby(t *testing.T) {
	c, h, _ := newStreamComponent(t, "alpha")
	rec := &intakeRecorder{}
	c.intake.wake = rec.wake
	h.set(testIssue("n1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var standby sync.Mutex
	standing := true
	go func() {
		c.RunIntakePatrol(ctx, func() bool { standby.Lock(); defer standby.Unlock(); return standing })
		close(done)
	}()
	c.KickIntake()
	time.Sleep(50 * time.Millisecond)
	rec.mu.Lock()
	sent := len(rec.once)
	rec.mu.Unlock()
	if sent != 0 {
		t.Fatal("a standby member patrolled")
	}
	standby.Lock()
	standing = false
	standby.Unlock()
	c.KickIntake()
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec.mu.Lock()
		sent = len(rec.once)
		rec.mu.Unlock()
		if sent == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the kicked patrol did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the patrol did not stop with its context")
	}
}
