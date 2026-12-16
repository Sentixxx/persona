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

// intakeIssueHost answers the Issue to-dos the tests set, with the rest of memProjectHost.
type intakeIssueHost struct {
	*memProjectHost
	mu     sync.Mutex
	issues []IssueTodo
}

func (h *intakeIssueHost) IssueTodos(context.Context) ([]IssueTodo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.issues), nil
}

func (h *intakeIssueHost) set(issues ...IssueTodo) {
	h.mu.Lock()
	h.issues = issues
	h.mu.Unlock()
}

var intakeT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// testIssue is an open Issue of project in section, created at minute n.
func testIssue(id, project string, section assistantwire.TodoBoardSectionKey, n int, runs ...db.TodoAgentRow) IssueTodo {
	at := intakeT0.Add(time.Duration(n) * time.Minute)
	t := NewIssueTodo(db.TodoRow{ID: id, Title: "Issue " + id, Notes: "Notes of " + id + "\nsecond line", CreatedAt: at, UpdatedAt: at},
		assistantwire.ProjectID(project), section, "", "", runs, nil, db.ItemTypeTask)
	if section == assistantwire.TodoBoardSectionKeyDone {
		t.doneAt = &at
	}
	return t
}

func newIntakeComponent(t *testing.T, projects ...string) (*Component, *intakeIssueHost, *http.ServeMux) {
	t.Helper()
	h := &intakeIssueHost{memProjectHost: newMemProjectHost(t)}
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

func TestProjectBoardProjection(t *testing.T) {
	ctx := t.Context()
	c, h, mux := newIntakeComponent(t, "alpha", "beta")
	released := intakeT0
	active := db.TodoAgentRow{MachineID: "box", SessionID: "s1", Title: "Fix the sidebar\nmore", Agent: "claude", LinkedAt: intakeT0}
	gone := db.TodoAgentRow{MachineID: "box", SessionID: "s0", Title: "earlier", LinkedAt: intakeT0, ReleasedAt: &released}
	working := testIssue("w", "alpha", assistantwire.TodoBoardSectionKeyInProgress, 1, active, gone).WithProgress("Waiting for CI on the PR\nlong log")
	h.set(
		working,
		testIssue("n", "alpha", assistantwire.TodoBoardSectionKeyTodo, 2),
		testIssue("q", "alpha", assistantwire.TodoBoardSectionKeyNeedsYou, 3),
		testIssue("cw", "alpha", assistantwire.TodoBoardSectionKeyCanWait, 4),
		testIssue("r", "alpha", assistantwire.TodoBoardSectionKeyPendingReview, 5),
		testIssue("d1", "alpha", assistantwire.TodoBoardSectionKeyDone, 6),
		testIssue("d2", "alpha", assistantwire.TodoBoardSectionKeyDone, 7),
		testIssue("b1", "beta", assistantwire.TodoBoardSectionKeyTodo, 8),
	)
	board, err := c.projectBoard(ctx, "alpha", 1)
	if err != nil {
		t.Fatal(err)
	}
	if board.Project.ID != "alpha" {
		t.Fatalf("board = %+v", board)
	}
	want := boardCounts{Intake: 1, InProgress: 2, NeedsUser: 2, Done: 2, Open: 5}
	if board.Counts != want || board.DoneHidden != 1 || len(board.Issues) != 6 {
		t.Fatalf("counts = %+v (hidden %d, %d shown), want %+v", board.Counts, board.DoneHidden, len(board.Issues), want)
	}
	byID := map[string]boardIssue{}
	for _, bi := range board.Issues {
		byID[bi.ID] = bi
	}
	if _, other := byID["b1"]; other {
		t.Fatal("another project's Issue is on the board")
	}
	w := byID["w"]
	if w.Lane != assistantwire.ProjectIssueInProgress || w.Summary != "Waiting for CI on the PR" ||
		w.Agents.Count != 1 || w.Agents.DormantCount != 1 || !slices.Equal(w.Agents.Labels, []string{"Fix the sidebar"}) {
		t.Fatalf("working Issue = %+v", w)
	}
	if _, kept := byID["d2"]; !kept { // the newest done Issue stays
		t.Fatalf("done kept = %+v", board.Issues)
	}
	if byID["n"].Summary != "Notes of n" || byID["n"].Lane != assistantwire.ProjectIssueIntake ||
		byID["cw"].Lane != assistantwire.ProjectIssueNeedsUser || byID["r"].Lane != assistantwire.ProjectIssueInProgress {
		t.Fatalf("lanes = %+v", byID)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/Alpha/board?done_limit=5", nil)) // by name
	if rec.Code != http.StatusOK {
		t.Fatalf("GET board = %d %s", rec.Code, rec.Body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if _, grouped := got["streams"]; grouped || !strings.Contains(string(got["issues"]), `"d1"`) {
		t.Fatalf("board body = %s", rec.Body)
	}
	for path, code := range map[string]int{
		"/api/v1/projects/alpha/board?done_limit=-1": http.StatusBadRequest,
		"/api/v1/projects/missing/board":             http.StatusNotFound,
	} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Fatalf("GET %s = %d, want %d", path, rec.Code, code)
		}
	}
}

func TestIntakeSettingsRoutes(t *testing.T) {
	c, _, mux := newIntakeComponent(t, "alpha")
	do := func(method, path, body string) (int, map[string]json.RawMessage) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var out map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	if code, out := do("PUT", "/api/v1/projects/intake-settings", `{"interval_minutes":10,"cooldown_minutes":60}`); code != http.StatusOK || !strings.Contains(string(out["effective"]), `"interval_minutes":10`) {
		t.Fatalf("intake settings = %d %v", code, out)
	}
	if code, _ := do("PUT", "/api/v1/projects/intake-settings", `{"cooldown_minutes":1}`); code != http.StatusBadRequest {
		t.Fatalf("too short cooldown = %d", code)
	}
	if code, out := do("GET", "/api/v1/projects/intake-settings", ""); code != http.StatusOK || !strings.Contains(string(out["settings"]), `"cooldown_minutes":60`) {
		t.Fatalf("read settings = %d %v", code, out)
	}
	if got, _ := c.IntakeSettings(t.Context()); got.IntervalMinutes != 10 || got.CooldownMinutes != 60 {
		t.Fatalf("saved = %+v", got)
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
	c, h, _ := newIntakeComponent(t, "alpha", "beta", "old")
	rec := &intakeRecorder{}
	c.intake.wake = rec.wake
	if err := c.SaveIntakeSettings(ctx, assistantwire.ProjectIntakeSettings{MaxIssuesPerWake: 2, CooldownMinutes: 60}); err != nil {
		t.Fatal(err)
	}
	old, _ := c.projectStore().GetProject(ctx, "old")
	old.Status = "archived"
	if _, err := c.projectStore().UpdateProject(ctx, old); err != nil {
		t.Fatal(err)
	}
	live := db.TodoAgentRow{MachineID: "box", SessionID: "s1", LinkedAt: intakeT0}
	released := intakeT0
	ended := db.TodoAgentRow{MachineID: "box", SessionID: "s0", LinkedAt: intakeT0, ReleasedAt: &released}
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
	now := intakeT0.Add(time.Hour)
	told, err := c.intakePatrol(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || !slices.Equal(told["alpha"], []string{"new1", "new2"}) {
		t.Fatalf("told = %v", told)
	}
	text := rec.texts["alpha"][0]
	for _, want := range []string{"new1", "new2", "task_plan"} {
		if !strings.Contains(text, want) {
			t.Fatalf("intake text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "busy") || strings.Contains(text, "new3") || strings.Contains(text, "project_stream") {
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
	c, h, _ := newIntakeComponent(t, "alpha")
	rec := &intakeRecorder{fail: errors.New("manager offline")}
	c.intake.wake = rec.wake
	h.set(testIssue("n1", "alpha", assistantwire.TodoBoardSectionKeyTodo, 1))
	now := intakeT0.Add(time.Hour)
	if told, err := c.intakePatrol(ctx, now); err != nil || len(told) != 0 {
		t.Fatalf("failed turn = %v, %v", told, err)
	}
	if wakes, _ := c.intakeStore().ProjectIntakeWakes(ctx, "alpha"); len(wakes) != 0 {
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
	c, h, _ := newIntakeComponent(t, "alpha")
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
