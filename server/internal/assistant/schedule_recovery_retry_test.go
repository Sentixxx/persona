package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTransientBackoffDelayWithHintAndJitter(t *testing.T) {
	service := &Service{runRetry: 30 * time.Second}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seen := map[time.Duration]bool{}
	for range 25 {
		delay := service.scheduledRetryDelay("API Error: 429 Please try again in 90s", now)
		if delay < 90*time.Second || delay > 112500*time.Millisecond {
			t.Fatalf("delay with hint = %s, want 90s to 112.5s", delay)
		}
		seen[delay] = true
	}
	if len(seen) < 2 {
		t.Fatal("retry jitter did not vary")
	}
	if delay := service.scheduledRetryDelay("API Error: 429 Retry-After: 86400", now); delay != 15*time.Minute {
		t.Fatalf("huge hint clamped to %s, want 15m", delay)
	}
	if delay := service.scheduledRetryDelay("API Error: 401 Unauthorized Retry-After: 86400", now); delay != 30*time.Second {
		t.Fatalf("permanent failure changed the existing delay to %s", delay)
	}
	if delay := service.scheduledRetryDelay("API Error: 503 Retry-After: soon", now); delay != 30*time.Second {
		t.Fatalf("invalid retry hint changed the existing delay to %s", delay)
	}
	if delay := service.scheduledRetryDelay(`API Error: 503 {"error":{"resets_at":"2099-01-01T00:00:00Z"}}`, now); delay != 30*time.Second {
		t.Fatalf("corrupt recovery timestamp changed the existing delay to %s", delay)
	}
}

func emptyTestTask(now time.Time) Task {
	return Task{ID: "job", Title: "Routine", Prompt: "Check status", Repeat: repeatInterval, EveryMinutes: 60,
		Enabled: true, MachineID: "server", SessionID: "s1", LastRun: now, At: now.Add(time.Hour)}
}

func newEmptyAnswerHarness(task Task, store *memStore) (*Service, *fakeHub) {
	hub := readyHub()
	hub.known["s1"] = true
	hub.setItems(proto.Item{ID: "before", Role: "assistant", Kind: "turn_duration"})
	service := New(Options{Hub: hub, Store: func() Store { return store }})
	service.turnPoll = time.Second
	setTasks(service, task)
	hub.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
	return service, hub
}

func finishEmptyAnswerDispatch(hub *fakeHub) {
	synctest.Wait()
	hub.setItems(proto.Item{ID: "result", Role: "assistant", Kind: proto.KindText, Text: "All good"},
		proto.Item{ID: "finished", Role: "assistant", Kind: "turn_duration"})
	time.Sleep(5 * time.Second)
	synctest.Wait()
}

func watchEmptyRun(t *testing.T, service *Service, hub *fakeHub, task Task, replayReply string) Task {
	t.Helper()
	now := time.Now().UTC()
	task.LastRun = now
	setTasks(service, task)
	run := ScheduleRun{Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now, of: now,
		Status: runOK, MachineID: "server", SessionID: "s1"}
	run.ID = service.recordRun(run)
	session := proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, UpdatedAt: now}
	start := func() {
		session.Status, session.State = proto.StatusWorking, proto.StateWorking
		hub.setSessions("server", session)
	}
	end := func(prompt, reply, suffix string) {
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		hub.setItems(proto.Item{ID: "ask" + suffix, Kind: proto.KindText, Role: "user", Text: prompt},
			proto.Item{ID: "reply" + suffix, Role: "assistant", Kind: proto.KindText, Text: reply},
			proto.Item{ID: "end" + suffix, Role: "assistant", Kind: "turn_duration"})
		session.Status, session.State, session.UpdatedAt = proto.StatusDone, proto.StateIdle, time.Now().UTC()
		hub.setSessions("server", session)
	}
	before := hub.sent()
	start()
	go service.watchScheduledRun(run, task, Device{ID: "server", Name: "server", Online: true})
	end(task.Prompt, "", run.ID)
	time.Sleep(runRetryDelay + 10*time.Second)
	synctest.Wait()
	if hub.sent() > before {
		start()
		end(hub.lastSend(t)["text"].(string), replayReply, run.ID+"-retry")
	}
	time.Sleep(6 * time.Minute)
	synctest.Wait()
	got, _ := taskByID(service, task.ID)
	return got
}

func TestEmptyAnswersBackOffThenStopAutomaticRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := emptyTestTask(time.Now().UTC())
		service, hub := newEmptyAnswerHarness(task, &memStore{})
		got := watchEmptyRun(t, service, hub, task, "")
		if hub.sent() != 1 || got.EmptyAnswerFails != 2 || !got.EmptyAnswerUntil.After(time.Now()) {
			t.Fatalf("expected one replay and a two-answer hold, got %d sends, %d failures, until %v", hub.sent(), got.EmptyAnswerFails, got.EmptyAnswerUntil)
		}
		got.At = time.Now().Add(-time.Minute)
		setTasks(service, got)
		service.runDue(t.Context(), time.Now())
		synctest.Wait()
		current, _ := taskByID(service, task.ID)
		if hub.sent() != 1 || current.EmptyAnswerFails != 2 || !service.nextDue(t.Context(), time.Now()).Equal(got.EmptyAnswerUntil) {
			t.Fatal("the tick did not preserve the backoff and its deadline")
		}
		before := len(hub.pushList())
		got = watchEmptyRun(t, service, hub, current, "")
		paused := i18n.T(service.lang(t.Context()), "assistant-schedule.empty_answer_paused", i18n.Args{"n": schedulebackoff.EmptyAnswerCap})
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap || got.LastError != paused || hub.sent() != 1 {
			t.Fatalf("at cap got %d failures, %q, %d sends, want %q without another replay", got.EmptyAnswerFails, got.LastError, hub.sent(), paused)
		}
		if pushes := hub.pushList()[before:]; len(pushes) != 1 || !strings.Contains(pushes[0].Body, paused) {
			t.Fatalf("expected one pause notice, got %+v", pushes)
		}
		later := time.Now().Add(48 * time.Hour)
		service.runDue(t.Context(), later)
		synctest.Wait()
		if hub.sent() != 1 || !service.nextDue(t.Context(), later).IsZero() || !service.nextAfterEmptyHold(t.Context(), got, got.next(later, time.UTC), later).IsZero() {
			t.Fatal("a capped task ran again or still has a next run")
		}
		got.Prompt += " and say why"
		setTasks(service, got)
		service.runDue(t.Context(), later)
		finishEmptyAnswerDispatch(hub)
		if hub.sent() != 2 {
			t.Fatalf("prompt edit did not dispatch the task, got %d sends", hub.sent())
		}
	})
}

func TestEmptyAnswerThenSuccessClearsTheStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := emptyTestTask(time.Now().UTC())
		service, hub := newEmptyAnswerHarness(task, &memStore{})
		got := watchEmptyRun(t, service, hub, task, "All good")
		if hub.sent() != 1 || got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.LastStatus != runOK {
			t.Fatalf("after successful retry: %d sends, fails %d, until %v, status %q", hub.sent(), got.EmptyAnswerFails, got.EmptyAnswerUntil, got.LastStatus)
		}
	})
}

func TestEmptyAnswerCapStopsAConsumedOneOffRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.Repeat, task.EveryMinutes, task.At, task.Enabled = repeatOnce, 0, now, false
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap-1, now, task.emptyInput(ModelBinding{})
		service, hub := newEmptyAnswerHarness(task, &memStore{})
		got := watchEmptyRun(t, service, hub, task, "")
		if hub.sent() != 0 || got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap {
			t.Fatalf("consumed one-off: %d sends, %d failures", hub.sent(), got.EmptyAnswerFails)
		}
		if _, ok := service.retryStillDue(t.Context(), task.ID, ScheduleRun{RefID: task.ID, At: now.Add(-time.Hour), Status: runFailed}); ok {
			t.Fatal("a capped, consumed one-off's retry is still due")
		}
	})
}

func TestEmptyAnswerStreakSurvivesReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.At = now.Add(-time.Minute)
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now.Add(-time.Hour), task.emptyInput(ModelBinding{})
		store := &memStore{}
		service, hub := newEmptyAnswerHarness(task, store)
		service.sched.mu.Lock()
		err := service.saveLocked(&service.sched, []Task{task})
		service.sched.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		again := New(Options{Hub: hub, Store: func() Store { return store }})
		again.turnPoll = time.Second
		got, ok := taskByID(again, task.ID)
		if !ok || len(again.sched.tasks) != 1 || got.EmptyAnswerFails != task.EmptyAnswerFails || !got.EmptyAnswerUntil.Equal(task.EmptyAnswerUntil) || got.EmptyAnswerInput != task.EmptyAnswerInput {
			t.Fatalf("streak changed after reload: %+v", got)
		}
		again.runDue(t.Context(), now)
		synctest.Wait()
		if hub.sent() != 0 {
			t.Fatal("the reloaded capped task was dispatched")
		}
		got.Prompt += " and say why"
		setTasks(again, got)
		again.runDue(t.Context(), now)
		finishEmptyAnswerDispatch(hub)
		if hub.sent() != 1 {
			t.Fatalf("expected one dispatch after edit, got %d", hub.sent())
		}
	})
}

func TestEmptyAnswerStreakClearsOnlyOnOwnerAction(t *testing.T) {
	now := time.Now().UTC()
	task := emptyTestTask(now)
	task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now, task.emptyInput(ModelBinding{})
	service, _ := newEmptyAnswerHarness(task, &memStore{})
	ticked := task
	ticked.started(now.Add(time.Hour))
	ticked.ended(runSkipped, "x", now.Add(time.Hour))
	ticked.RunSessionID, ticked.At, ticked.Title = "chat-2", now.Add(2*time.Hour), "Renamed"
	if held, _ := service.emptyHoldOf(t.Context(), ticked, now.Add(time.Hour)); !held {
		t.Fatal("run bookkeeping or a rename released the capped task")
	}
	for name, edit := range map[string]func(*Task){
		"prompt":  func(task *Task) { task.Prompt += " and say why" },
		"model":   func(task *Task) { task.Model, task.ModelRevision = "other", 2 },
		"machine": func(task *Task) { task.ExecutionMachineID = "mini" },
	} {
		changed := task
		edit(&changed)
		if held, backoff := service.emptyHoldOf(t.Context(), changed, now); held || backoff {
			t.Fatalf("a %s change did not release the capped task", name)
		}
	}
	off := task
	off.Enabled = false
	disabledTransition(off, &task, now)
	if task.EmptyAnswerFails != 0 || !task.EmptyAnswerUntil.IsZero() {
		t.Fatal("re-enabling a task kept the streak")
	}
}

func TestRunNowClearsTheEmptyAnswerStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now, task.emptyInput(ModelBinding{})
		service, hub := newEmptyAnswerHarness(task, &memStore{})
		if _, err := service.runTaskNow(t.Context(), task.ID, now); err != nil {
			t.Fatal(err)
		}
		if got, _ := taskByID(service, task.ID); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput != "" {
			t.Fatal("Run now kept the streak")
		}
		finishEmptyAnswerDispatch(hub)
	})
}

func TestEmptyAnswerCapReleasedByTheTaskOwnModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.At = now.Add(-time.Minute)
		service, hub := newEmptyAnswerHarness(task, &memStore{})
		saveOwn := func(binding ModelBinding) {
			t.Helper()
			record, err := service.modelRecord(ctx, "task."+task.ID)
			if err == nil {
				err = service.saveModelRecord(ctx, "task."+task.ID, record.Revision, binding)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		own := ModelBinding{Effort: "low"}
		saveOwn(own)
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now, service.emptyInputOf(ctx, task)
		setTasks(service, task)
		service.runDue(ctx, now)
		synctest.Wait()
		if hub.sent() != 0 {
			t.Fatal("a capped task was dispatched")
		}
		if err := service.saveModelRecord(ctx, purposeMain, 0, ModelBinding{Provider: "launcher.claude", Model: "main-model"}); err != nil {
			t.Fatal(err)
		}
		service.runDue(ctx, now)
		synctest.Wait()
		if hub.sent() != 0 || !service.nextDue(ctx, now).IsZero() {
			t.Fatal("a main chat model change released the capped task")
		}
		for name, change := range map[string]ModelBinding{
			"launcher": {Provider: "launcher.codex", Effort: "low"},
			"model":    {Model: "other-model", Effort: "low"},
			"effort":   {Effort: "high"},
		} {
			saveOwn(change)
			if capped, backoff := service.emptyHoldOf(ctx, task, now); capped || backoff {
				t.Fatalf("the task's own %s change did not release it", name)
			}
			saveOwn(own)
			if capped, _ := service.emptyHoldOf(ctx, task, now); !capped {
				t.Fatalf("restoring the task's own %s left it released", name)
			}
		}
		saveOwn(ModelBinding{Effort: "high"})
		after, _ := taskByID(service, task.ID)
		if after.emptyInput(ModelBinding{}) != task.emptyInput(ModelBinding{}) || service.nextDue(ctx, now).IsZero() {
			t.Fatal("expected a new due time without changing stored task inputs")
		}
		service.runDue(ctx, now)
		finishEmptyAnswerDispatch(hub)
		if hub.sent() != 1 {
			t.Fatalf("expected one dispatch after effort change, got %d", hub.sent())
		}
	})
}

func TestTaskEditKeepsEmptyAnswerRecordedDuringValidation(t *testing.T) {
	now := time.Now().UTC()
	task := emptyTestTask(now)
	service, _ := newEmptyAnswerHarness(task, &memStore{})
	run := ScheduleRun{ID: "run_1", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now, of: now,
		Status: runOK, MachineID: "server", SessionID: "s1"}
	service.recordRun(run)
	old, _ := taskByID(service, task.ID)
	edited := old
	edited.EveryMinutes = 30
	edit, err := service.prepareTaskExecutionEdit(t.Context(), old, &edited, map[string]json.RawMessage{})
	if err != nil {
		t.Fatal(err)
	}
	run.emptyAnswer = true
	if _, err := service.updateRunResult(run, runFailed, "model.run: empty answer"); err != nil {
		t.Fatal(err)
	}
	recorded, _ := taskByID(service, task.ID)
	if recorded.EmptyAnswerFails != 1 {
		t.Fatalf("the run recorded a streak of %d, want 1", recorded.EmptyAnswerFails)
	}
	if err := service.commitTaskExecutionEdit(t.Context(), &old, edited, edit); err != nil {
		t.Fatal(err)
	}
	got, _ := taskByID(service, task.ID)
	if got.EveryMinutes != 30 || got.LastStatus != runFailed || got.EmptyAnswerFails != 1 || !got.EmptyAnswerUntil.Equal(recorded.EmptyAnswerUntil) || got.EmptyAnswerInput != recorded.EmptyAnswerInput {
		t.Fatalf("edit lost the validated change, status or streak: %+v", got)
	}
}

// TestScheduledProviderFailureRetriesAtAdvertisedRecoveryTime verifies that terminal provider failures carrying a
// trustworthy future recovery time defer the single retry until that recovery window (with the existing safety margin)
// instead of retrying after the fixed 3-minute delay, and never retry more than once.
func TestScheduledProviderFailureRetriesAtAdvertisedRecoveryTime(t *testing.T) {
	const recoveryOffset = 30 * time.Minute
	for _, tc := range []struct {
		name      string
		errText   func(turnAt, recovery time.Time) (string, time.Time)
		setupSess func(c *proto.Session, turnAt, recovery time.Time)
	}{
		{
			name: "gateway 503 available again dated utc",
			errText: func(_, recovery time.Time) (string, time.Time) {
				r := recovery.UTC().Truncate(time.Minute)
				return "API Error: 503 · no upstream account available; an account becomes available again at " +
					r.Format("2006-01-02 15:04") + " UTC", r
			},
		},
		{
			name: "503 retry-after seconds",
			errText: func(turnAt, _ time.Time) (string, time.Time) {
				return "API Error: 503 Service Unavailable (Retry-After: 1800)", turnAt.Add(30 * time.Minute).UTC()
			},
		},
		{
			name: "503 retry-after http date",
			errText: func(_, recovery time.Time) (string, time.Time) {
				r := recovery.UTC().Truncate(time.Second)
				return "API Error: 503 Service Unavailable; Retry-After: " + r.Format("Mon, 02 Jan 2006 15:04:05 GMT"), r
			},
		},
		{
			name: "503 try again in duration",
			errText: func(turnAt, _ time.Time) (string, time.Time) {
				return "API Error: 503 overloaded. Please try again in 30m.", turnAt.Add(30 * time.Minute).UTC()
			},
		},
		{
			name: "503 json exponent",
			errText: func(turnAt, _ time.Time) (string, time.Time) {
				return `API Error: 503 {"error":{"retry_after":1.8e3}}`, turnAt.Add(30 * time.Minute)
			},
		},
		{
			name: "503 duration with a conjunction",
			errText: func(turnAt, _ time.Time) (string, time.Time) {
				return "API Error: 503 overloaded. Please try again in 1 hour and 30 minutes.", turnAt.Add(90 * time.Minute)
			},
		},
		{
			name: "503 json resets_at",
			errText: func(_, recovery time.Time) (string, time.Time) {
				r := recovery.UTC().Truncate(time.Second)
				return `API Error: 503 {"error":{"type":"overloaded_error","resets_at":"` + r.Format(time.RFC3339) + `"}}`, r
			},
		},
		{
			name: "structured TurnErrorResetsAt on transient error",
			errText: func(_, recovery time.Time) (string, time.Time) {
				return "API Error: 503 no eligible upstream", recovery.UTC()
			},
			setupSess: func(c *proto.Session, _, recovery time.Time) {
				r := recovery.UTC()
				c.TurnErrorKind = proto.TurnErrorTransient
				c.TurnErrorResetsAt = &r
			},
		},
		{
			name: "exhausted ModelFallback RecoveryReset",
			errText: func(_, recovery time.Time) (string, time.Time) {
				return "API Error: 503 no eligible upstream", recovery.UTC()
			},
			setupSess: func(c *proto.Session, _, recovery time.Time) {
				r := recovery.UTC()
				c.TurnErrorKind = proto.TurnErrorTransient
				c.ModelFallback = &proto.ModelRefusal{RecoveryExhausted: true, RecoveryReset: &r}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := withDelayedWaitCAS(&memStore{})
				f := newFakeHub().withMachine()
				s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
				s.turnPoll = time.Second
				now := time.Now().UTC()

				task := Task{ID: "p", Title: "Example check", Prompt: "Check the example", Repeat: repeatInterval,
					EveryMinutes: 60, At: now.Add(2 * time.Hour), Enabled: true, MachineID: "server", CreatedBy: "assistant"}
				sc := setTasks(s, task)
				sc.mu.Lock()
				if err := s.saveLocked(sc, sc.tasks); err != nil {
					sc.mu.Unlock()
					t.Fatal(err)
				}
				sc.mu.Unlock()

				f.items = []proto.Item{{ID: "prompt-1", Role: "user", Kind: proto.KindText, Text: "Check the example"}}
				sess := proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, State: proto.StateWorking,
					Assistant: true, Cwd: "/home/me/.persona/assistant", UpdatedAt: now}
				f.setSessions("server", sess)

				// Ensure no pending transient-recovery wake blocks the terminal watcher.
				s.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: now,
					Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: now, At: now}})

				run := ScheduleRun{RefID: task.ID, Status: runOK, MachineID: "server", SessionID: "s1", Due: now, At: now, of: now}
				run.ID = s.recordRun(run)

				done := make(chan struct{})
				go func() {
					s.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
					close(done)
				}()
				synctest.Wait()
				// Let waitTurnEnd observe the working turn before it ends with the terminal error.
				<-time.After(2 * s.turnPoll)
				synctest.Wait()

				turnAt := time.Now().UTC()
				errText, wantRecovery := tc.errText(turnAt, turnAt.Add(recoveryOffset))
				f.items = []proto.Item{{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText}}
				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				sess.LastText, sess.TurnError = errText, errText
				sess.UpdatedAt = turnAt
				if tc.setupSess != nil {
					tc.setupSess(&sess, turnAt, wantRecovery)
				}
				f.setSessions("server", sess)
				<-time.After(3 * s.turnPoll)
				synctest.Wait()

				// Confirm the delayed wait was persisted for the recovery window (+ safety margin), not 3 minutes.
				doc, err := s.readDelayedWaits(context.Background())
				if err != nil || len(doc.Waits) != 1 {
					t.Fatalf("persisted delayed waits = %+v, err=%v; want 1", doc.Waits, err)
				}
				w := doc.Waits[0]
				minAt := wantRecovery.Add(limitContinueAfter)
				maxAt := wantRecovery.Add(limitContinueAfter + limitContinueSpread)
				if w.At.Before(minAt) || w.At.After(maxAt) {
					t.Fatalf("delayed wait deadline = %v, want in [%v, %v]", w.At, minAt, maxAt)
				}

				// Past the 3-minute fixed delay (and even 10 minutes in): still must NOT have retried yet.
				<-time.After(10 * time.Minute)
				synctest.Wait()
				if got := f.sent(); got != 0 || retried(s) {
					t.Fatalf("retried prematurely before recovery window: sent=%d retried=%v", got, retried(s))
				}

				// Still before recovery + safety margin: must NOT have retried yet.
				if remaining := time.Until(wantRecovery); remaining > 0 {
					<-time.After(remaining)
					synctest.Wait()
				}
				if got := f.sent(); got != 0 || retried(s) {
					t.Fatalf("retried before safety margin elapsed: sent=%d retried=%v", got, retried(s))
				}

				// Advance past recovery + safety margin + spread: exactly one retry dispatches.
				<-time.After(limitContinueAfter + limitContinueSpread + time.Second)
				synctest.Wait()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("watcher did not finish after recovery-window retry")
				}
				if got := f.sent(); got != 1 || !retried(s) {
					t.Fatalf("expected 1 recovery-window retry, got sent=%d retried=%v", got, retried(s))
				}

				// If the single retried run fails again with another future recovery time, its watcher must record
				// failure and exit without scheduling a second retry.
				f.items = []proto.Item{{ID: "err-2", Role: "assistant", Kind: proto.KindText, Text: errText}}
				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				sess.UpdatedAt = time.Now().UTC()
				f.setSessions("server", sess)
				<-time.After(3 * s.turnPoll)
				synctest.Wait()
				if got := f.sent(); got != 1 {
					t.Fatalf("failed retry triggered another send: total sent=%d, want 1", got)
				}
				doc, err = s.readDelayedWaits(context.Background())
				if err != nil || len(doc.Waits) != 0 {
					t.Fatalf("failed retry persisted another delayed wait: %+v, err=%v", doc.Waits, err)
				}
			})
		})
	}
}

// TestScheduledProviderRecoveryRetrySurvivesRestartAndDispatchesOnce verifies restart survival, exact deadline
// preservation, briefing occurrence Due preservation, and at-most-once dispatch across replacement managers.
func TestScheduledProviderRecoveryRetrySurvivesRestartAndDispatchesOnce(t *testing.T) {
	t.Run("shared store", func(t *testing.T) {
		testScheduledProviderRecoveryRetrySurvivesRestart(t, withDelayedWaitCAS(&memStore{}))
	})
	t.Run("postgresql", func(t *testing.T) {
		testScheduledProviderRecoveryRetrySurvivesRestart(t, taskRecoveryDatabase(t))
	})
}

func testScheduledProviderRecoveryRetrySurvivesRestart(t *testing.T, st Store) {
	t.Helper()
	n := newFakeHub().withMachine()
	first := newServiceOn(t, n, st)
	first.runRetry = time.Hour
	first.turnPoll = 50 * time.Millisecond

	recovery := time.Now().UTC().Add(45 * time.Minute).Truncate(time.Minute)
	errText := "API Error: 503 · no account available; an account becomes available again at " +
		recovery.Format("2006-01-02 15:04") + " UTC"

	var waitMu sync.Mutex
	var recordedRecovery time.Time
	first.sched.limitWait = func(reset, _ time.Time) time.Duration {
		waitMu.Lock()
		recordedRecovery = reset
		waitMu.Unlock()
		return 0 // persist overdue deadline so restart test can drive restore immediately
	}

	// Abandon manager #1 right after reaching the deadline, before it can claim or dispatch.
	oldAtDeadline := make(chan struct{})
	releaseOld := make(chan struct{})
	oldExited := make(chan struct{})
	var once sync.Once
	first.retryNow = func() time.Time {
		once.Do(func() { close(oldAtDeadline) })
		<-releaseOld
		defer close(oldExited)
		runtime.Goexit()
		panic("unreachable")
	}
	t.Cleanup(func() {
		close(releaseOld)
		<-oldExited
	})

	due := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	task := Task{ID: "morning", Title: "Morning check", Prompt: "Check status", Repeat: repeatDaily, Time: "09:00",
		Enabled: true, MachineID: "server", CreatedBy: "assistant", Facts: true}
	sc := setTasks(first, task)
	sc.mu.Lock()
	if err := first.saveLocked(sc, sc.tasks); err != nil {
		sc.mu.Unlock()
		t.Fatal(err)
	}
	sc.mu.Unlock()

	turnAt := time.Now().UTC().Add(-time.Minute)
	n.items = []proto.Item{{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Check status"}}
	n.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, State: proto.StateWorking,
		Assistant: true, Cwd: "/home/me/.persona/assistant", UpdatedAt: turnAt})
	// Mark transient recovery as exhausted (no pending wake).
	first.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: turnAt,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: turnAt, At: turnAt}})

	run := ScheduleRun{RefID: task.ID, Status: runOK, MachineID: "server", SessionID: "s1", Due: due, At: turnAt, of: turnAt}
	run.ID = first.recordRun(run)

	go first.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
	go func() {
		<-time.After(2 * first.turnPoll)
		n.setItems(proto.Item{ID: "e1", Role: "assistant", Kind: proto.KindText, Text: errText})
		n.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, State: proto.StateIdle,
			Assistant: true, Cwd: "/home/me/.persona/assistant", LastText: errText, TurnError: errText,
			TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt})
	}()

	select {
	case <-oldAtDeadline:
	case <-time.After(3 * time.Second):
		t.Fatal("first manager did not persist and reach the recovery retry deadline")
	}
	waitMu.Lock()
	gotRec := recordedRecovery
	waitMu.Unlock()
	if !gotRec.Equal(recovery) {
		t.Fatalf("scheduled recovery time = %v, want %v", gotRec, recovery)
	}
	if got := n.sent(); got != 0 {
		t.Fatalf("first manager dispatched before abandonment: sent=%d", got)
	}

	// Verify the persisted wait exists in the durable store before manager #2 starts.
	doc, err := first.readDelayedWaits(context.Background())
	if err != nil || len(doc.Waits) != 1 || doc.Waits[0].Retry == nil || !doc.Waits[0].Retry.Run.Due.Equal(due) {
		t.Fatalf("persisted wait = %+v, err=%v", doc.Waits, err)
	}

	sent := make(chan map[string]any, 4)
	n.mu.Lock()
	n.onAssistantSend = func(_ *fakeHub, p map[string]any) { sent <- p }
	n.mu.Unlock()

	runCtx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	second := newServiceOn(t, n, st)
	second.runRetry = time.Hour
	go second.Run(runCtx)

	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		t.Fatalf("replacement manager did not dispatch the restored recovery retry; sends=%d", n.sent())
	}
	waitFor(t, "the restored retry run to record with preserved Due", func() bool {
		sc := second.loadSchedule(context.Background())
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return slices.ContainsFunc(sc.runs, func(r ScheduleRun) bool {
			return r.RefID == task.ID && r.Retried && r.Due.Equal(due)
		})
	})
	waitFor(t, "the completed retry to leave delayed_waits", func() bool {
		doc, err := second.readDelayedWaits(context.Background())
		return err == nil && len(doc.Waits) == 0
	})
	if got := n.sent(); got != 1 {
		t.Fatalf("restored retry dispatched %d times, want 1", got)
	}

	// Manager #3 starting from the same store must never dispatch again.
	third := newServiceOn(t, n, st)
	third.runRetry = time.Hour
	third.restoreDelayedWaits(context.Background())
	if got := n.sent(); got != 1 {
		t.Fatalf("third manager dispatched again: sends=%d, want 1", got)
	}
}

// TestScheduledProviderRecoveryPendingTransientWakeNeverReplays verifies that an active transient-recovery wake keeps
// watchScheduledRun from failing or scheduling a second prompt even when the error carries a future recovery time, and
// that a pending transient wake appearing during a delayed retry also cancels dispatch.
func TestScheduledProviderRecoveryPendingTransientWakeNeverReplays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := withDelayedWaitCAS(&memStore{})
		f := newFakeHub().withMachine()
		s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
		s.turnPoll = time.Second
		now := time.Now().UTC()
		errText := "API Error: 503 Service Unavailable (Retry-After: 1800)"

		task := Task{ID: "p", Title: "Example check", Prompt: "Check the example", Repeat: repeatInterval,
			EveryMinutes: 60, At: now.Add(2 * time.Hour), Enabled: true, MachineID: "server"}
		setTasks(s, task)

		wakeAt := now.Add(2 * time.Minute)
		s.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: now, WakeAt: &wakeAt,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: now, At: now, WakeAt: &wakeAt}})

		f.items = []proto.Item{{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText}}
		f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, State: proto.StateUnread,
			Assistant: true, TurnError: errText, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: now})

		run := ScheduleRun{RefID: task.ID, Status: runOK, MachineID: "server", SessionID: "s1", Due: now, At: now, of: now}
		run.ID = s.recordRun(run)

		done := make(chan struct{})
		go func() {
			s.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
			close(done)
		}()
		synctest.Wait()

		// Wait well past 3 minutes while transient recovery is still pending: no failure, no delayed wait, no replay.
		<-time.After(5 * time.Minute)
		synctest.Wait()
		doc, err := s.readDelayedWaits(context.Background())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("pending transient wake still created delayed wait: %+v, err=%v", doc.Waits, err)
		}
		if f.sent() != 0 || retried(s) {
			t.Fatalf("pending transient wake caused a scheduled prompt replay: sent=%d retried=%v", f.sent(), retried(s))
		}

		// Once transient recovery succeeds, the original run completes cleanly with no extra scheduled prompt.
		f.items = []proto.Item{{ID: "ok-1", Role: "assistant", Kind: proto.KindText, Text: "Recovered answer"}}
		f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, State: proto.StateIdle,
			Assistant: true, LastText: "Recovered answer", UpdatedAt: time.Now().UTC()})
		select {
		case <-done:
		case <-time.After(10 * s.turnPoll):
			t.Fatal("watcher did not exit after transient recovery succeeded")
		}
		synctest.Wait()
		if f.sent() != 0 || retried(s) {
			t.Fatalf("recovered run sent a second scheduled prompt: sent=%d retried=%v", f.sent(), retried(s))
		}
	})

	// Also verify that if a pending transient wake exists when a persisted delayed retry reaches its deadline,
	// scheduledLimitRetryDue cancels it instead of sending a second scheduled prompt.
	t.Run("cancels persisted delayed retry if transient wake is pending", func(t *testing.T) {
		s, n, w := newDelayedRetryFixture(t, withDelayedWaitCAS(&memStore{}))
		wakeAt := time.Now().UTC().Add(time.Minute)
		s.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: w.Retry.LimitTurn, WakeAt: &wakeAt,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: w.Retry.LimitTurn, At: w.Retry.LimitTurn, WakeAt: &wakeAt}})
		s.runScheduledLimitRetry(context.Background(), w, true)
		if got := n.sent(); got != 0 {
			t.Fatalf("persisted retry dispatched %d times despite pending transient wake", got)
		}
		doc, err := s.readDelayedWaits(context.Background())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("cancelled delayed wait remained in store: %+v, err=%v", doc.Waits, err)
		}
	})
}

// TestScheduledProviderFailureFallbackOnMissingMalformedOrPastMetadata verifies that missing, malformed, past,
// far-future, or non-provider user-error metadata retains the existing bounded 3-minute fixed-delay fallback.
func TestScheduledProviderFailureFallbackOnMissingMalformedOrPastMetadata(t *testing.T) {
	fixed := func(message string) func(time.Time) string {
		return func(time.Time) string { return message }
	}
	for _, tc := range []struct {
		name      string
		errText   func(now time.Time) string
		setupSess func(c *proto.Session, now time.Time)
		local     bool
	}{
		{name: "remote connection refusal", errText: fixed("HTTP 502 Bad Gateway: upstream connect error: connection refused")},
		{name: "local DNS", local: true, errText: fixed("API Error: lookup api.example.com: no such host")},
		{name: "local proxy", local: true, errText: fixed("API Error: proxyconnect tcp: dial tcp 127.0.0.1:7890: i/o timeout")},
		{name: "missing metadata", errText: fixed("API Error: 503 no eligible upstream")},
		{name: "malformed retry-after", errText: fixed("API Error: 503 Service Unavailable; Retry-After: soon")},
		{name: "malformed utc clock", errText: fixed("API Error: 503 available again at 25:99 UTC")},
		{
			name: "past dated utc availability",
			errText: func(now time.Time) string {
				return "API Error: 503 available again at " + now.Add(-10*time.Minute).UTC().Format("2006-01-02 15:04") + " UTC"
			},
		},
		{
			name: "past retry-after http date",
			errText: func(now time.Time) string {
				return "API Error: 503 Retry-After: " + now.Add(-5*time.Minute).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
			},
		},
		{
			name:    "past structured TurnErrorResetsAt",
			errText: fixed("API Error: 503 no eligible upstream"),
			setupSess: func(c *proto.Session, now time.Time) {
				past := now.Add(-5 * time.Minute).UTC()
				c.TurnErrorKind = proto.TurnErrorTransient
				c.TurnErrorResetsAt = &past
			},
		},
		{name: "far-future corrupt resets_at", errText: fixed(`API Error: 503 {"error":{"resets_at":"2099-01-01T00:00:00Z"}}`)},
		{
			name:    "user error with retry-after stays on fixed fallback",
			errText: fixed("API Error: 401 Unauthorized; Retry-After: 1800"),
			setupSess: func(c *proto.Session, _ time.Time) {
				c.TurnErrorKind = proto.TurnErrorUser
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := withDelayedWaitCAS(&memStore{})
				f := newFakeHub().withMachine()
				s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
				s.turnPoll = time.Second
				now := time.Now().UTC()
				errText := tc.errText(now)

				task := Task{ID: "p", Title: "Example check", Prompt: "Check the example", Repeat: repeatInterval,
					EveryMinutes: 60, At: now.Add(2 * time.Hour), Enabled: true, MachineID: "server"}
				setTasks(s, task)

				f.items = []proto.Item{{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText}}
				sess := proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, State: proto.StateWorking,
					Assistant: true, Cwd: "/home/me/.persona/assistant", UpdatedAt: now}
				f.setSessions("server", sess)
				if !tc.local {
					s.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: now,
						Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: now, At: now}})
				}

				run := ScheduleRun{RefID: task.ID, Status: runOK, MachineID: "server", SessionID: "s1", Due: now, At: now, of: now}
				run.ID = s.recordRun(run)

				done := make(chan struct{})
				go func() {
					s.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
					close(done)
				}()
				synctest.Wait()
				<-time.After(2 * s.turnPoll)
				synctest.Wait()

				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				sess.LastText, sess.TurnError = errText, errText
				sess.UpdatedAt = time.Now().UTC()
				if tc.setupSess != nil {
					tc.setupSess(&sess, sess.UpdatedAt)
				}
				f.setSessions("server", sess)
				<-time.After(3 * s.turnPoll)
				synctest.Wait()

				// No durable recovery-time wait should have been created.
				doc, err := s.readDelayedWaits(context.Background())
				if err != nil || len(doc.Waits) != 0 {
					t.Fatalf("unexpected durable delayed wait for fallback case: %+v, err=%v", doc.Waits, err)
				}
				if tc.local {
					select {
					case <-done:
					default:
						t.Fatal("the watcher is waiting for a local network retry")
					}
					if f.sent() != 0 || retried(s) {
						t.Fatal("a local network failure replayed the scheduled prompt")
					}
					return
				}

				// Before 3 minutes: not retried yet.
				<-time.After(runRetryDelay - 10*time.Second)
				synctest.Wait()
				if got := f.sent(); got != 0 || retried(s) {
					t.Fatalf("retried before fixed runRetryDelay: sent=%d retried=%v", got, retried(s))
				}

				// At 3 minutes: fixed-delay fallback dispatches once.
				<-time.After(15 * time.Second)
				synctest.Wait()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("watcher did not finish fixed-delay fallback")
				}
				if got := f.sent(); got != 1 || !retried(s) {
					t.Fatalf("expected 1 fixed-delay fallback retry, got sent=%d retried=%v", got, retried(s))
				}
				// Let the retried run's watcher observe completion and exit cleanly within the synctest bubble.
				f.items = []proto.Item{{ID: "ok-2", Role: "assistant", Kind: proto.KindText, Text: "Done"}}
				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				sess.LastText, sess.TurnError, sess.TurnErrorKind, sess.TurnErrorResetsAt = "Done", "", "", nil
				sess.UpdatedAt = time.Now().UTC()
				f.setSessions("server", sess)
				<-time.After(3 * s.turnPoll)
				synctest.Wait()
			})
		})
	}
}

// TestScheduledProviderRecoveryRetainsTaskRevalidationOnMissingSession verifies that even when the node's session
// lookup returns no row right as the failure occurs, a dated future recovery time in the error text still schedules
// a durable retry and cancels it if the conversation advances before dispatch.
func TestScheduledProviderRecoveryRetainsTaskRevalidationOnMissingSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := withDelayedWaitCAS(&memStore{})
		f := newFakeHub().withMachine()
		s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
		s.turnPoll = time.Second
		now := time.Now().UTC().Truncate(time.Minute)
		recovery := now.Add(30 * time.Minute)
		errText := "API Error: 503 available again at " + recovery.Format("2006-01-02 15:04") + " UTC"

		task := Task{ID: "p", Title: "Example check", Prompt: "Check the example", Repeat: repeatInterval,
			EveryMinutes: 60, At: now.Add(2 * time.Hour), Enabled: true, MachineID: "server"}
		setTasks(s, task)

		hide := false
		f.items = []proto.Item{{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: errText}}
		f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, State: proto.StateWorking,
			Assistant: true, Cwd: "/home/me/.persona/assistant", UpdatedAt: now})
		f.answerNode(DeviceSessionItems, func(_ string, params json.RawMessage) (any, error) {
			var p struct {
				Limit int `json:"limit"`
			}
			_ = json.Unmarshal(params, &p)
			if p.Limit == 8 {
				hide = true
			}
			return map[string]any{"items": f.items}, nil
		})
		f.answerNode(DeviceSessionGet, func(machine string, params json.RawMessage) (any, error) {
			if hide {
				return map[string]any{"ok": false}, nil
			}
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			for _, c := range f.sessions[machine] {
				if c.SessionID == p.SessionID {
					return map[string]any{"session": c, "ok": true}, nil
				}
			}
			return map[string]any{"ok": false}, nil
		})

		s.putWork(context.Background(), db.SessionWork{MachineID: "server", SessionID: "s1", TurnAt: now,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: now, At: now}})
		run := ScheduleRun{RefID: task.ID, Status: runOK, MachineID: "server", SessionID: "s1", Due: now, At: now, of: now}
		run.ID = s.recordRun(run)

		done := make(chan struct{})
		go func() {
			s.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
			close(done)
		}()
		synctest.Wait()
		<-time.After(2 * s.turnPoll)
		synctest.Wait()

		f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, State: proto.StateIdle,
			Assistant: true, LastText: errText, TurnError: errText, UpdatedAt: now})
		<-time.After(3 * s.turnPoll)
		synctest.Wait()

		// Confirm durable wait was created even though session lookup was hidden.
		doc, err := s.readDelayedWaits(context.Background())
		if err != nil || len(doc.Waits) != 1 {
			t.Fatalf("delayed waits = %+v, err=%v; want 1", doc.Waits, err)
		}

		// User manually advances the conversation during the wait; retry must cancel rather than duplicate work.
		f.mu.Lock()
		hide = false
		for i := range f.sessions["server"] {
			f.sessions["server"][i].UpdatedAt = time.Now().UTC().Add(time.Minute)
			f.sessions["server"][i].LastText = "Manual reply"
			f.sessions["server"][i].TurnError = ""
		}
		f.mu.Unlock()

		<-time.After(35 * time.Minute)
		synctest.Wait()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("watcher did not cancel after conversation advanced")
		}
		if got := f.sent(); got != 0 || retried(s) {
			t.Fatalf("advanced conversation still retried: sent=%d retried=%v", got, retried(s))
		}
		doc, err = s.readDelayedWaits(context.Background())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("cancelled wait remained in store: %+v, err=%v", doc.Waits, err)
		}
	})
}

func TestProviderRecoveryEligibleRejectsUnrecoverableAndUserErrors(t *testing.T) {
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Minute)
	textWithRetryAfter := "API Error: 503 Service Unavailable (Retry-After: 1800)"
	if got, ok := providerRecoveryAt(proto.Session{}, proto.Session{TurnError: textWithRetryAfter, TurnErrorKind: proto.TurnErrorTransient}, textWithRetryAfter, now, now); !ok || !got.Equal(future) {
		t.Fatalf("transient 503 = (%v, %v), want (%v, true)", got, ok, future)
	}
	for _, tc := range []struct {
		name string
		sess proto.Session
		text string
	}{
		{"user kind", proto.Session{TurnErrorKind: proto.TurnErrorUser}, textWithRetryAfter},
		{"unrecoverable kind", proto.Session{TurnErrorKind: proto.TurnErrorUnrecoverable}, textWithRetryAfter},
		{"no_output kind", proto.Session{TurnErrorKind: proto.TurnErrorNoOutput}, textWithRetryAfter},
		{"stopped kind", proto.Session{TurnErrorKind: proto.TurnErrorStopped}, textWithRetryAfter},
		{"400 bad request", proto.Session{}, "API Error: 400 invalid_request_error (Retry-After: 1800)"},
		{"401 unauthorized", proto.Session{}, "API Error: 401 authentication_error (Retry-After: 1800)"},
		{"403 forbidden", proto.Session{}, "API Error: 403 forbidden (Retry-After: 1800)"},
		{"user aborted", proto.Session{}, "Request was aborted by user (Retry-After: 1800)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.sess
			raw.TurnError = tc.text
			r := future
			raw.TurnErrorResetsAt = &r
			if got, ok := providerRecoveryAt(raw, raw, tc.text, now, now); ok || !strings.Contains(tc.text, "1800") {
				t.Fatalf("%s unexpectedly returned (%v, %v)", tc.name, got, ok)
			}
		})
	}
}

func TestScheduledTurnPreSendError(t *testing.T) {
	for _, test := range []struct {
		name, previous, current string
		terminal, fast          bool
	}{
		{"previous error at prompt", "old error", "old error", false, false},
		{"prompt before startup", "", "", false, false},
		{"fast failure", "", "new error", false, true},
		{"different failure", "old error", "new error", false, true},
		{"same error with end marker", "old error", "old error", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hub := newFakeHub().withMachine()
				service := New(Options{Hub: hub, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
				service.turnPoll = time.Second
				session := proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, State: proto.StateIdle, TurnError: test.previous}
				hub.setSessions("server", session)
				hub.setItems(proto.Item{ID: "old", Role: "assistant", Kind: proto.KindText})
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				baseline := service.scheduledRunBaseline(ctx, "server", "s1")
				session.TurnError = test.current
				hub.setSessions("server", session)
				hub.setItems(proto.Item{ID: "prompt", Role: "user", Kind: proto.KindText})
				if test.terminal {
					hub.setItems(proto.Item{ID: "end", Kind: "turn_duration"})
				}
				if !test.fast {
					go func() {
						time.Sleep(3 * time.Second)
						session.Status, session.State, session.TurnError = proto.StatusWorking, proto.StateWorking, ""
						hub.setSessions("server", session)
						time.Sleep(2 * time.Second)
						session.Status, session.State = proto.StatusDone, proto.StateIdle
						hub.setSessions("server", session)
						hub.setItems(proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Done"})
					}()
				}
				ended, ran := service.waitTurnFrom(ctx, "server", "s1", nil, baseline)
				if !ended || ran == test.fast {
					t.Fatalf("wait = (%v, %v), want (true, %v)", ended, ran, !test.fast)
				}
			})
		})
	}
}

func TestWaitTurnEndDoesNotHangOnOfflineTransientSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := New(Options{Hub: f, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
		s.work.switches = &TriageSwitches{}
		s.turnPoll = time.Second
		if !s.triageSwitches(context.Background()).transientOn() {
			t.Fatal("expected transientOn() enabled in test")
		}
		f.items = []proto.Item{{ID: "prompt-1", Role: "user", Kind: proto.KindText, Text: "Run task"}}
		f.setSessions("server", proto.Session{
			SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var ended, ran bool
		done := make(chan struct{})
		go func() {
			ended, ran = s.waitTurnEnd(ctx, "server", "s1")
			close(done)
		}()
		synctest.Wait()
		<-time.After(2 * s.turnPoll)
		synctest.Wait()

		f.setSessions("server", proto.Session{
			SessionID: "s1", MachineID: "server", Status: proto.StatusOffline, State: proto.StateIdle,
			Assistant: true, TurnError: "503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient,
		})
		<-time.After(3 * s.turnPoll)
		synctest.Wait()

		select {
		case <-done:
		default:
			t.Fatal("waitTurnEnd hung on StatusOffline + TurnErrorTransient session")
		}
		if !ended || !ran {
			t.Fatalf("waitTurnEnd = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func TestLastTurnAPIErrorIgnoresQuotedMarkerInFinalReport(t *testing.T) {
	hub := newFakeHub().withMachine()
	service := newStorelessService(t, hub)
	hub.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "All checks passed after `API Error: 503 upstream unavailable`."})
	if got := service.lastTurnAPIError(t.Context(), "server", "chat"); got != "" {
		t.Fatalf("quoted report text: %q", got)
	}
	failure := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 upstream unavailable"}
	hub.setItems(failure)
	if got := service.lastTurnAPIError(t.Context(), "server", "chat"); got != failure.Text {
		t.Fatalf("leading marker missed: %q", got)
	}
	hub.setItems(failure, proto.Item{Role: "user", Kind: proto.KindText, Text: "Next run"})
	if got := service.lastTurnAPIError(t.Context(), "server", "chat"); got != "" {
		t.Fatalf("previous run's error leaked into the new turn: %q", got)
	}
}

func TestScheduledWatchKeepsUncertainTurnOpen(t *testing.T) {
	for _, scenario := range []string{"missing session", "missing item", "tool media", "transient needs you", "pending interaction", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hub := newFakeHub().withMachine()
				service := New(Options{Hub: hub, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
				service.turnPoll = time.Second
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				hub.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) {
					elapsed := time.Since(start)
					session := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle}
					switch {
					case elapsed < 2*time.Second:
						session.Status, session.State = proto.StatusWorking, proto.StateWorking
					case elapsed < 12*time.Second:
						switch scenario {
						case "missing session":
							return nil, errors.New("session unavailable")
						case "transient needs you", "pending interaction":
							session.State = proto.StateNeedsYou
							if scenario == "pending interaction" {
								session.PendingInteractions = 1
							}
						}
					}
					return map[string]any{"session": session, "ok": true}, nil
				})
				hub.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
					item := proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Done"}
					if time.Since(start) < 12*time.Second || scenario == "deadline" {
						switch scenario {
						case "missing item", "deadline":
							return nil, errors.New("items unavailable")
						case "tool media":
							item = proto.Item{ID: "media", Kind: proto.KindImage, ToolUseID: "call"}
						}
					}
					return map[string]any{"items": []proto.Item{item}}, nil
				})
				ended, ran := service.waitTurnFrom(ctx, "server", "s1", nil, scheduledrun.NewBaseline("", true, "", true))
				elapsed := time.Since(start)
				if !ran || ended != (scenario != "deadline") || scenario == "pending interaction" && elapsed != 3*time.Second ||
					scenario != "pending interaction" && elapsed < 13*time.Second {
					t.Fatalf("ended=%v ran=%v after %v", ended, ran, elapsed)
				}
			})
		})
	}
}

func TestNeedsYouConfirmation(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	tool := proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1"}
	text := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "working"}

	t.Run("pending interaction settles after two polls", func(t *testing.T) {
		c := proto.Session{State: proto.StateNeedsYou, PendingInteractions: 1}
		var confirmation scheduledrun.NeedsYouConfirmation
		if confirmation.Settled(c, tool, true, now) {
			t.Fatal("first needs-you poll settled a pending interaction")
		}
		if !confirmation.Settled(c, tool, true, now.Add(time.Second)) {
			t.Fatal("second unchanged pending interaction did not settle")
		}
	})

	t.Run("active tool item without a card stays open", func(t *testing.T) {
		c := proto.Session{State: proto.StateNeedsYou}
		var confirmation scheduledrun.NeedsYouConfirmation
		for i := 0; i < 20; i++ {
			if confirmation.Settled(c, tool, true, now.Add(time.Duration(i)*time.Second)) {
				t.Fatalf("unchanged active tool item settled at poll %d", i+1)
			}
		}
	})

	t.Run("unconfirmed prose wait needs the full grace", func(t *testing.T) {
		c := proto.Session{State: proto.StateNeedsYou}
		var confirmation scheduledrun.NeedsYouConfirmation
		if confirmation.Settled(c, text, true, now) {
			t.Fatal("first needs-you poll settled")
		}
		if confirmation.Settled(c, text, true, now.Add(scheduledrun.UnconfirmedNeedsYouGrace-time.Second)) {
			t.Fatal("unconfirmed needs-you settled before the grace elapsed")
		}
		if !confirmation.Settled(c, text, true, now.Add(scheduledrun.UnconfirmedNeedsYouGrace)) {
			t.Fatal("stable unconfirmed needs-you did not settle after the grace")
		}
	})

	t.Run("new tool item restarts a pending interaction streak", func(t *testing.T) {
		c := proto.Session{State: proto.StateNeedsYou, PendingInteractions: 1}
		nextTool := proto.Item{ID: "tu2", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-2"}
		var confirmation scheduledrun.NeedsYouConfirmation
		if confirmation.Settled(c, tool, true, now) {
			t.Fatal("first poll settled")
		}
		if confirmation.Settled(c, nextTool, true, now.Add(time.Second)) {
			t.Fatal("new tool work did not restart the needs-you streak")
		}
		if confirmation.Settled(c, nextTool, true, now.Add(2*time.Second)) {
			t.Fatal("first poll after new tool work settled")
		}
		if !confirmation.Settled(c, nextTool, true, now.Add(3*time.Second)) {
			t.Fatal("second unchanged poll after new tool work did not settle")
		}
	})

	t.Run("unreadable item resets the streak", func(t *testing.T) {
		c := proto.Session{State: proto.StateNeedsYou, PendingInteractions: 1}
		var confirmation scheduledrun.NeedsYouConfirmation
		confirmation.Settled(c, tool, true, now)
		if confirmation.Settled(c, proto.Item{}, false, now.Add(time.Second)) {
			t.Fatal("unreadable item settled the wait")
		}
		if confirmation.Settled(c, tool, true, now.Add(2*time.Second)) {
			t.Fatal("first readable poll after an unknown item settled")
		}
		if !confirmation.Settled(c, tool, true, now.Add(3*time.Second)) {
			t.Fatal("second consecutive readable poll did not settle")
		}
	})
}

func TestApiErrorTextRequiresLeadingMarker(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "leading api error", text: "API Error: 503 upstream unavailable", want: true},
		{name: "leading api error after whitespace", text: "\n  API Error: 429 rate limited\n", want: true},
		{name: "leading model selection error", text: "There's an issue with the selected model", want: true},
		{name: "quoted in prose", text: "The report explains that `API Error: 503 upstream unavailable` is transient.", want: false},
		{name: "inline after explanation", text: "The command failed because API Error: 503 was returned by the gateway.", want: false},
		{name: "ordinary report", text: "Completed the routine. Everything is healthy.", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := apiErrorText(tc.text); got != tc.want {
				t.Fatalf("ApiErrorText(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}
