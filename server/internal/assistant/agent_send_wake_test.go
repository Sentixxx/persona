package assistant

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func pendingAgentSendWakes(s *Service) []superviseSignal {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	var wakes []superviseSignal
	for _, g := range s.supervise.pending {
		if g.Kind == sigAgentSendReplies {
			wakes = append(wakes, g)
		}
	}
	return wakes
}

func expectAgentSendWake(t *testing.T, s *Service, self, todo string, details ...string) superviseSignal {
	t.Helper()
	wakes := pendingAgentSendWakes(s)
	if len(wakes) != 1 || wakes[0].To != self || wakes[0].Todo != todo {
		t.Fatalf("reply wakes = %+v, want one for %q on to-do %q", wakes, self, todo)
	}
	for _, detail := range details {
		if !strings.Contains(wakes[0].Detail, detail) {
			t.Errorf("wake detail %q does not contain %q", wakes[0].Detail, detail)
		}
	}
	return wakes[0]
}

func agentSendWakeSession(id, title string) proto.Session {
	return proto.Session{SessionID: id, Title: title, Cwd: "/code/app", Status: proto.StatusIdle, Rev: 1}
}

func TestAgentSendReplyBatchWaitsForEveryTarget(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx, sentAt := t.Context(), time.Now().Add(-time.Minute)
	todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
		t.Fatal(err)
	}
	rows := []proto.Session{
		agentSendWakeSession("agent-a", "Auditor"),
		agentSendWakeSession("agent-b", "Builder"),
		agentSendWakeSession("agent-c", "Checker"),
	}
	for _, row := range rows {
		if err := s.linkTodoAgent(ctx, todo.ID, "box", row.SessionID, row.Title, row.Cwd, "codex"); err != nil {
			t.Fatal(err)
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
	}
	for i, row := range rows {
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		if i < len(rows)-1 && len(pendingAgentSendWakes(s)) != 0 {
			t.Fatalf("a wake was queued after only %d replies", i+1)
		}
	}
	g := expectAgentSendWake(t, s, "conv1", todo.ID, "Auditor (box/agent-a): replied", "Builder (box/agent-b): replied", "Checker (box/agent-c): replied")
	if !g.userLevel() || !g.urgent() || !supervisionBatchImmediate(g) {
		t.Fatalf("reply wake did not bypass routine batching: %+v", g)
	}
	s.noteAgentSendReplyObserved("box", rows[2], sentAt.Add(time.Minute))
	if later := expectAgentSendWake(t, s, "conv1", todo.ID); later.Key != g.Key {
		t.Fatalf("repeated observation replaced %q with %q", g.Key, later.Key)
	}
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], g.Detail) {
		t.Fatalf("sender got %q, want one wake with %q", got, g.Detail)
	}
}

func TestAgentSendReplyBurstRetractsWakeWhileSenderIsBusy(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx, sentAt := t.Context(), time.Now().Add(-time.Minute)
	first, second := agentSendWakeSession("agent-a", "Auditor"), agentSendWakeSession("agent-b", "Builder")
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking})
	s.trackAgentSendReplyWait(ctx, "conv1", "box", first, sentAt)
	s.noteAgentSendReplyObserved("box", first, sentAt.Add(time.Second))
	old := expectAgentSendWake(t, s, "conv1", "", "Auditor")
	s.sendDigest(ctx)
	if got := s.queuedFor("conv1"); got != 0 {
		t.Fatalf("the incomplete burst left %d relays behind the sender's active turn", got)
	}
	expectAgentSendWake(t, s, "conv1", "", "Auditor")

	s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt.Add(2*time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("registering another target left the first wake pending: %+v", wakes)
	}
	s.signal(old)
	s.restoreDigest([]superviseSignal{old}, time.Time{}, time.Time{})
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("a digest retry restored the superseded wake: %+v", wakes)
	}
	s.noteAgentSendReplyObserved("box", second, sentAt.Add(3*time.Second))
	if g := expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder"); g.Key == old.Key {
		t.Fatalf("the expanded burst reused wake key %q", old.Key)
	}
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "Auditor") || !strings.Contains(got[0], "Builder") {
		t.Fatalf("sender got %q, want one wake for both targets", got)
	}

	// An identical result from a later send is a new wake, even within the semantic deduplication window.
	for _, seconds := range []time.Duration{4, 6} {
		s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt.Add(seconds*time.Second))
		s.noteAgentSendReplyObserved("box", second, sentAt.Add((seconds+1)*time.Second))
		g := expectAgentSendWake(t, s, "conv1", "", "Builder")
		if strings.Contains(g.Detail, "Auditor") {
			t.Fatalf("a delivered target carried into the next batch: %+v", g)
		}
		s.sendDigest(ctx)
	}
	if got := sendsToConversation(f, "conv1"); len(got) != 3 {
		t.Fatalf("sender got %d wakes, want one per completed burst: %q", len(got), got)
	}
}

func TestAgentSendReplyReconcilesFastTurns(t *testing.T) {
	for _, change := range []string{"revision", "update time", "working poll"} {
		t.Run(change, func(t *testing.T) {
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			sentAt := time.Now()
			idle := agentSendWakeSession("agent-a", "Auditor")
			idle.UpdatedAt = sentAt.Add(-time.Second)
			s.trackAgentSendReplyWait(t.Context(), "conv1", "box", idle, sentAt)
			s.reconcileAgentSendReplyWaits("box", []proto.Session{idle}, sentAt.Add(time.Second))
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("an unchanged idle row settled the reply: %+v", wakes)
			}
			stopped := idle
			switch change {
			case "revision":
				stopped.Rev++
			case "update time":
				stopped.UpdatedAt = sentAt.Add(time.Second)
			case "working poll":
				working := idle
				working.Status = proto.StatusWorking
				s.reconcileAgentSendReplyWaits("box", []proto.Session{working}, sentAt.Add(2*time.Second))
			}
			s.reconcileAgentSendReplyWaits("box", []proto.Session{stopped}, sentAt.Add(3*time.Second))
			expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
		})
	}
}

func TestAgentSendReplyBatchSettlesUnavailableTargets(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "offline row"
		if missing {
			name = "missing row"
		}
		t.Run(name, func(t *testing.T) {
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			sentAt := time.Now()
			rows := []proto.Session{
				agentSendWakeSession("agent-a", "Auditor"), agentSendWakeSession("agent-b", "Builder"),
				agentSendWakeSession("agent-c", "Checker"), agentSendWakeSession("agent-d", "Deployer"),
			}
			for _, row := range rows {
				s.trackAgentSendReplyWait(t.Context(), "conv1", "box", row, sentAt)
			}
			rows[0].Rev++
			rows[1].Status, rows[1].PendingInteractions = proto.StatusBlocked, 1
			rows[2].Rev++
			rows[2].TurnError = "API Error: 503"
			rows[3].Status = proto.StatusOffline
			if missing {
				rows = rows[:3]
			}
			s.reconcileAgentSendReplyWaits("box", rows, sentAt.Add(agentSendOfflineGrace-time.Nanosecond))
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("the offline grace had not elapsed: %+v", wakes)
			}
			s.reconcileAgentSendReplyWaits("box", rows, sentAt.Add(agentSendOfflineGrace))
			g := expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied", "Builder (box/agent-b): needs_you",
				"Checker (box/agent-c): interrupted", "Deployer (box/agent-d): offline")
			if !g.AgentSendIncomplete {
				t.Fatal("a batch with offline, interrupted, and blocked targets claims they all replied")
			}
		})
	}
}

func TestAgentSendReplyWaitExpiresWithoutFleetEvents(t *testing.T) {
	s, _ := newQuietService(t)
	s.stopSuperviseTimers()
	sentAt := time.Now()
	row := agentSendWakeSession("agent-a", "Auditor")
	s.trackAgentSendReplyWait(t.Context(), "conv1", "box", row, sentAt)
	s.pruneExpiredAgentSendWaits(sentAt.Add(agentSendWaitTTL))
	s.noteAgentSendReplyObserved("box", row, sentAt.Add(agentSendWaitTTL+time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("an expired wait woke its sender: %+v", wakes)
	}
}

func TestAgentSendReplySweepUsesCachedOfflineRow(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.s.stopSuperviseTimers()
	sentAt := time.Now()
	ft.d.mu.Lock()
	ft.d.machines["mac"].connected = sentAt
	ft.d.mu.Unlock()
	row := agentSendWakeSession("agent-a", "Auditor")
	ft.s.trackAgentSendReplyWait(t.Context(), "conv1", "mac", row, sentAt)
	row.Status = proto.StatusOffline
	ft.d.setSessions("mac", []proto.Session{row})
	ft.s.sweepAgentSendReplyWaits(sentAt.Add(agentSendOfflineGrace - time.Nanosecond))
	if wakes := pendingAgentSendWakes(ft.s); len(wakes) != 0 {
		t.Fatalf("the offline grace had not elapsed: %+v", wakes)
	}
	ft.s.sweepAgentSendReplyWaits(sentAt.Add(agentSendOfflineGrace))
	expectAgentSendWake(t, ft.s, "conv1", "", "Auditor (mac/agent-a): offline")
}

func TestAgentSendReplyWakeUsesInlineObservation(t *testing.T) {
	for _, state := range []string{"completed", "timeout"} {
		t.Run(state, func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			row := agentSendWakeSession("agent-a", "Auditor")
			f.setSessions("box", row)
			f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
				var p struct {
					InputID string `json:"client_msg_id"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				if state == "completed" {
					at := time.Now()
					f.items = inlineItems(p.InputID, at)
					f.sessions["box"][0].UpdatedAt = at.Add(time.Second)
				}
				return map[string]bool{"ok": true}, nil
			})
			out, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": "box", "session_id": row.SessionID, "text": "Check the release", "wait_seconds": 1,
			})
			if err != nil || !strings.Contains(out, `"state":"`+state+`"`) {
				t.Fatalf("agent_send = %q, %v, want inline %s", out, err, state)
			}
			s.noteAgentSendReplyObserved("box", row, time.Now())
			if state == "timeout" {
				expectAgentSendWake(t, s, "conv1", "", "Auditor")
			} else if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("already observed inline, yet queued a wake: %+v", wakes)
			}
		})
	}
}

func TestAgentSendReplyWakeSkipsFailedSend(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	row := agentSendWakeSession("agent-a", "Auditor")
	f.setSessions("box", row)
	wantErr := errors.New("node rejected the send")
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return nil, wantErr })
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": row.SessionID, "text": "Check the release"}); err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("agent_send error = %v, want %v", err, wantErr)
	}
	s.noteAgentSendReplyObserved("box", row, time.Now())
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("failed send left a reply wait: %+v", wakes)
	}
}

func TestAgentSendReplyWakeSkipsExitOnlyCommandsAndHandoffs(t *testing.T) {
	for _, command := range []string{"/exit", " /quit\n"} {
		t.Run(strings.TrimSpace(command), func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			row := agentSendWakeSession("agent-a", "Auditor")
			f.setSessions("box", row)
			if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": row.SessionID, "text": command}); err != nil {
				t.Fatal(err)
			}
			if got := sentToAgent(f); len(got) != 1 {
				t.Fatalf("command did not dispatch: %q", got)
			}
			s.noteAgentSendReplyObserved("box", row, time.Now())
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("close command waited for a reply: %+v", wakes)
			}
		})
	}
	t.Run("handoff", func(t *testing.T) {
		s, f, origin, _, receiving := handoffTestTodos(t, nil)
		s.stopSuperviseTimers()
		receipt, err := sendHandoffTest(t, s, f, "conv1", origin.ID, receiving.ID, strings.Repeat("a", 40))
		if err != nil || receipt["todo_id"] != origin.ID {
			t.Fatalf("handoff not sent: %+v, %v", receipt, err)
		}
		s.noteAgentSendReplyObserved("box", proto.Session{SessionID: "receiver", Status: proto.StatusDone}, time.Now())
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("handoff left an ordinary reply wait: %+v", wakes)
		}
	})
	if !shouldTrackAgentSendWake("/exit", 1, nil) || !shouldTrackAgentSendWake("/EXIT", 0, nil) ||
		!shouldTrackAgentSendWake("work", 0, &agentWaitResult{State: "unavailable"}) || shouldTrackAgentSendWake("work", 0, &agentWaitResult{State: "question"}) {
		t.Fatal("reply tracking disagrees with command or inline observation semantics")
	}
}

func TestAgentSendReplyDigestCoalescesWithTodoTurn(t *testing.T) {
	for _, kind := range []string{sigReview, sigIdle} {
		t.Run(kind, func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			ctx, at := t.Context(), time.Now().Add(-time.Minute)
			todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
				t.Fatal(err)
			}
			if kind == sigReview {
				if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
					v.State = reviewPending
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			s.signal(superviseSignal{Todo: todo.ID, Kind: kind, Key: "turn-end", At: at})
			s.signal(superviseSignal{Todo: todo.ID, Kind: sigAgentSendReplies, Key: "task-wake", At: at, To: "conv1", Detail: "Same to-do reply"})
			s.signal(superviseSignal{Kind: sigAgentSendReplies, Key: "standalone-wake", At: at, To: "conv1", Detail: "Standalone reply"})
			s.sendDigest(ctx)
			got := sendsToConversation(f, "conv1")
			if len(got) != 1 || !strings.Contains(got[0], "signal="+kind) || strings.Count(got[0], "signal="+sigAgentSendReplies) != 1 ||
				strings.Contains(got[0], "Same to-do reply") || !strings.Contains(got[0], "Standalone reply") {
				t.Fatalf("recipient digest = %q, want the turn end and the standalone reply", got)
			}
		})
	}
}

func TestAgentSendReplyWakeFromToolThroughFleetToSendingSideConversation(t *testing.T) {
	e := newSupervisedEnv(t, false)
	e.s.stopSuperviseTimers()
	e.task("conv1", "conv1")
	now := time.Now()
	e.d.mu.Lock()
	e.d.machines["mac"].connected = now
	e.d.mu.Unlock()
	row := supAgentSession()
	row.Status, row.Rev, row.UpdatedAt = proto.StatusIdle, 1, now
	e.sessions("mac", row)
	args, err := json.Marshal(map[string]string{"machine": "mac", "session_id": supAgent, "text": "Please report the release status"})
	if err != nil {
		t.Fatal(err)
	}
	result := e.s.Tool(t.Context(), ToolCall{MachineID: "server", SessionID: "side1", Name: "agent_send", Arguments: args})
	if result.IsError || len(sentToAgent(e.f)) != 1 {
		t.Fatalf("agent_send did not reach the target: %+v", result)
	}
	// The node may skip the working row for a fast answer.
	row.Status, row.Rev, row.UpdatedAt = proto.StatusDone, 2, now.Add(time.Second)
	e.sessions("mac", row)
	expectAgentSendWake(t, e.s, "side1", "", supAgent)
	e.s.toldRecipient("side1", time.Now())
	e.s.sendDigest(t.Context())
	got := sendsToConversation(e.f, "side1")
	if len(got) != 1 || !strings.Contains(got[0], "signal="+sigAgentSendReplies) || !strings.Contains(got[0], "agent_read") {
		t.Fatalf("side conversation received %q, want the reply wake", got)
	}
	if got := sendsToConversation(e.f, "conv1"); len(got) != 0 {
		t.Fatalf("the to-do's supervisor received the sender's wake: %q", got)
	}
}
