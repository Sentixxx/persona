package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinesignal"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRoutineSignalGate(t *testing.T) {
	const signal = "todo_transitions"
	for _, tc := range []struct {
		name                                    string
		declared, marked, change, manual, retry bool
		oneOff, skip                            bool
	}{
		{name: "unchanged", declared: true, marked: true, skip: true},
		{name: "changed", declared: true, marked: true, change: true},
		{name: "first run", declared: true},
		{name: "unconditional"},
		{name: "manual", declared: true, marked: true, manual: true},
		{name: "retry", declared: true, marked: true, retry: true},
		{name: "one off", declared: true, marked: true, oneOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := readyHub()
			f.ownModels = true // the fake node handles sends without a model server
			f.setLocale("en")
			st := &memStore{}
			s := newServiceOn(t, f, st)
			now := time.Now().UTC()
			task := Task{ID: "watch", Title: "Watch to-dos", Prompt: "Summarize changes", Repeat: repeatDaily, Time: "09:00", Enabled: true}
			if tc.declared {
				task.Signals = []string{signal}
			}
			before := routinesignal.Observe(nil)
			if tc.marked {
				task.SignalMarks = map[string]routinesignal.Observation{signal: before}
			}
			if tc.oneOff {
				task.Repeat, task.At = repeatOnce, now
			}
			if tc.change {
				if _, err := s.loadTodoInventory(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.todos.mu.Lock()
				s.todos.todos["todo_example"] = &Todo{ID: "todo_example", CreatedAt: now}
				s.todos.mu.Unlock()
			}
			setTasks(s, task)
			if _, err := s.runTask(task, now, now, tc.manual, tc.retry); err != nil {
				t.Fatal(err)
			}
			run := lastRunOf(t, s, task.ID)
			if tc.skip {
				if run.Status != runSkipped || !run.ConditionSkipped || run.Error != "Skipped: no signal" || f.sent() != 0 || len(f.pushed()) != 0 || counted(run) {
					t.Fatalf("signal skip: %+v, sends=%d, pushes=%v", run, f.sent(), f.pushed())
				}
			} else if run.Status != runOK || f.sent() != 1 {
				t.Fatalf("run did not dispatch: %+v, sends=%d", run, f.sent())
			}
			var stored []Task
			if ok, err := st.Setting(t.Context(), tasksKey, &stored); err != nil || !ok || len(stored) != 1 {
				t.Fatalf("stored tasks = %+v, ok=%v, err=%v", stored, ok, err)
			}
			mark, marked := stored[0].SignalMarks[signal]
			want := before
			if tc.change {
				want = routinesignal.Observe([][]string{{"todo_example", signalStamp(now), "", "", "", "", ""}})
			}
			if marked != tc.declared || marked && !mark.Equal(want) {
				t.Fatalf("stored signal mark = %+v, set=%v, want %+v", mark, marked, want)
			}
		})
	}
}

func TestCoalescedRoutineSignals(t *testing.T) {
	f := readyHub()
	f.ownModels = true
	f.setLocale("en")
	f.known["shared"] = true
	s := newServiceOn(t, f, &memStore{})
	now := time.Now().UTC()
	primary := Task{ID: "a", Title: "First check", Prompt: "Check the to-do list", Repeat: repeatInterval, At: now.Add(-time.Minute),
		EveryMinutes: 15, Enabled: true, MachineID: "server", SessionID: "shared", Signals: []string{"todo_transitions"},
		SignalMarks: map[string]routinesignal.Observation{"todo_transitions": routinesignal.Observe(nil)}}
	member := primary
	member.ID, member.Title, member.Prompt = "b", "Second check", "Check the Inbox"
	member.Signals, member.SignalMarks = []string{"inbox"}, nil
	member.At = now
	sc := setTasks(s, member, primary)
	s.runDue(t.Context(), now)
	sc.inflight.Wait()
	if f.sent() != 1 {
		t.Fatalf("expected one shared send, got %d", f.sent())
	}
	sent := f.lastSend(t)
	text, _ := sent["text"].(string)
	if sent["session_id"] != "shared" || !strings.Contains(text, primary.Prompt) || !strings.Contains(text, member.Prompt) {
		t.Fatalf("shared prompt = %v", sent)
	}
	if run := lastRunOf(t, s, primary.ID); run.Status != runOK {
		t.Fatalf("primary run = %+v", run)
	}
	if run := lastRunOf(t, s, member.ID); run.Status != runSkipped || run.Error != "Merged into First check" || !run.ConditionSkipped {
		t.Fatalf("merged run = %+v", run)
	}
	if saved, _ := taskByID(s, member.ID); !saved.SignalMarks["inbox"].Equal(routinesignal.Observe(nil)) {
		t.Fatalf("member's signal mark = %+v", saved.SignalMarks)
	}
	s.runDue(t.Context(), now.Add(15*time.Minute))
	sc.inflight.Wait()
	if run := lastRunOf(t, s, primary.ID); f.sent() != 1 || run.Status != runSkipped || !run.ConditionSkipped {
		t.Fatalf("unchanged group sent again: sends=%d run=%+v", f.sent(), run)
	}
}

func TestRoutineSignalBaselineWaitsForDeliveredPrompt(t *testing.T) {
	f := readyHub()
	f.ownModels = true
	f.failAssistant = errors.New("computer unavailable")
	s := newServiceOn(t, f, &memStore{})
	now := time.Now().UTC()
	task := Task{ID: "watch", Title: "Watch to-dos", Prompt: "Summarize changes", Repeat: repeatInterval,
		At: now, EveryMinutes: 15, Enabled: true, Signals: []string{"todo_transitions"}}
	sc := setTasks(s, task)
	s.runDue(t.Context(), now)
	sc.inflight.Wait()
	if saved, _ := taskByID(s, task.ID); len(saved.SignalMarks) != 0 || f.sent() != 0 {
		t.Fatalf("failed dispatch consumed baseline: marks=%v sends=%d", saved.SignalMarks, f.sent())
	}
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	s.runDue(t.Context(), now.Add(15*time.Minute))
	sc.inflight.Wait()
	if saved, _ := taskByID(s, task.ID); !saved.SignalMarks["todo_transitions"].Equal(routinesignal.Observe(nil)) || f.sent() != 1 {
		t.Fatalf("next occurrence did not deliver unchanged observation: marks=%v sends=%d", saved.SignalMarks, f.sent())
	}
}

func TestCoalescedRoutinesSplitOnlyAfterDefiniteRefusal(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		name := "gone"
		if uncertain {
			name = "delivery unknown"
		}
		t.Run(name, func(t *testing.T) {
			f := readyHub()
			f.ownModels = true
			if uncertain {
				f.failAssistant = rpc.ErrClosed
			}
			s := newServiceOn(t, f, &memStore{})
			now := time.Now().UTC()
			primary := Task{ID: "a", Title: "First check", Prompt: "Summarize the to-do list", Repeat: repeatInterval, At: now,
				EveryMinutes: 15, Enabled: true, MachineID: "server", SessionID: "gone", Signals: []string{"todo_transitions"}}
			member := primary
			member.ID, member.Title, member.Prompt = "b", "Second check", "Summarize the Inbox"
			member.Signals = []string{"inbox"}
			sc := setTasks(s, primary, member)
			s.runDue(t.Context(), now)
			sc.inflight.Wait()
			if uncertain {
				if f.sent() != 0 || f.made != 0 {
					t.Fatalf("sent a fallback after an uncertain delivery: sends=%d new chats=%d", f.sent(), f.made)
				}
				for _, task := range []Task{primary, member} {
					if run := lastRunOf(t, s, task.ID); run.Status != runFailed || !run.DeliveryUnknown {
						t.Fatalf("%s run = %+v", task.ID, run)
					}
				}
				return
			}
			var fallbacks []string
			f.mu.Lock()
			for _, send := range f.sends {
				if send["session_id"] == nil || send["session_id"] == "" {
					fallbacks = append(fallbacks, send["text"].(string))
				}
			}
			f.mu.Unlock()
			if len(fallbacks) != 2 || !strings.Contains(fallbacks[0], primary.Prompt) || strings.Contains(fallbacks[0], member.Prompt) ||
				!strings.Contains(fallbacks[1], member.Prompt) || strings.Contains(fallbacks[1], primary.Prompt) {
				t.Fatalf("fallback sends = %q", fallbacks)
			}
			for _, task := range []Task{primary, member} {
				if run := lastRunOf(t, s, task.ID); run.Status != runOK || run.Conversation != "new" {
					t.Fatalf("%s run = %+v", task.ID, run)
				}
			}
		})
	}
}

func TestCoalescedRoutinesSplitAfterConversationDeletion(t *testing.T) {
	for _, own := range []bool{false, true} {
		name := "source conversation"
		if own {
			name = "previous run conversation"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			f := readyHub()
			f.ownModels = true
			f.known["shared"] = true
			st := &memStore{}
			row := deletedConversation{Machine: "server", ID: "shared", At: now}
			if err := st.PutSetting(t.Context(), deletedConversationsKey, map[string]deletedConversation{
				runtimeListID(row.Machine, row.ID): row,
			}); err != nil {
				t.Fatal(err)
			}
			s := newServiceOn(t, f, st)
			primary := Task{ID: "a", Title: "First check", Prompt: "Summarize the to-do list", Repeat: repeatInterval, At: now,
				EveryMinutes: 15, Enabled: true, Signals: []string{"todo_transitions"}}
			if own {
				primary.RunMachineID, primary.RunSessionID, primary.RunLauncher = row.Machine, row.ID, "claude"
			} else {
				primary.MachineID, primary.SessionID = row.Machine, row.ID
			}
			member := primary
			member.ID, member.Title, member.Prompt = "b", "Second check", "Summarize the Inbox"
			member.Signals = []string{"inbox"}
			if primary.routineCoalesceTarget() == "" || primary.routineCoalesceTarget() != member.routineCoalesceTarget() {
				t.Fatal("test routines do not share a coalescing target")
			}
			sc := setTasks(s, primary, member)
			s.runDue(t.Context(), now)
			sc.inflight.Wait()
			if f.sent() != 2 || f.made != 2 {
				t.Fatalf("expected two separate fallbacks, got %d sends and %d new chats", f.sent(), f.made)
			}
			first, second := lastRunOf(t, s, primary.ID), lastRunOf(t, s, member.ID)
			if first.Status != runOK || second.Status != runOK || first.DeliveryUnknown || second.DeliveryUnknown ||
				first.SessionID == "" || second.SessionID == "" || first.SessionID == second.SessionID ||
				first.Conversation != "new" || second.Conversation != "new" {
				t.Fatalf("expected successful independent runs, got %+v and %+v", first, second)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, send := range f.sends {
				text, _ := send["text"].(string)
				if strings.Contains(text, primary.Prompt) == strings.Contains(text, member.Prompt) {
					t.Fatalf("fallback carried the wrong prompt: %q", text)
				}
			}
		})
	}
}

func TestRoutineSignalEdits(t *testing.T) {
	f := readyHub()
	f.ownModels = true
	st := &memStore{}
	s := newServiceOn(t, f, st)
	setTasks(s, Task{ID: "daily", Title: "Daily", Prompt: "Example", Repeat: repeatDaily, Time: "09:00", Enabled: true})
	const path = "tasks/daily"
	for _, tc := range []struct {
		body   string
		status int
		want   []string
	}{
		{`{"signals":["inbox"],"SIGNAL_MARKS":"ignored"}`, http.StatusOK, []string{"inbox"}},
		{`{"title":"Renamed","signal_marks":{"inbox":{"count":99,"digest":"example"}}}`, http.StatusOK, []string{"inbox"}},
		{`{"signals":["example"]}`, http.StatusBadRequest, []string{"inbox"}},
		{`{"signals":null}`, http.StatusOK, nil},
	} {
		resp := scheduleRequest(s, http.MethodPut, path, tc.body)
		saved, _ := taskByID(s, "daily")
		if resp.Code != tc.status || !slices.Equal(saved.Signals, tc.want) || len(saved.SignalMarks) != 0 || strings.Contains(resp.Body.String(), `"signal_marks"`) {
			t.Fatalf("PUT %s = %d %s, signals=%v marks=%v", tc.body, resp.Code, resp.Body, saved.Signals, saved.SignalMarks)
		}
		var stored []Task
		if ok, err := st.Setting(t.Context(), tasksKey, &stored); err != nil || !ok || len(stored) != 1 || !slices.Equal(stored[0].Signals, tc.want) {
			t.Fatalf("stored tasks = %+v, ok=%v, err=%v", stored, ok, err)
		}
	}
	if _, err := s.toolScheduleRoutine(t.Context(), "", "", json.RawMessage(`{"id":"daily","signals":["needs_you"]}`)); err != nil {
		t.Fatal(err)
	}
	if task, _ := taskByID(s, "daily"); !slices.Equal(task.Signals, []string{"needs_you"}) {
		t.Fatalf("tool saved signals = %v", task.Signals)
	}
	if _, err := s.toolScheduleRoutine(t.Context(), "", "", json.RawMessage(`{"id":"daily","signals":["example"]}`)); err == nil {
		t.Fatal("tool accepted unknown signal")
	}
}

func TestGoldenMergedRoutinePrompt(t *testing.T) {
	due := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		task := Task{Title: "First check", Prompt: "Check the to-do list", Repeat: repeatDaily, signalLang: lang,
			mergedPrompts: []prompts.RoutinePrompt{{Title: "Second check", Prompt: "Check the Inbox"},
				{Title: "Third check", Prompt: "Check the agents\nReport failures"}}}
		golden(t, "merged_routine."+string(lang), taskPrompt(task, due, due, time.UTC, false, false, false))
	}
}
