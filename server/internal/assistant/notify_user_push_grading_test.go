package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// When the hub's ln mode held a notify_user notice for the briefing, the tool answer tells the model it did not reach
// the phone, so the model never believes the user was alerted.
func TestNotifyUserHeldNoticeTellsModelItWentToBriefing(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
	s := newTestService(t, f)

	out, err := runTool(s, "routine-conv", "notify_user", map[string]any{
		"title": "Scheduled run finished", "body": "The nightly report is ready.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "已转成简报") {
		t.Fatalf("answer = %q, want it to say the notice went to the briefing", out)
	}
	// The tool leaves the level empty for the hub; the hub (in real ln mode) levels a non-main conversation's notice
	// P1 and records the intercept that produced this held answer.
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want the one notify_user push with its level left empty", f.pushes)
	}
}

// A push that actually went out answers as before, with no briefing wording.
func TestNotifyUserDeliveredAnswersSent(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	out, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Done", "body": "PR merged", "push_level": "P0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != i18n.T(s.lang(t.Context()), "assistant-notify.dispatched_notice") {
		t.Fatalf("answer = %q, want dispatch without a delivery claim", out)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != assistantwire.LevelP0 {
		t.Fatalf("pushed = %+v, want the one explicit P0 push", f.pushes)
	}
}

// With no push_level named the tool must pass an empty level, not normalize it to P1: in ln mode the hub then levels
// it by conversation (the main conversation's ordinary notices still interrupt), and with ln mode off the hub derives
// P1 itself. Prefilling P1 here would make the hub's main-conversation rule unreachable (#7732).
func TestNotifyUserKeepsAnEmptyLevelForTheHub(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	if _, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Ready", "body": "The report is ready.",
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want one notification whose level is left empty for the hub", f.pushes)
	}
}

type briefingFirstSendHub struct {
	*fakeHub
	send func(DeviceCall) (json.RawMessage, error)
}

func (h briefingFirstSendHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == DeviceAssistantSend {
		return h.send(call)
	}
	return h.fakeHub.DeviceCall(ctx, call)
}

func TestNotifyUserDuringFirstScheduledBriefingSend(t *testing.T) {
	for _, tc := range []struct {
		name, launcher string
		fail           bool
	}{
		{name: "Claude preassigned session", launcher: "claude"},
		{name: "Claude start RPC failure clears round", launcher: "claude", fail: true},
		{name: "Codex native session", launcher: "codex"},
		{name: "Codex first turn RPC failure clears round", launcher: "codex", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := readyHub()
			fake.notifyResult = NotifyResult{OK: true, GradingBasis: assistantwire.GradingBasisScheduledBriefing}
			hub := &briefingFirstSendHub{fakeHub: fake}
			s := newTaskExecutionWaitService(t, fake, hub, "")
			task := Task{ID: "rt_first", Title: "First briefing", Prompt: "Summarize the queue",
				Repeat: repeatDaily, Enabled: true, EveryRunNotice: true}
			task.NoticeGrant = task.noticeBasis()
			setTasks(s, task)
			setModel(t, s, "task."+task.ID, ModelBinding{Provider: "launcher." + tc.launcher})

			const nativeSession = "briefing-native-session"
			var firstTurn proto.Item
			var sessionID string
			starts, sends := 0, 0
			fake.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{firstTurn}}, nil
			})
			hub.send = func(call DeviceCall) (json.RawMessage, error) {
				var params struct {
					SessionID    string               `json:"session_id"`
					NewSessionID string               `json:"new_session_id"`
					Text         string               `json:"text"`
					Source       *proto.MessageSource `json:"message_source"`
				}
				if err := json.Unmarshal(call.Params, &params); err != nil {
					t.Fatal(err)
				}
				if tc.launcher == "codex" && params.SessionID == "" {
					starts++
					if params.Text != "" || params.NewSessionID != "" {
						t.Fatalf("native thread must be created before sending its first prompt: %s", call.Params)
					}
					return json.RawMessage(`{"session_id":"briefing-native-session"}`), nil
				}
				sends++
				sessionID = params.NewSessionID
				if tc.launcher == "codex" {
					sessionID = params.SessionID
					if sessionID != nativeSession {
						t.Fatalf("first prompt went to %q", sessionID)
					}
				}
				if sessionID == "" || params.Text == "" {
					t.Fatalf("missing session id or first prompt: %s", call.Params)
				}
				firstTurn = proto.Item{Role: "user", Kind: proto.KindText,
					Text: prompts.MessageSourceText(params.Text, params.Source), TS: time.Now()}
				out, err := s.runTool(t.Context(), call.Device, sessionID, "notify_user", json.RawMessage(`{"title":"Ready","body":"Report complete","push_level":"P1"}`))
				if err != nil || !strings.Contains(out, "push_grading=scheduled_briefing") {
					t.Fatalf("first turn notify_user: %q (%v)", out, err)
				}
				if tc.fail {
					return nil, errors.New("first send failed")
				}
				return json.Marshal(map[string]string{"session_id": sessionID})
			}
			now := time.Now()
			sess, err := s.runTask(task, now, now, false, false)
			if (err != nil) != tc.fail || sends != 1 || (starts == 1) != (tc.launcher == "codex") {
				t.Fatalf("launches %d, sends %d, session %+v, error %v", starts, sends, sess, err)
			}
			if tc.fail {
				if _, roundOK := s.liveRound("server", sessionID, time.Now()); roundOK {
					t.Fatal("failed launch retained the scheduled round")
				}
			}
			if pushes := fake.pushed(); len(pushes) == 0 || !pushes[0].ScheduledBriefing {
				t.Fatalf("first turn sent without the exemption: %+v", pushes)
			}
		})
	}
}

func TestNotifyUserManualRunHasNoBriefingExemption(t *testing.T) {
	hub := readyHub()
	service := newTaskExecutionWaitService(t, hub, hub, "")
	task := Task{ID: "rt_manual", Title: "Manual report", Prompt: "Read the queue", Repeat: repeatDaily, Enabled: true, EveryRunNotice: true}
	task.NoticeGrant = task.noticeBasis()
	setTasks(service, task)
	session, err := service.runTaskNow(t.Context(), task.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	round, live := service.liveRound(session.MachineID, session.SessionID, time.Now())
	if !live || round.runID != "" || round.noticeBasis != "" {
		t.Fatalf("manual round: %+v, live %v", round, live)
	}
	if _, err := service.runTool(t.Context(), session.MachineID, session.SessionID, "notify_user", json.RawMessage(`{"title":"Report","push_level":"P1"}`)); err != nil {
		t.Fatal(err)
	}
	if pushes := hub.pushed(); len(pushes) == 0 || pushes[len(pushes)-1].ScheduledBriefing {
		t.Fatalf("manual notices: %+v", pushes)
	}
}

func TestNotifyUserScheduledBriefingGrading(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		push                                       string
		every, facts, approved, live, mutate, want bool
	}{
		{name: "ordinary turn", every: true, approved: true},
		{name: "default schedule push", live: true},
		{name: "asked schedule push", push: pushAsked, live: true},
		{name: "owner-approved every", every: true, approved: true, live: true, want: true},
		{name: "unaudited push marker", every: true, live: true},
		{name: "mid-round edit cannot gain exemption", live: true, mutate: true},
		{name: "mid-round edit invalidates prior approval", every: true, approved: true, live: true, mutate: true},
		{name: "built-in facts briefing", facts: true, live: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHub().withMachine()
			hub.ownModels = true
			s := newTestService(t, hub)
			task := Task{ID: "rt_report", Title: "Morning report", Prompt: "Read the queue", Enabled: true,
				Repeat: repeatDaily, Push: tc.push, EveryRunNotice: tc.every, Facts: tc.facts}
			if tc.facts {
				task = tasksFrom(defaultRoutines(s.lang(t.Context())), nil)[0]
			}
			if tc.approved {
				task.NoticeGrant = task.noticeBasis()
			}
			setTasks(s, task)
			now := time.Now()
			task.promptRunID = "run-first"
			if tc.live {
				s.noteRound("server", "routine-conv", task.ID, task.grantBasis(), now, task)
			}
			if tc.mutate {
				edited := task
				edited.EveryRunNotice = !tc.every
				edited.Title = "Changed while running"
				edited.NoticeGrant = edited.noticeBasis()
				setTasks(s, edited)
			}
			hub.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{{Role: "user", Kind: proto.KindText,
					Text: prompts.MessageSourceText(task.Prompt, taskMessageSource(task)),
					TS:   now}}}, nil
			})
			hub.notifyResult = NotifyResult{OK: true}
			if tc.want {
				hub.notifyResult.GradingBasis = assistantwire.GradingBasisScheduledBriefing
			}
			out, err := s.runTool(context.Background(), "server", "routine-conv", "notify_user", json.RawMessage(`{"title":"Ready","body":"Report complete","push_level":"P1"}`))
			if err != nil || len(hub.pushes) != 1 || hub.pushes[0].ScheduledBriefing != tc.want ||
				hub.pushes[0].Level != assistantwire.LevelP1 || strings.Contains(out, "push_grading=scheduled_briefing") != tc.want {
				t.Fatalf("answer %q, pushes %+v, error %v", out, hub.pushes, err)
			}
			if tc.want {
				hub.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
				_, err := s.runTool(t.Context(), "server", "routine-conv", "notify_user", json.RawMessage(`{"title":"Again","push_level":"P1"}`))
				if err != nil || len(hub.pushes) != 2 || hub.pushes[1].ScheduledBriefing {
					t.Fatalf("repeat notice: %+v, %v", hub.pushes, err)
				}
			}
		})
	}
}
