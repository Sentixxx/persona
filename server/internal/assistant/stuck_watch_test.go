package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// autoRetryTask plans one supervised task whose start fails with startErr until fail starts have been tried, and
// waits for its start to settle: linked to an Agent, or failed for good.
func autoRetryTask(t *testing.T, s *Service, f *fakeHub, startErr error, fail int) Todo {
	t.Helper()
	s.startAutoRetry = []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond}
	s.taskRetry = time.Millisecond
	f.mu.Lock()
	f.failStart = startErr
	f.onStart = func(f *fakeHub, _ map[string]any) {
		if len(f.starts) > fail {
			f.failStart = nil // the passing failure is over
		}
	}
	f.mu.Unlock()
	t.Cleanup(func() {
		f.mu.Lock()
		f.failStart, f.onStart = nil, nil
		f.mu.Unlock()
	})
	known := map[string]bool{}
	for _, todo := range s.todosOf(context.Background(), "conv1") {
		known[todo.ID] = true
	}
	raw, err := json.Marshal(briefTask(map[string]any{"title": "build the sample report"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.toolTaskPlan(context.Background(), "conv1", raw); err != nil {
		t.Fatal(err)
	}
	var found Todo
	waitFor(t, "the task's start to settle", func() bool {
		for _, todo := range s.todosOf(context.Background(), "conv1") {
			if known[todo.ID] {
				continue
			}
			if len(todo.Agents) == 1 {
				found = todo
				return true
			}
			if todo.StartError != "" && todo.DoneAt != nil {
				if p, i, err := s.currentPlanAssignment(context.Background(), todo); err == nil && p.Tasks[i].Error != "" {
					found = todo
					return true
				}
			}
		}
		return false
	})
	return found
}

func startCount(f *fakeHub) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

func stuckSignals(list []superviseSignal, kind string) []superviseSignal {
	var out []superviseSignal
	for _, g := range list {
		if g.Kind == kind {
			out = append(out, g)
		}
	}
	return out
}

// assignSupervisor makes conversation to the task's explicitly assigned supervisor, apart from the main one.
func assignSupervisor(t *testing.T, s *Service, id, to string) {
	t.Helper()
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.Supervisor, v.SupervisorSource = to, "explicit"
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAutoRetryableStartSortsPassingFromDefinite(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{errors.New("session.start: context deadline exceeded"), true},
		{rpc.ErrClosed, true},
		{machineOffline("box"), true},
		{errors.New("upstream answered status 503: service unavailable"), true},
		{errors.New("gateway: HTTP 404 page not found"), true},
		{errors.New("node busy: too many concurrent starts, try again"), true},
		{errors.New("read tcp: connection reset by peer"), true},
		{errors.New("session.start: directory /code/none does not exist"), false},
		{errors.New("open /code/app: permission denied"), false},
		{errors.New("invalid launcher sample-launcher"), false},
		{errors.New("unknown launcher sample-launcher"), false},
		{errors.New("Failed to authenticate"), false},
		{errors.New("synthetic start failure"), false},
		{&rpc.Error{Code: "bad_request", Message: "session.start: missing cwd"}, false},
		{taskworkspace.Failure("operation_unknown", "start", "op1", "", "/ws"), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New(proto.CodeAgentStartStalled+": Codex exited\nCould not stop pane: context deadline exceeded")), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New("Codex exited during startup")), false},
		{taskworkspace.FailureReason("operation_unknown", "start", "op1", "", "/ws", errors.New("context deadline exceeded")), true},
		{taskworkspace.Failure("engine_start_failed", "start", "op1", "", "/ws"), false},
		{nil, false},
	} {
		if got := autoRetryableStart(tc.err); got != tc.want {
			t.Errorf("autoRetryableStart(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// A start that fails for a passing reason is retried by the hub after a wait, with no conversation involved; the
// second try starts it, the task never reads failed, nobody is woken, and its history keeps the retry and its reason.
func TestPassingStartFailureRetriesUntilItStarts(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("upstream answered status 503: service unavailable"), 1)
	if len(todo.Agents) != 1 || todo.StartError != "" || todo.DoneAt != nil {
		t.Fatalf("todo = %+v, want started on the automatic retry", todo)
	}
	if n := startCount(f); n != 2 {
		t.Fatalf("starts = %d, want the first and one automatic retry", n)
	}
	r := s.startAutoRetriesOf(context.Background(), todo.ID)
	if r == nil || r.Count != 1 || len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "503") {
		t.Fatalf("recorded retries = %+v", r)
	}
	p, i, err := s.currentPlanAssignment(context.Background(), todo)
	if err != nil || !strings.Contains(p.Tasks[i].Why, "503") {
		t.Fatalf("plan task why = %q (%v), want the automatic retry noted", p.Tasks[i].Why, err)
	}
	if got := s.stuckWatch(context.Background(), time.Now(), nil); len(got) != 0 {
		t.Fatalf("a started task woke someone: %+v", got)
	}
}

// Passing failures that outlast every automatic retry fail the task, which then wakes its own supervisor (not only
// the main conversation's snapshot), saying how many retries ran and why.
func TestPassingStartFailureExhaustsRetriesThenWakesTheSupervisor(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: context deadline exceeded"), 99)
	if todo.StartError == "" || todo.DoneAt == nil {
		t.Fatalf("todo = %+v, want a failed start", todo)
	}
	if n := startCount(f); n != 1+len(s.startAutoRetry) {
		t.Fatalf("starts = %d, want the first and %d automatic retries", n, len(s.startAutoRetry))
	}
	if r := s.startAutoRetriesOf(context.Background(), todo.ID); r == nil || r.Count != 3 {
		t.Fatalf("recorded retries = %+v", r)
	}
	assignSupervisor(t, s, todo.ID, "conv_lead")
	woke := stuckSignals(s.stuckWatch(context.Background(), time.Now(), nil), sigStuck)
	if len(woke) != 1 || woke[0].Todo != todo.ID || !strings.Contains(woke[0].Detail, "retried the start automatically 3 time(s)") {
		t.Fatalf("wake = %+v", woke)
	}
	if to := s.digestTo(context.Background(), s.settings(context.Background()), woke[0]); to != "conv_lead" {
		t.Fatalf("the wake goes to %q, want the task's supervisor", to)
	}
	if e, ok := s.digestEntry(context.Background(), woke[0], ""); !ok || e.Kind != sigStuck {
		t.Fatalf("digest entry = %+v, %v; a failed start's stuck wake must be told although it is stored done", e, ok)
	}
}

// A definite failure is not retried: its supervisor is woken at once, and when it does nothing with the task within
// stuckEscalateAfter, the main conversation is woken, once.
func TestDefiniteStartFailureWakesTheSupervisorThenEscalatesToMain(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	if n := startCount(f); n != 1 {
		t.Fatalf("starts = %d, want no automatic retry of a definite failure", n)
	}
	assignSupervisor(t, s, todo.ID, "conv_lead")
	ctx := context.Background()
	now := time.Now()
	woke := s.stuckWatch(ctx, now, nil)
	if len(woke) != 1 || woke[0].Kind != sigStuck || !strings.Contains(woke[0].Detail, "did not retry") {
		t.Fatalf("first pass = %+v", woke)
	}
	if got := s.stuckWatch(ctx, now.Add(time.Minute), nil); len(got) != 0 {
		t.Fatalf("the same stretch woke again: %+v", got)
	}
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter-time.Minute), nil); len(got) != 0 {
		t.Fatalf("escalated before the supervisor's time: %+v", got)
	}
	up := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+time.Minute), nil)
	if len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != "conv1" || up[0].Recipient != "conv_lead" {
		t.Fatalf("escalation = %+v", up)
	}
	if to := s.digestTo(ctx, s.settings(ctx), up[0]); to != "conv1" {
		t.Fatalf("the escalation goes to %q, want the main conversation", to)
	}
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+10*time.Minute), nil); len(got) != 0 {
		t.Fatalf("escalated twice: %+v", got)
	}
	waitFor(t, "the escalation in the main conversation", func() bool {
		for _, n := range f.notices() {
			if strings.Contains(n, todo.ID) && strings.Contains(n, "升级给主对话") { // i18n-ignore: the supervision prompt's words
				return true
			}
		}
		return false
	})
}

func TestStuckEscalationUsesOriginalWakeReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, blocker, wording string
		phase                  WakePhase
	}{
		{"hub queue", "still running a turn", "has yet to receive", WakeQueued()},
		{"legacy node queue", "receiving conversation’s queue", "has yet to receive", WakeQueued()},
		{"delivered", "waiting for the supervisor to act", "received the reminder", WakeDelivered()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietServiceOn(t, &memStore{})
			stopSupervisionTimers(s)
			ctx := t.Context()
			f.setLocale("en")
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			lead := proto.Session{SessionID: "conv_lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.mu.Lock()
			f.known[lead.SessionID] = true
			if tc.name == "legacy node queue" {
				f.omitSentItems = true
				f.assistantAnswer = func(map[string]any) map[string]any { return map[string]any{"queued": true} }
			}
			f.mu.Unlock()
			if tc.name == "hub queue" {
				lead.Status = proto.StatusWorking
			}
			f.setSessions("server", main, lead)
			todo, err := s.createTodo(ctx, "Overdue sample", "Review the sample", main.SessionID, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, todo.ID, main.SessionID, []string{"Reviewed the sample"}, 0); err != nil {
				t.Fatal(err)
			}
			assignSupervisor(t, s, todo.ID, lead.SessionID)
			wakeAt := time.Now().Add(-time.Minute)
			setTodoDue(t, s, todo.ID, wakeAt.Add(-time.Minute))
			if woke := s.stuckWatch(ctx, wakeAt, nil); len(woke) != 1 || woke[0].Kind != sigStuck {
				t.Fatalf("initial wake = %+v", woke)
			}
			s.sendDigest(ctx)
			at := wakeAt.Add(stuckEscalateAfter + time.Minute)
			up := s.stuckWatch(ctx, at, nil)
			if len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != main.SessionID {
				t.Fatalf("escalation = %+v", up)
			}
			wake := up[0].WakeDelivery
			if wake == nil || wake.Phase != tc.phase || wake.QueueAgeSeconds <= 0 || !strings.Contains(wake.Blocker, tc.blocker) {
				t.Fatalf("wake delivery = %+v", wake)
			}
			entry, ok := s.digestEntry(ctx, up[0], "")
			if !ok || !strings.Contains(s.renderQueuedDigest(ctx, main.SessionID, []prompts.SuperviseEntry{entry}), tc.wording) {
				t.Fatalf("main conversation escalation = %+v", entry)
			}
			if tc.name == "legacy node queue" {
				// The receiving conversation resumes manually and writes the input, with its original relay ID.
				texts := f.sentTexts(lead.SessionID)
				if len(texts) != 1 {
					t.Fatalf("send count = %d, want one", len(texts))
				}
				f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: texts[0], TS: time.Now()})
				advanceRelayLook(t, s, lead.SessionID, 0)
				drainRelayTest(t, s, lead)
				if s.queuedFor(lead.SessionID) != 0 || f.sentTo(lead.SessionID) != 1 {
					t.Fatal("recovery did not confirm the original wake without resending")
				}
			}
			s.stuck.mu.Lock()
			s.stuck.loaded = false // read the incident from storage on the next pass
			s.stuck.mu.Unlock()
			if again := s.stuckWatch(ctx, at.Add(time.Minute), nil); len(again) != 0 {
				t.Fatalf("repeat escalation after reload = %+v", again)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.stopped) != 0 {
				t.Fatalf("escalation stopped a conversation: %v", f.stopped)
			}
		})
	}
}

// A supervisor that acts on the woken task in time keeps the incident from escalating.
func TestStuckWakeHandledInTimeIsNotEscalated(t *testing.T) {
	s, f, _ := failedStartReviewService(t, false)
	todo := autoRetryTask(t, s, f, errors.New("session.start: directory /code/none does not exist"), 99)
	ctx := context.Background()
	now := time.Now()
	if got := s.stuckWatch(ctx, now, nil); len(got) != 1 {
		t.Fatalf("first pass = %+v", got)
	}
	acted := now.Add(10 * time.Minute)
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.FollowedUpAt = &acted; return true }); err != nil {
		t.Fatal(err)
	}
	if got := s.stuckWatch(ctx, now.Add(stuckEscalateAfter+time.Minute), nil); len(got) != 0 {
		t.Fatalf("a handled wake was escalated or repeated: %+v", got)
	}
	// Still not started an hour after its supervisor's action: it is woken again, as a new stretch.
	again := stuckSignals(s.stuckWatch(ctx, acted.Add(stuckAfter+time.Minute), nil), sigStuck)
	if len(again) != 1 {
		t.Fatalf("no new wake for a failed start still not taken up: %+v", again)
	}
}

func stuckLedgerTask(now time.Time) Todo {
	return Todo{ID: "todo_sample", Title: "sample", CreatedAt: now.Add(-3 * time.Hour),
		Supervision: &Supervision{Supervisor: "conv1", UpdatedAt: now.Add(-3 * time.Hour)}}
}

func TestStuckOfOpenTasks(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	worker := TodoAgent{MachineID: "box", SessionID: "s1", LinkedAt: now.Add(-3 * time.Hour)}
	session := func(state string, moved time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: "s1", State: state, UpdatedAt: now.Add(-moved)}
	}
	for _, tc := range []struct {
		name     string
		edit     func(*Todo)
		agents   []proto.Session
		starting bool
		progress time.Time
		want     string // "" not stuck
	}{
		{name: "never started for over an hour", want: stuckNotStarted},
		{name: "a start still queued or on its way", starting: true},
		{name: "handed out under an hour ago", edit: func(t *Todo) { t.CreatedAt = now.Add(-50 * time.Minute) }},
		{name: "its agent stopped long ago", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateIdle, 70*time.Minute)}, want: stuckStopped},
		{name: "its agent waits for a usage limit reset", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} }, agents: []proto.Session{limitTurn("s1", now.Add(time.Hour), false)}},
		{name: "its agent was closed", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} }, want: stuckStopped},
		{name: "working with no progress for over an hour", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}, want: stuckNoProgress},
		{name: "working and moved recently", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 5*time.Minute)}},
		{name: "real progress seen recently", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}, progress: now.Add(-10 * time.Minute)},
		{name: "a report recently", edit: func(t *Todo) {
			t.Agents = []TodoAgent{worker}
			t.Supervision.Progress = &TaskProgress{Kind: "progress", At: now.Add(-5 * time.Minute)}
		}, agents: []proto.Session{session(proto.StateWorking, 65*time.Minute)}},
		{name: "waiting for an answer", edit: func(t *Todo) { t.Agents = []TodoAgent{worker} },
			agents: []proto.Session{session(proto.StateNeedsYou, 3*time.Hour)}},
		{name: "parked until a time still to come", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(2 * time.Hour)}}
		}},
		{name: "parked and its time long gone", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(-2 * time.Hour)}}
		}, want: stuckNotStarted},
		{name: "parked, its time came only minutes ago", edit: func(t *Todo) {
			t.Supervision.State = reviewParked
			t.Supervision.Reviews = []TaskReview{{At: now.Add(-3 * time.Hour), Verdict: reviewParked, Until: now.Add(-5 * time.Minute)}}
		}},
		{name: "a decision with the owner", edit: func(t *Todo) { t.Supervision.State = reviewNeedsUser }},
		{name: "the owner's check", edit: func(t *Todo) { t.Supervision.State = reviewUserCheck }},
		{name: "waiting for review", edit: func(t *Todo) { t.Supervision.State = reviewPending }},
		{name: "its supervisor acted recently", edit: func(t *Todo) {
			at := now.Add(-20 * time.Minute)
			t.Supervision.FollowedUpAt = &at
		}},
		{name: "not supervised", edit: func(t *Todo) { t.Supervision = nil }},
		{name: "cancelled", edit: func(t *Todo) {
			at := now.Add(-2 * time.Hour)
			t.CancelledAt = &at
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			todo := stuckLedgerTask(now)
			if tc.edit != nil {
				tc.edit(&todo)
			}
			c, ok := stuckOf(todo, tc.agents, tc.starting, tc.progress, now)
			if got := map[bool]string{true: c.cause}[ok]; got != tc.want {
				t.Fatalf("stuck = %q (%+v), want %q", got, c, tc.want)
			}
		})
	}
}

// An open supervised task with no Agent progress for over an hour wakes its supervisor, then the main conversation
// 30 minutes later; parking it until a time still to come ends the stretch and wakes nobody.
func TestStuckWatchWakesForASilentOpenTaskThenEscalates(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "sample silent task", "do the sample work", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "conv1", []string{"the sample is done"}, 0); err != nil {
		t.Fatal(err)
	}
	assignSupervisor(t, s, todo.ID, "conv_lead")
	start := time.Now()
	if got := s.stuckWatch(ctx, start.Add(30*time.Minute), nil); len(got) != 0 {
		t.Fatalf("woke before an hour without progress: %+v", got)
	}
	woke := s.stuckWatch(ctx, start.Add(stuckAfter+time.Minute), nil)
	if len(woke) != 1 || woke[0].Kind != sigStuck || !strings.Contains(woke[0].Detail, "no Agent has started") {
		t.Fatalf("wake = %+v", woke)
	}
	if to := s.digestTo(ctx, s.settings(ctx), woke[0]); to != "conv_lead" {
		t.Fatalf("the wake goes to %q, want its supervisor", to)
	}
	up := s.stuckWatch(ctx, start.Add(stuckAfter+stuckEscalateAfter+2*time.Minute), nil)
	if len(up) != 1 || up[0].Kind != sigStuckEscalated || up[0].To != "conv1" {
		t.Fatalf("escalation = %+v", up)
	}

	parked, err := s.createTodo(ctx, "sample parked task", "wait for the sample event", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, parked.ID, "conv1", []string{"the event came"}, 0); err != nil {
		t.Fatal(err)
	}
	late := start.Add(3 * time.Hour)
	if _, _, err := s.updateSupervision(ctx, parked.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: start, Verdict: reviewParked, Until: late.Add(time.Hour), WaitingOn: parkSomeoneElse, Parks: 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	for _, g := range s.stuckWatch(ctx, late, nil) {
		if g.Todo == parked.ID {
			t.Fatalf("a task parked until a time still to come was told stuck: %+v", g)
		}
	}
}

func TestUserCheckSuppressesQueuedAndFreshStuck(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	for _, cause := range []string{stuckOverdue, stuckStopped} {
		t.Run(cause, func(t *testing.T) {
			s.updateStuckLedger(t.Context(), func(doc *stuckLedger) bool {
				doc.Incidents = map[string]*stuckIncident{todo.ID: {Key: cause, Cause: cause, WokeAt: now}}
				return true
			})
			setState := func(state string) {
				t.Helper()
				if _, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
					v.State = state
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			signals := []superviseSignal{
				{Todo: todo.ID, Kind: sigStuck, Key: cause},
				{Todo: todo.ID, Kind: sigStuckEscalated, Key: "escalated@" + cause},
			}
			setState(reviewRework)
			if !s.stuckSignalHolds(t.Context(), signals[0]) {
				t.Fatal("fixture must have a live stuck incident")
			}
			setState(reviewUserCheck)
			for _, g := range signals {
				if _, ok := s.digestEntryRecheck(t.Context(), g, "", true); ok {
					t.Fatalf("%s survived user verification", g.Kind)
				}
			}
			if got := s.stuckWatch(t.Context(), now.Add(2*time.Hour), nil); len(got) != 0 {
				t.Fatalf("watch emitted during owner verification: %+v", got)
			}
		})
	}
}

// MovingWithin decides whether a task past a deadline the hub derived from its estimate still counts as moving, so
// the overdue check holds back (only for a derived deadline; an explicit one is the caller's to keep).
func TestMovingWithin(t *testing.T) {
	now := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	window := time.Hour
	recent, stale := now.Add(-10*time.Minute), now.Add(-2*time.Hour)
	working := func(at time.Time) proto.Session {
		return proto.Session{Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: at}
	}
	idle := func(at time.Time) proto.Session {
		return proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: at}
	}
	for _, tc := range []struct {
		name     string
		agents   []proto.Session
		progress []time.Time
		want     bool
	}{
		{"working with recent session activity", []proto.Session{working(recent)}, nil, true},
		{"working with a recent progress report", []proto.Session{working(stale)}, []time.Time{stale, recent}, true},
		{"working with a recently linked agent", []proto.Session{working(stale)}, []time.Time{recent}, true},
		{"working but silent past the window", []proto.Session{working(stale)}, []time.Time{stale}, false},
		{"exactly at the window is silent", []proto.Session{working(now.Add(-window))}, nil, false},
		{"stopped agent with recent progress", []proto.Session{idle(recent)}, []time.Time{recent}, false},
		{"offline agent with live background work", []proto.Session{func() proto.Session {
			c := working(recent)
			c.Status = proto.StatusOffline
			c.Subagents = []proto.Subagent{{Running: true}}
			return c
		}()}, []time.Time{recent}, false},
		{"stopped agent with a running workflow", []proto.Session{func() proto.Session {
			c := idle(stale)
			c.Workflows = []proto.Workflow{{Status: proto.WorkflowRunning}}
			return c
		}()}, nil, true},
		{"stopped agent with a running subagent", []proto.Session{func() proto.Session {
			c := idle(stale)
			c.Subagents = []proto.Subagent{{Running: true}}
			return c
		}()}, nil, true},
		{"stopped agent with a live monitor", []proto.Session{func() proto.Session {
			c := idle(stale)
			until := now.Add(time.Hour)
			c.Background = []proto.BackgroundTask{{Kind: "monitor", ExpiresAt: &until}}
			return c
		}()}, nil, true},
		{"stopped agent with an expired monitor", []proto.Session{func() proto.Session {
			c := idle(stale)
			until := now.Add(-time.Minute)
			c.Background = []proto.BackgroundTask{{Kind: "monitor", ExpiresAt: &until}}
			return c
		}()}, nil, false},
		{"one working agent among stopped ones", []proto.Session{idle(stale), working(recent)}, nil, true},
		{"no agents, recent progress", nil, []time.Time{recent}, false},
		{"no agents at all", nil, nil, false},
	} {
		if got := movingWithin(tc.agents, tc.progress, now, window); got != tc.want {
			t.Errorf("%s: MovingWithin = %v, want %v", tc.name, got, tc.want)
		}
	}
}
