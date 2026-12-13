package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func failInboxForRetry(h *inboxHub, it *InboxItem) {
	h.inbox.mu.Lock()
	defer h.inbox.mu.Unlock()
	it.Recap = "The current quote is ready"
	h.inbox.failHandling(it, "The previous attempt timed out", time.Now().Add(-time.Hour))
}

func retryInboxCall(t *testing.T, h *inboxHub, id string, role ...string) (int, map[string]any) {
	t.Helper()
	return inboxCall(t, h.routes(), http.MethodPost, "/api/v1/inbox/"+id+"/retry", "", role...)
}

func inboxProcessingStarts(h *inboxHub) int {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return h.f.made
}

func TestInboxRetryReusesConversationOnce(t *testing.T) {
	h, _, it := handledHub(t)
	h.inbox.handing.Lock()
	t.Cleanup(h.inbox.handing.Unlock)
	failInboxForRetry(h, it)
	starts := inboxProcessingStarts(h)
	var wg sync.WaitGroup
	ready := make(chan struct{})
	statuses := make(chan int, 2)
	for range 2 {
		wg.Go(func() {
			<-ready
			code, out := retryInboxCall(t, h, it.ID)
			switch code {
			case http.StatusOK:
				handling, _ := out["handling"].(map[string]any)
				agent, _ := out["agent"].(map[string]any)
				if handling["state"] != HandlingLooking || handling["session_id"] != "s1" || handling["error"] != nil || agent["state"] != AgentRunning {
					t.Errorf("retry returned %v", out)
				}
			case http.StatusConflict:
				if out["code"] != "inbox_retry_stale" || out["item"] == nil {
					t.Errorf("duplicate returned %v", out)
				}
			}
			statuses <- code
		})
	}
	close(ready)
	wg.Wait()
	first, second := <-statuses, <-statuses
	if min(first, second) != http.StatusOK || max(first, second) != http.StatusConflict {
		t.Fatalf("concurrent retries returned %d and %d", first, second)
	}
	h.deliverPending(context.Background())
	h.deliverPending(context.Background())
	if sent := h.f.sentToAgents(); len(sent) != 1 || !strings.Contains(sent[0], "The previous attempt timed out") || inboxProcessingStarts(h) != starts {
		t.Fatalf("retry did not wake the existing conversation once: %v", sent)
	}
}

func TestInboxRetryDeliversPendingNotes(t *testing.T) {
	h, _, it := handledHub(t)
	h.inbox.handing.Lock()
	t.Cleanup(h.inbox.handing.Unlock)
	ctx := context.Background()
	cfg := InboxAgentConfig{Enabled: true}
	now := time.Now()
	const source = "The quote should include delivery"
	const instruction = "Check delivery costs before drafting"
	const first = "Use the original item number"
	const readNotice = "已经在来源里看过这件事的最新消息"

	h.inbox.mu.Lock()
	h.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: first}, true, now)
	for range 16 {
		h.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: "Keep checking the quote"}, true, now)
	}
	it.Last, it.Context = "101", source
	h.inbox.mu.Unlock()
	h.saveWrites(ctx, h.inbox.escalate(now.Add(-time.Hour), now), "its escalation")
	h.inbox.mu.Lock()
	h.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: instruction}, true, now)
	h.inbox.mu.Unlock()

	h.f.mu.Lock()
	h.f.failSend = errors.New("delivery refused")
	h.f.mu.Unlock()
	h.deliverPending(ctx)
	failedAt := now.Add(agentTimeout(cfg) + time.Second)
	h.sweepInboxAgents(ctx, cfg, failedAt)
	// A source read can join the deferred queue after handling has failed.
	h.inbox.mu.Lock()
	h.inbox.queueInboxWake(it, inboxNote{Name: prompts.NoteSelfRead}, false, failedAt)
	h.inbox.mu.Unlock()
	row := inboxAgentStoppedSnapshot(t, h, it)
	if row.Handling.State != HandlingFailed || row.Agent.Of != row.Last || len(row.Agent.Pending) != 20 || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("failed delivery did not leave a full pending queue: %s, of=%q, last=%q, pending=%d", row.Handling.State, row.Agent.Of, row.Last, len(row.Agent.Pending))
	}

	h.f.mu.Lock()
	h.f.failSend = nil
	h.f.mu.Unlock()
	starts := inboxProcessingStarts(h)
	if code, out := retryInboxCall(t, h, it.ID); code != http.StatusOK {
		t.Fatalf("retry: %d %v", code, out)
	}
	h.deliverPending(ctx)
	h.deliverPending(ctx)
	sent := h.f.sentToAgents()
	row = inboxAgentStoppedSnapshot(t, h, it)
	if len(sent) != 1 || row.Agent.SessionID != "s1" || len(row.Agent.Pending) != 0 || inboxProcessingStarts(h) != starts {
		t.Fatalf("retry did not drain the existing conversation's queue once: session=%q, pending=%d, sends=%d", row.Agent.SessionID, len(row.Agent.Pending), len(sent))
	}
	for _, want := range []string{first, source, instruction, readNotice} {
		if strings.Count(sent[0], want) != 1 {
			t.Errorf("expected exactly one copy of %q in the retry delivery: %s", want, sent[0])
		}
	}
}

func TestInboxRetryStartsWithRecapAndChain(t *testing.T) {
	for _, previous := range []string{"without conversation", "with missing conversation"} {
		t.Run(previous, func(t *testing.T) {
			h, _, it := handledHub(t)
			h.inbox.handing.Lock()
			t.Cleanup(h.inbox.handing.Unlock)
			if previous == "without conversation" {
				h.inbox.mu.Lock()
				it.Agent = nil
				it.Handling = nil
				h.inbox.mu.Unlock()
			} else {
				// Reserve s1 for the old processing conversation before the fake allocates a new ID.
				h.f.mu.Lock()
				h.f.made = 1
				h.f.mu.Unlock()
				h.originSet(context.Background(), "server", "s1", OriginInbox, it.ID, "")
			}
			failInboxForRetry(h, it)
			starts := inboxProcessingStarts(h)
			if code, out := retryInboxCall(t, h, it.ID); code != http.StatusOK {
				t.Fatalf("retry: %d %v", code, out)
			}
			if previous == "with missing conversation" {
				h.f.setSessions("server")
				h.f.mu.Lock()
				h.f.failSend = errors.New("no such session")
				h.f.mu.Unlock()
				h.deliverPending(context.Background())
				h.f.mu.Lock()
				h.f.failSend = nil
				h.f.mu.Unlock()
			}
			h.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
			row := inboxAgentStoppedSnapshot(t, h, it)
			if row.Handling.State != HandlingLooking || row.Agent.SessionID == "" || inboxProcessingStarts(h) != starts+1 ||
				previous == "with missing conversation" && row.Agent.SessionID == "s1" {
				t.Fatalf("retry did not start a fresh conversation: %+v, %+v", row.Handling, row.Agent)
			}
			prompt, _ := h.f.lastSend(t)["text"].(string)
			for _, want := range []string{row.Recap, "The previous attempt timed out", "处理链条"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("fresh conversation prompt lacks %q: %s", want, prompt)
				}
			}
		})
	}
}

func TestInboxRetryUsesLinkedAgentStop(t *testing.T) {
	for _, scenario := range []string{"still working", "stop already recorded", "processing conversation absent", "agent missing"} {
		t.Run(scenario, func(t *testing.T) {
			h, it, sess := newInboxAgentStoppedHub(t)
			ctx := context.Background()
			cfg := InboxAgentConfig{Enabled: true}
			failInboxForRetry(h, it)
			switch scenario {
			case "still working":
				working := sess
				working.Status = proto.StatusWorking
				h.f.setSessions(sess.MachineID, working)
			case "stop already recorded":
				h.recordInboxAgentStops(ctx, sess)
			case "processing conversation absent":
				h.inbox.mu.Lock()
				it.Agent.MachineID, it.Agent.SessionID = "", ""
				it.Handling.MachineID, it.Handling.SessionID = "", ""
				h.inbox.mu.Unlock()
			case "agent missing":
				h.f.setSessions(sess.MachineID)
			}
			starts := inboxProcessingStarts(h)
			agentStarts := h.f.startCount()
			if code, out := retryInboxCall(t, h, it.ID); code != http.StatusOK || out["handling"].(map[string]any)["state"] != HandlingAgent {
				t.Fatalf("retry: %d %v", code, out)
			}
			h.sweepInboxAgents(ctx, cfg, time.Now())
			if scenario == "still working" {
				h.deliverPending(ctx)
				h.startInboxAgents(ctx, cfg)
				if row := inboxAgentStoppedSnapshot(t, h, it); row.Handling.State != HandlingAgent || len(h.f.sentToAgents()) != 0 || inboxProcessingStarts(h) != starts {
					t.Fatalf("retry restarted work while the Agent was still working: %+v", row.Handling)
				}
				h.f.setSessions(sess.MachineID, sess)
				h.sweepInboxAgents(ctx, cfg, time.Now())
			}
			h.deliverPending(ctx)
			h.startInboxAgents(ctx, cfg)
			row := inboxAgentStoppedSnapshot(t, h, it)
			if row.Handling.State != HandlingLooking {
				t.Fatalf("retry did not resume handling: %+v", row.Handling)
			}
			if h.f.startCount() != agentStarts {
				t.Fatal("retry started another sub-session")
			}
			if scenario == "agent missing" {
				if inboxAgentStoppedCount(&row) != 0 || len(h.f.sentToAgents()) != 1 {
					t.Fatalf("missing Agent did not wake processing once: %v", h.f.sentToAgents())
				}
				return
			}
			if inboxAgentStoppedCount(&row) != 1 {
				t.Fatalf("retry recorded the Agent stop %d times", inboxAgentStoppedCount(&row))
			}
			if scenario == "processing conversation absent" {
				if prompt, _ := h.f.lastSend(t)["text"].(string); inboxProcessingStarts(h) != starts+1 || !strings.Contains(prompt, sess.LastText) {
					t.Fatalf("fresh processing did not receive the linked Agent's stop: %s", prompt)
				}
			} else if sent := h.f.sentToAgents(); len(sent) != 1 || !strings.Contains(sent[0], sess.LastText) || inboxProcessingStarts(h) != starts {
				t.Fatalf("processing did not receive the linked Agent's stop once: %v", sent)
			}
		})
	}
}

func TestInboxRetryRefusesIneligibleItemsAndRollsBackFailedSave(t *testing.T) {
	h, _, it := handledHub(t)
	h.inbox.handing.Lock()
	t.Cleanup(h.inbox.handing.Unlock)
	if code, out := retryInboxCall(t, h, it.ID); code != http.StatusConflict || out["code"] != "inbox_retry_stale" {
		t.Fatalf("running item: %d %v", code, out)
	}
	if code, out := retryInboxCall(t, h, "missing"); code != http.StatusNotFound {
		t.Fatalf("unknown item: %d %v", code, out)
	}
	failInboxForRetry(h, it)
	if code, out := retryInboxCall(t, h, it.ID, "answer"); code != http.StatusForbidden {
		t.Fatalf("answer-only device: %d %v", code, out)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	if code, out := retryInboxCall(t, h, it.ID); code != http.StatusConflict || out["code"] != "inbox_retry_disabled" {
		t.Fatalf("disabled AI twin: %d %v", code, out)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	h.st.imu.Lock()
	h.st.down = errors.New("store unavailable")
	h.st.imu.Unlock()
	if code, out := retryInboxCall(t, h, it.ID); code != http.StatusServiceUnavailable {
		t.Fatalf("failed save: %d %v", code, out)
	}
	h.deliverPending(context.Background())
	if row := inboxAgentStoppedSnapshot(t, h, it); row.Handling.State != HandlingFailed || len(row.Agent.Pending) != 0 || len(h.f.sentToAgents()) != 0 {
		t.Fatalf("failed write left retry work behind: %+v, %+v", row.Handling, row.Agent)
	}
	h.st.imu.Lock()
	h.st.down = nil
	h.st.imu.Unlock()
	if code, out := retryInboxCall(t, h, it.ID); code != http.StatusOK {
		t.Fatalf("retry after store recovered: %d %v", code, out)
	}
}

func TestInboxInterruptedTurnRetriesSameSession(t *testing.T) {
	hub, _, item := handledHub(t)
	ctx := t.Context()
	cfg := InboxAgentConfig{Enabled: true, TimeoutMinutes: 10}
	hub.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle,
		TurnError: "the Antigravity CLI signed in again", TurnErrorKind: proto.TurnErrorStopped})
	for attempt, delay := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		now := time.Now().UTC()
		started := now.Add(-2 * time.Minute)
		hub.inbox.mu.Lock()
		item.Agent.StartedAt = &started
		hub.inbox.mu.Unlock()
		hub.sweepInboxAgents(ctx, cfg, now)
		agent := item.Agent
		if agent.TurnRetries != attempt+1 || !agent.Wake || agent.SessionID != "s1" || item.Handling.State != HandlingLooking ||
			len(agent.Pending) != 1 || agent.Pending[0].Name != prompts.NoteContinue {
			t.Fatalf("attempt %d: %+v", attempt+1, agent)
		}
		if listed := item.listed().Agent; listed.TurnRetries != 0 || !listed.TurnRetryAfter.IsZero() {
			t.Fatal("internal retry state leaked into the inbox list")
		}
		if delay > 0 {
			if !agent.TurnRetryAfter.Equal(now.Add(delay)) {
				t.Fatalf("attempt %d backoff = %v", attempt+1, agent.TurnRetryAfter.Sub(now))
			}
			hub.deliverNotes(ctx, item)
			if !agent.Wake || len(agent.Pending) != 1 {
				t.Fatal("delivered before backoff elapsed")
			}
			hub.inbox.mu.Lock()
			agent.TurnRetryAfter = now.Add(-time.Second)
			hub.inbox.mu.Unlock()
		}
		hub.deliverNotes(ctx, item)
		if agent.Wake || len(agent.Pending) != 0 || agent.TurnRetries != attempt+1 {
			t.Fatalf("delivery lost retry accounting: %+v", agent)
		}
	}
	hub.sweepInboxAgents(ctx, cfg, time.Now().Add(2*time.Minute))
	if item.Handling.State != HandlingFailed || item.Agent.TurnRetries != 0 || item.Agent.Wake ||
		len(item.Agent.Pending) != 0 || inboxProcessingStarts(hub) != 0 {
		t.Fatalf("exhausted turn: %+v, %+v", item.Handling, item.Agent)
	}
}

func TestInboxInterruptedTurnPreservesWaitingAndFreshInput(t *testing.T) {
	hub, item, now := followCheckHub(t, 1)
	ctx := t.Context()
	cfg := InboxAgentConfig{Enabled: true, TimeoutMinutes: 10}
	started := now.Add(-2 * time.Minute)
	hub.inbox.mu.Lock()
	item.Agent.StartedAt, item.Agent.Back = &started, HandlingWaiting
	hub.inbox.setHandling(item, HandlingLooking, "", now)
	hub.inbox.mu.Unlock()
	session := proto.Session{SessionID: "s1", Status: proto.StatusIdle, TurnErrorKind: proto.TurnErrorNoOutput, PendingInteractions: 1}
	hub.f.setSessions("server", session)
	hub.sweepInboxAgents(ctx, cfg, now)
	if item.Agent.Wake || item.Handling.State != HandlingLooking {
		t.Fatal("retried or settled a pending interaction")
	}
	session.PendingInteractions = 0
	hub.f.setSessions("server", session)
	hub.sweepInboxAgents(ctx, cfg, now)
	hub.sweepInboxAgents(ctx, cfg, now.Add(2*time.Minute))
	if item.Agent.Back != HandlingWaiting || len(item.Agent.Pending) != 1 || item.Agent.TurnRetries != 1 {
		t.Fatalf("lost waiting state or repeated pending wake: %+v", item.Agent)
	}
	hub.inbox.mu.Lock()
	hub.inbox.tell(item, inboxNote{Name: prompts.NoteInstructed, Text: "New instructions"}, true, now)
	hub.inbox.mu.Unlock()
	if item.Agent.TurnRetries != 0 || len(item.Agent.Pending) != 1 || item.Agent.Pending[0].Name != prompts.NoteInstructed {
		t.Fatalf("fresh instruction did not replace continuation: %+v", item.Agent)
	}
	hub.deliverNotes(ctx, item)
	session.TurnErrorKind = proto.TurnErrorUser
	hub.f.setSessions("server", session)
	hub.sweepInboxAgents(ctx, cfg, now.Add(2*time.Minute))
	if item.Handling.State != HandlingWaiting || item.Agent.Wake || item.Follow.Checks != 1 {
		t.Fatalf("permanent failure lost the existing wait: %+v", item.Handling)
	}
}

func TestInboxTurnRetryWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := &Service{}
		book := &service.inbox
		book.handing.Lock()
		defer book.handing.Unlock()
		now := time.Now()
		agent := &InboxAgent{SessionID: "processing", TurnRetries: 1}
		item := &InboxItem{ID: "item", Agent: agent}
		book.items = map[string]*InboxItem{item.ID: item}
		if !book.retryInterruptedTurn(item, now) {
			t.Fatal("second retry refused")
		}
		service.syncInboxDeliveryWake(now)
		time.Sleep(4 * time.Second)
		if book.handAgain.Load() {
			t.Fatal("retry woke early")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !book.handAgain.Swap(false) {
			t.Fatal("retry did not request a pass")
		}
		agent.TurnRetryAfter = time.Now().Add(10 * time.Second)
		service.syncInboxDeliveryWake(time.Now())
		book.mu.Lock()
		book.stopDeliveryWake()
		book.mu.Unlock()
		time.Sleep(11 * time.Second)
		if book.handAgain.Load() {
			t.Fatal("cancelled timer requested a pass")
		}
	})
}

func TestInboxLookingReason(t *testing.T) {
	resetsAt := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		sess proto.Session
		want string
	}{
		{"empty error idle", proto.Session{Status: proto.StatusIdle}, inboxNoDraft},
		{"ordinary reply without suggestion", proto.Session{Status: proto.StatusIdle, LastText: "Checked the logs; nothing urgent."}, inboxNoDraft},

		{"sign_in_changed stopped kind", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "the Antigravity CLI signed in again",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnInterrupted},
		{"sign_in_changed case-insensitive trimmed", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "  The Antigravity CLI Signed In Again  ",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnInterrupted},
		{"sign_in_changed empty kind", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "the Antigravity CLI signed in again",
		}, inboxTurnInterrupted},
		{"agy acp exited 0 stopped", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "agy acp exited (0)",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnInterrupted},
		{"agy acp exited SIGTERM stopped", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "agy acp exited (SIGTERM)",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnInterrupted},
		{"agy acp exited SIGKILL trimmed", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "  agy acp exited (SIGKILL)  ",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnInterrupted},
		{"agy acp exited 0 empty kind", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "agy acp exited (0)",
		}, inboxTurnInterrupted},

		{"agy acp exited 1 stopped", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "agy acp exited (1)",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnFailed},
		{"agy acp exited 1 empty kind", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "agy acp exited (1)",
		}, inboxTurnFailed},
		{"explicit user stop empty text", proto.Session{
			Status:        proto.StatusIdle,
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnFailed},
		{"explicit user stop with message", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Stopped by user",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnFailed},
		{"user interrupted with stopped kind", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Interrupted by user",
			TurnErrorKind: proto.TurnErrorStopped,
		}, inboxTurnFailed},

		{"runtime_step_desync transient", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "agent executor error: expected pending tool step at index 2, got status CORTEX_STEP_STATUS_CANCELED",
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: proto.TurnErrorRuntimeStepDesync,
		}, inboxTurnInterrupted},
		{"runtime_step_desync user kind vetoed", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "agent executor error: expected pending tool step at index 2, got status CORTEX_STEP_STATUS_CANCELED",
			TurnErrorKind: proto.TurnErrorUser,
			TurnErrorCode: proto.TurnErrorRuntimeStepDesync,
		}, inboxTurnFailed},
		{"runtime_step_desync missing executor prefix vetoed", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "expected pending tool step at index 2, got status CORTEX_STEP_STATUS_CANCELED",
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: proto.TurnErrorRuntimeStepDesync,
		}, inboxTurnFailed},
		{"runtime_step_desync unrelated text vetoed", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "HTTP 503: Service Unavailable",
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: proto.TurnErrorRuntimeStepDesync,
		}, inboxTurnFailed},

		{"upstream_invalid_argument", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Request contains an invalid argument.",
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: "upstream_invalid_argument",
		}, inboxTurnFailed},

		{"no_output empty text", proto.Session{
			Status:        proto.StatusIdle,
			TurnErrorKind: proto.TurnErrorNoOutput,
		}, inboxTurnInterrupted},
		{"no_output with hub sentence", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Turn ended without output",
			TurnErrorKind: proto.TurnErrorNoOutput,
		}, inboxTurnInterrupted},

		{"transient 503 capacity", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "HTTP 503: No capacity available for model",
			TurnErrorKind: proto.TurnErrorTransient,
			TurnErrorCode: "capacity_unavailable",
		}, inboxTurnInterrupted},
		{"transient overloaded text without kind", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "API Error: 503 Service Unavailable",
		}, inboxTurnInterrupted},
		{"transient code rate_limited", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "429 Too Many Requests",
			TurnErrorCode: proto.TurnErrorRateLimited,
		}, inboxTurnInterrupted},
		{"transient code upstream_unavailable", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "no eligible upstream",
			TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
		}, inboxTurnInterrupted},
		{"model_route with gateway 502 retries", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "502 Bad Gateway",
			TurnErrorCode: proto.TurnErrorModelRoute,
		}, inboxTurnInterrupted},

		{"cutoff LastText transient 503", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "API Error: 503 Service Unavailable",
		}, inboxTurnInterrupted},
		{"cutoff LastText invalid api key", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "Invalid API key · Fix external API key",
		}, inboxTurnFailed},
		{"cutoff LastText prompt too long", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "Prompt is too long",
		}, inboxTurnFailed},
		{"cutoff LastText subscription usage limit", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "You've hit your session limit · resets 4:20pm (UTC)",
		}, inboxTurnFailed},
		{"cutoff LastText quota 429", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "RESOURCE_EXHAUSTED (code 429): Individual quota reached",
		}, inboxTurnFailed},
		{"cutoff LastText sealed compaction", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "This conversation was compacted natively by the runtime, and that compaction is sealed to that account.",
		}, inboxTurnFailed},
		{"cutoff LastText safety refusal 500", proto.Session{
			Status:   proto.StatusIdle,
			LastText: "API Error: 500 safety classifier refused",
		}, inboxTurnFailed},

		{"safety refusal 500 classifier transient", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "API Error: 500 safety classifier refused",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"safety refusal 503 content_filter transient", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "HTTP 503: content_filter blocked response",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"safety refusal claude code cant help", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Claude Code can't help with this. Start a new session to continue.",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"turn_error_resumes vetoes retry", proto.Session{
			Status:           proto.StatusIdle,
			TurnError:        "HTTP 503: No capacity available for model",
			TurnErrorKind:    proto.TurnErrorTransient,
			TurnErrorResumes: true,
		}, inboxTurnFailed},
		{"turn_error_resets_at vetoes retry", proto.Session{
			Status:            proto.StatusIdle,
			TurnError:         "429 Too Many Requests",
			TurnErrorKind:     proto.TurnErrorTransient,
			TurnErrorCode:     proto.TurnErrorRateLimited,
			TurnErrorResetsAt: &resetsAt,
		}, inboxTurnFailed},

		{"user kind vetoes transient wording", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "503 Service Unavailable",
			TurnErrorKind: proto.TurnErrorUser,
		}, inboxTurnFailed},
		{"usage_limit kind vetoes 429", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "429 Too Many Requests",
			TurnErrorKind: proto.TurnErrorUsageLimit,
		}, inboxTurnFailed},
		{"unrecoverable kind", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "503 Service Unavailable",
			TurnErrorKind: proto.TurnErrorUnrecoverable,
		}, inboxTurnFailed},
		{"unrecoverable sealed compaction text", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "conversation was compacted natively and compaction is sealed to that account",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"not_logged_in code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "please sign in",
			TurnErrorCode: proto.TurnErrorNotLoggedIn,
		}, inboxTurnFailed},
		{"auth_failed code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "token rejected",
			TurnErrorCode: proto.TurnErrorAuthFailed,
		}, inboxTurnFailed},
		{"model_fallback_unavailable code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "fallback model unavailable",
			TurnErrorCode: proto.TurnErrorModelFallbackUnavailable,
		}, inboxTurnFailed},
		{"model_route without upstream failure", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "unknown model",
			TurnErrorCode: proto.TurnErrorModelRoute,
		}, inboxTurnFailed},
		{"images_too_large code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "images exceed limit",
			TurnErrorCode: proto.TurnErrorImagesTooLarge,
		}, inboxTurnFailed},
		{"context_too_long code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "context overflow",
			TurnErrorCode: proto.TurnErrorContextTooLong,
		}, inboxTurnFailed},
		{"tool_search_unsupported code", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "tool search unsupported",
			TurnErrorCode: proto.TurnErrorToolSearchUnsupported,
		}, inboxTurnFailed},
		{"compaction_sealed code", proto.Session{
			Status:        proto.StatusIdle,
			TurnErrorCode: proto.TurnErrorCompactionSealed,
		}, inboxTurnFailed},
		{"image limit text", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Request too large for endpoint",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"context too long text", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "prompt length 250000 exceeds max length 200000",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"tool search refused text", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "API Error: 400 ToolSearch is not supported on this endpoint",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"permanent text overrides transient kind", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "Verification Required",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"local network failure vetoes transient kind", proto.Session{
			Status:        proto.StatusIdle,
			TurnError:     "dial tcp: lookup api.example.com: no such host",
			TurnErrorKind: proto.TurnErrorTransient,
		}, inboxTurnFailed},
		{"local connection refused vetoes retry", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "dial tcp 127.0.0.1:8080: connection refused",
		}, inboxTurnFailed},

		{"unknown error text fail-closed", proto.Session{
			Status:    proto.StatusIdle,
			TurnError: "unexpected runtime state error",
		}, inboxTurnFailed},
		{"unknown kind fail-closed", proto.Session{
			Status:        proto.StatusIdle,
			TurnErrorKind: "mystery_error_kind",
		}, inboxTurnFailed},
	}

	for _, tc := range cases {
		if got := inboxLookingReason(tc.sess); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
