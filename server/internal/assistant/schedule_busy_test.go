package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A scheduled task's conversation that waits for the user (a terminal dialog, an approval card) is busy: the next run
// is skipped, not sent into it. The node's own list has no unified state; the manager's has.
func TestSessionBusyWhileItWaitsForTheUser(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	now := time.Now().UTC()
	ft.sessions("mac",
		proto.Session{SessionID: "dialog", Status: proto.StatusBlocked, UpdatedAt: now},
		proto.Session{SessionID: "card", Status: proto.StatusDone, UpdatedAt: now},
		proto.Session{SessionID: "done", Status: proto.StatusDone, UpdatedAt: now})
	wctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = s.waitInteraction(wctx, proto.Interaction{ID: "ix_card", MachineID: "mac", SessionID: "card",
			Kind: proto.IxPermission, OutwardWrite: true, Summary: "Bash: rm -rf build", ExpiresAt: now.Add(time.Minute)})
	}()
	waitFor(t, "the approval card", func() bool { _, ok := s.pendingIx("ix_card"); return ok })
	ctx := context.Background()
	if !s.sessionBusy(ctx, "mac", "dialog") {
		t.Error("held by a terminal dialog: busy")
	}
	if !s.sessionBusy(ctx, "mac", "card") {
		t.Error("waiting on an approval card: busy")
	}
	if s.sessionBusy(ctx, "mac", "done") {
		t.Error("a finished turn is not busy")
	}
}

func codedBusy(code, delivered, reason string, retryable *bool) error {
	data := map[string]any{"reason": reason}
	if delivered != "" {
		data["delivered"] = delivered
	}
	if retryable != nil {
		data["retryable"] = *retryable
	}
	raw, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: "busy", Data: raw}
}

// TestIsBusyRefusalClassifiesTheBusyContract covers A-T4: the structured busy contract, the legacy node bare
// sentinel, the adapter/runtime busy codes, and the negative cases that must keep the conservative path.
func TestIsBusyRefusalClassifiesTheBusyContract(t *testing.T) {
	retry := true
	noRetry := false
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"structured conversation busy none", codedBusy(assistantwire.CodeConversationBusy, "none", "runner_still_running", &retry), true},
		{"structured busy retire timeout", codedBusy(assistantwire.CodeConversationBusy, "none", "runner_retire_timeout", &retry), true},
		{"legacy node bare text", errors.New("runner conversation still running"), true},
		{"legacy text wrapped", func() error {
			return errors.New("assistant.send: runner conversation still running")
		}(), true},
		{"adapter busy none", codedBusy("adapter_busy", "none", "adapter", &retry), true},
		{"compacting none", codedBusy(assistantwire.CodeConversationCompacting, "none", "compaction", nil), true},
		{"runtime away none", codedBusy("runtime_away", "none", "away", nil), true},
		{"handover none", codedBusy("handover", "none", "handover", nil), true},
		{"node restarting none", codedBusy("node_restarting", "none", "restart", nil), true},
		{"agy pool full none", codedBusy("agy_pool_full", "none", "pool", &retry), true},
		{"agy upgrading none", codedBusy("agy_upgrading", "none", "upgrade", nil), true},
		{"agy cold start timeout none", codedBusy("agy_cold_start_timeout", "none", "cold", nil), true},
		{"runtimebusy generic retryable none", codedBusy("some_runtime_busy", "none", "x", &retry), true},

		{"nil", nil, false},
		{"plain lost rpc error", errors.New("rpc: connection closed"), false},
		{"context deadline", context.DeadlineExceeded, false},
		{"busy but delivery unknown", codedBusy(assistantwire.CodeConversationBusy, "unknown", "runner_still_running", &retry), false},
		{"busy but delivery yes", codedBusy(assistantwire.CodeConversationBusy, "yes", "runner_still_running", &retry), false},
		{"generic runtime refusal not retryable", codedBusy("some_runtime_busy", "none", "x", &noRetry), false},
		{"conversation gone", errors.New("conversation chat-1 is gone"), false},
		{"model invalid confirmed none", codedBusy("err_model_invalid", "none", "model", nil), false},
		{"setup code confirmed none", codedBusy("launcher_missing", "none", "setup", nil), false},
		{"cancelled runtime", codedBusy("cancelled", "none", "cancel", nil), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isScheduleBusyRefusal(tc.err); got != tc.want {
				t.Fatalf("isScheduleBusyRefusal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestClassifyDispatchErrorKinds(t *testing.T) {
	retry := true
	if got := classifyScheduleDispatchError(codedBusy(assistantwire.CodeConversationBusy, "none", "x", &retry)); got != scheduleDispatchErrBusyDefer {
		t.Fatalf("busy kind = %v", got)
	}
	if got := classifyScheduleDispatchError(errors.New("runner conversation still running")); got != scheduleDispatchErrBusyDefer {
		t.Fatalf("legacy kind = %v", got)
	}
	if got := classifyScheduleDispatchError(codedBusy("err_model_invalid", "none", "x", nil)); got != scheduleDispatchErrConfirmedFailed {
		t.Fatalf("confirmed failed kind = %v", got)
	}
	if got := classifyScheduleDispatchError(context.DeadlineExceeded); got != scheduleDispatchErrUnknown {
		t.Fatalf("unknown kind = %v", got)
	}
	if got := classifyScheduleDispatchError(nil); got != scheduleDispatchErrUnknown {
		t.Fatalf("nil kind = %v", got)
	}
}

// TestBusyRetryDelayLadder verifies the bounded 10s->15s->30s->30s backoff.
func TestBusyRetryDelayLadder(t *testing.T) {
	want := []time.Duration{10 * time.Second, 15 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	for attempt, wantDelay := range want {
		if got := scheduleBusyRetryDelay(attempt); got != wantDelay {
			t.Fatalf("scheduleBusyRetryDelay(%d) = %v, want %v", attempt, got, wantDelay)
		}
	}
	if got := scheduleBusyRetryDelay(-1); got != 10*time.Second {
		t.Fatalf("scheduleBusyRetryDelay(-1) = %v, want 10s", got)
	}
}

// TestBusyWaitBudgetTable verifies the per-repeat budgets from the design.
func TestBusyWaitBudgetTable(t *testing.T) {
	tests := []struct {
		repeat       string
		everyMinutes int
		want         time.Duration
	}{
		{"once", 0, 30 * time.Minute},
		{"daily", 0, 30 * time.Minute},
		{"cron", 0, 30 * time.Minute},
		{"", 0, 30 * time.Minute},
		{"interval", 10, 10 * time.Minute},
		{"interval", 1, 5 * time.Minute},
		{"interval", 0, 5 * time.Minute},
		{"interval", 60, 30 * time.Minute},
		{"interval", 120, 30 * time.Minute},
		{"interval", 30, 30 * time.Minute},
		{"interval", 5, 5 * time.Minute},
	}
	for _, tc := range tests {
		got := scheduleBusyWaitBudget(tc.repeat, tc.everyMinutes)
		if got != tc.want {
			t.Fatalf("scheduleBusyWaitBudget(%q, %d) = %v, want %v", tc.repeat, tc.everyMinutes, got, tc.want)
		}
	}
}

// TestDispatchOnceIDDeterministic verifies the deterministic sched- prefixed key and its stability across retries.
func TestDispatchOnceIDDeterministic(t *testing.T) {
	due := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	started := due.Add(2 * time.Second)
	first := scheduleOnceID("task-1", due, started)
	second := scheduleOnceID("task-1", due, started)
	if first != second {
		t.Fatalf("DispatchOnceID not deterministic: %q vs %q", first, second)
	}
	if len(first) <= len("sched-") || first[:len("sched-")] != "sched-" {
		t.Fatalf("DispatchOnceID = %q, want sched- prefix", first)
	}
	if scheduleOnceID("task-1", due, started) == scheduleOnceID("task-2", due, started) {
		t.Fatal("different task ids must produce different once ids")
	}
	if scheduleOnceID("task-1", due, started) == scheduleOnceID("task-1", due.Add(time.Second), started) {
		t.Fatal("different due times must produce different once ids")
	}
	// It is built on the existing scheduleWaitID identity, so the occurrence id stays the same core.
	want := "sched-" + scheduleWaitID("task-1", due, started)
	if first != want {
		t.Fatalf("DispatchOnceID = %q, want %q", first, want)
	}
}

func busyScheduleService(t *testing.T, hub *fakeHub, store Store) *Service {
	t.Helper()
	hub.ownModels = true
	service := newServiceOn(t, hub, store)
	noDirectionsTimers(service)
	ctx, cancel := context.WithCancel(t.Context())
	service.running.Store(&ctx)
	t.Cleanup(cancel)
	return service
}

func busySourceTask(now time.Time) Task {
	return Task{ID: "job", Prompt: "Check files", Repeat: repeatOnce, Enabled: true, At: now.Add(-time.Minute),
		MachineID: "server", SessionID: "chat-1"}
}

func busySourceSends(hub *fakeHub, first error) chan map[string]any {
	calls := make(chan map[string]any, 10)
	hub.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		calls <- params
		err := first
		first = nil
		return nil, err
	})
	return calls
}

func checkBusySourceSend(t *testing.T, calls chan map[string]any, once string) {
	t.Helper()
	select {
	case params := <-calls:
		if params["session_id"] != "chat-1" || params["once_id"] != once || len(calls) != 0 {
			t.Fatalf("expected one source send with %s, got %+v and %d extra", once, params, len(calls))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no scheduled send")
	}
}

func busyDispatchWaits(t *testing.T, service *Service) []delayedWait {
	t.Helper()
	doc, err := service.readDelayedWaits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return doc.Waits
}

func TestOneOffSourceFollowupHoldsWhileWorkingAndWakesOnIdle(t *testing.T) {
	hub := readyHub()
	service := busyScheduleService(t, hub, &memStore{})
	now := time.Now()
	task := busySourceTask(now)
	sc := setTasks(service, task)
	wake := sc.wakeup()
	calls := busySourceSends(hub, nil)
	hub.setSessions("server", proto.Session{SessionID: "chat-1", Status: proto.StatusWorking})
	service.runDue(t.Context(), now)
	sc.inflight.Wait()
	current, _ := taskByID(service, task.ID)
	if !current.Enabled || !current.LastRun.IsZero() || len(calls) != 0 || len(busyDispatchWaits(t, service)) != 0 || len(waitRuns(t, service, 0)) != 0 {
		t.Fatalf("working source consumed the task: %+v", current)
	}
	idle := proto.Session{SessionID: "chat-1"}
	hub.setSessions("server", idle)
	service.wakeBusySchedules("other", []proto.Session{idle})
	if len(wake) != 0 {
		t.Fatal("another machine woke this task")
	}
	service.wakeBusySchedules("server", []proto.Session{idle})
	select {
	case <-wake:
	default:
		t.Fatal("idle source did not wake the scheduler")
	}
	service.runDue(t.Context(), now)
	sc.inflight.Wait()
	checkBusySourceSend(t, calls, scheduleOnceID(task.ID, task.At, now))
}

func TestOneOffSourceFollowupTOCTOUBusyDefersDurablyAcrossRestart(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		err     error
		restart bool
	}{
		{"structured", codedBusy(assistantwire.CodeConversationBusy, "none", "runner_still_running", nil), false},
		{"legacy", errors.New("runner conversation still running"), false},
		{"restart", codedBusy(assistantwire.CodeConversationBusy, "none", "runner_retire_timeout", nil), true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			hub, store := readyHub(), &memStore{}
			service := busyScheduleService(t, hub, store)
			now := time.Now()
			task := busySourceTask(now)
			sc := setTasks(service, task)
			calls := busySourceSends(hub, scenario.err)
			service.runDue(t.Context(), now)
			sc.inflight.Wait()
			once := scheduleOnceID(task.ID, task.At, now)
			checkBusySourceSend(t, calls, once)
			waits := busyDispatchWaits(t, service)
			if len(waits) != 1 || waits[0].Dispatch == nil || waits[0].Dispatch.Attempts != 1 || waits[0].Claim != "" || len(waitRuns(t, service, 0)) != 0 {
				t.Fatalf("expected one pending busy dispatch without a failed run: %+v", waits)
			}
			if scenario.restart {
				service = busyScheduleService(t, hub, store)
				if !service.restoreDelayedWaits(t.Context()) {
					t.Fatal("could not restore the pending dispatch")
				}
			}
			service.wakeBusySchedules("server", []proto.Session{{SessionID: "chat-1"}})
			checkBusySourceSend(t, calls, once)
			service.sched.inflight.Wait()
			if len(busyDispatchWaits(t, service)) != 0 || len(calls) != 0 || waitRuns(t, service, 1)[0].Status != runOK {
				t.Fatal("retry failed, repeated or left a pending wait")
			}
		})
	}
}

func TestOneOffBusyBudgetExhaustedAlertsExplicitly(t *testing.T) {
	hub := readyHub()
	service := busyScheduleService(t, hub, &memStore{})
	now := time.Now()
	task := busySourceTask(now)
	task.Enabled, task.LastRun = false, now
	setTasks(service, task)
	calls := busySourceSends(hub, codedBusy("busy", "none", "runner_retire_timeout", nil))
	service.dispatchDueTask(task, scheduledDispatch{TaskID: task.ID, Due: task.At, StartedAt: now, BusySince: now.Add(-31 * time.Minute)}, "")
	checkBusySourceSend(t, calls, scheduleOnceID(task.ID, task.At, now))
	run := waitRuns(t, service, 1)[0]
	if run.Status != runFailed || run.DeliveryUnknown || len(hub.pushed()) != 1 || len(busyDispatchWaits(t, service)) != 0 {
		t.Fatalf("expected explicit failure with a single alert: %+v, pushes %+v", run, hub.pushed())
	}
}

func TestRecurringSourceTaskBusyDedupNoPileup(t *testing.T) {
	for _, repeat := range []string{repeatInterval, repeatDaily} {
		t.Run(repeat, func(t *testing.T) {
			hub := readyHub()
			service := busyScheduleService(t, hub, &memStore{})
			now := time.Now().Truncate(time.Minute)
			task := busySourceTask(now)
			task.Repeat, task.EveryMinutes = repeat, 5
			task.Time = task.At.In(service.location(t.Context())).Format("15:04")
			task.LastRun = now.Add(-2 * time.Hour)
			sc := setTasks(service, task)
			calls := busySourceSends(hub, nil)
			hub.setSessions("server", proto.Session{SessionID: "chat-1", Starting: true})
			for minute := range 45 {
				service.runDue(t.Context(), now.Add(time.Duration(minute)*time.Minute))
			}
			sc.inflight.Wait()
			current, _ := taskByID(service, task.ID)
			if len(calls) != 0 || !current.At.Equal(task.At) || !current.LastRun.Equal(task.LastRun) || len(busyDispatchWaits(t, service)) != 0 {
				t.Fatalf("busy source did not hold its occurrence: %+v", current)
			}
			hub.setSessions("server", proto.Session{SessionID: "chat-1"})
			resume := now.Add(45 * time.Minute)
			service.runDue(t.Context(), resume)
			sc.inflight.Wait()
			service.runDue(t.Context(), resume)
			sc.inflight.Wait()
			runs := waitRuns(t, service, 1)
			if len(runs) != 1 {
				t.Fatalf("got %d runs, want one", len(runs))
			}
			if repeat == repeatDaily {
				if runs[0].Status != runSkipped || len(calls) != 0 {
					t.Fatalf("missed daily run: %+v", runs)
				}
			} else {
				checkBusySourceSend(t, calls, scheduleOnceID(task.ID, task.At, resume))
				current, _ = taskByID(service, task.ID)
				if !current.At.Equal(resume.Add(5 * time.Minute)) {
					t.Fatalf("interval next run: %v", current.At)
				}
			}
		})
	}
}

func TestRecurringOwnSessionStillSkipsOnOwnRun(t *testing.T) {
	hub := readyHub()
	service := busyScheduleService(t, hub, &memStore{})
	task := Task{ID: "routine", Repeat: repeatInterval, RunMachineID: "server", RunSessionID: "own-1", Prompt: "Check files"}
	setTasks(service, task)
	hub.setSessions("server", proto.Session{SessionID: "own-1", State: proto.StateNeedsYou})
	for _, manual := range []bool{true, false} {
		run := ScheduleRun{RefID: task.ID, Manual: manual}
		if err := service.skipOwnSessionBusy(t.Context(), task, run, Device{ID: "server"}, manual); !errors.Is(err, errTaskBusy) {
			t.Fatalf("own-session busy: %v", err)
		}
		if manual && len(hub.pushed()) != 0 {
			t.Fatal("manual skip sent a waiting notice")
		}
	}
	for _, run := range waitRuns(t, service, 2) {
		if run.Status != runSkipped || run.SessionID != "own-1" || run.MachineID != "server" {
			t.Fatalf("unexpected busy skip: %+v", run)
		}
	}
	if pushes := hub.pushed(); len(pushes) != 1 || pushes[0].SessionID != "own-1" || pushes[0].Title == "" || pushes[0].Body == "" {
		t.Fatalf("expected one waiting notice: %+v", pushes)
	}
}

func TestScheduledDispatchCarriesDeterministicOnceID(t *testing.T) {
	hub := readyHub()
	service := busyScheduleService(t, hub, &memStore{})
	now := time.Now()
	task := busySourceTask(now)
	setTasks(service, task)
	calls := busySourceSends(hub, codedBusy("busy", "none", "runner_still_running", nil))
	service.runDue(t.Context(), now)
	service.sched.inflight.Wait()
	once := scheduleOnceID(task.ID, task.At, now)
	checkBusySourceSend(t, calls, once)
	waits := busyDispatchWaits(t, service)
	if len(waits) != 1 || waits[0].Dispatch == nil {
		t.Fatal("missing dispatch wait")
	}
	service.retryScheduleWait(t.Context(), waits[0], true)
	service.retryScheduleWait(t.Context(), waits[0], true)
	checkBusySourceSend(t, calls, once)
	claimed := waits[0]
	claimed.Claim = "interrupted-after-recording"
	if err := service.persistScheduledRetry(t.Context(), claimed); err != nil {
		t.Fatal(err)
	}
	if !service.restoreDelayedWaits(t.Context()) || len(busyDispatchWaits(t, service)) != 0 {
		t.Fatal("did not clear an already recorded dispatch")
	}
	if runs := waitRuns(t, service, 1); len(runs) != 1 || runs[0].Status != runOK || len(calls) != 0 {
		t.Fatalf("recorded dispatch settled twice: %+v", runs)
	}
}
