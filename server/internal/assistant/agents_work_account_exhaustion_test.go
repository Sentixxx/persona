package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func autoContinueTextForTest(text string) string {
	return prompts.MessageSourceText(text, &proto.MessageSource{Kind: "auto-continue"})
}

func requireAutoContinueSource(t *testing.T, params map[string]any) {
	t.Helper()
	source, _ := params["message_source"].(map[string]any)
	if source["kind"] != "auto-continue" {
		t.Fatalf("message_source = %v, want kind auto-continue", params["message_source"])
	}
}

func assertNotAutoContinued(t *testing.T, service *Service, hub *fakeHub, session proto.Session) {
	t.Helper()
	hub.setSessions("box", session)
	triage(t, service, session.SessionID)
	if entry, ok := service.workEntry([2]string{"box", session.SessionID}); ok && (entry.WakeAt != nil || entry.Work.WakeAt != nil) {
		t.Fatalf("scheduled an automatic continuation: %+v", entry)
	}
	service.workTick(context.Background(), time.Now().Add(time.Hour))
	if got := hub.sentToAgents(); len(got) != 0 {
		t.Fatalf("automatically continued: %v", got)
	}
}

func TestAccountExhaustionDoesNotAutoContinueByDefault(t *testing.T) {
	for _, errText := range []string{
		"API Error: 503 no other eligible account",
		"API Error: 503 no eligible upstream account",
		"API Error: 503 the upstream request failed and no other eligible upstream account",
		"API Error: 503 upstream attempt budget is exhausted",
		"API Error: 503 no eligible upstream",
	} {
		t.Run(errText, func(t *testing.T) {
			s, f := transientService(t)
			assertNotAutoContinued(t, s, f, apiErrorTurn("s1", errText))
		})
	}
}

func TestAccountExhaustionRetryBudgetIsOptInAndBounded(t *testing.T) {
	s, f := transientService(t)
	f.hello.Agents.Triage.AccountExhaustionMaxRetries = 2
	const errText = "API Error: 503 no eligible upstream account"
	f.setSessions("box", apiErrorTurn("s1", errText))
	triage(t, s, "s1")

	for continuation := 1; continuation <= 2; continuation++ {
		e := entryOf(t, s, "s1")
		if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
			t.Fatalf("opt-in continuation %d was not scheduled: %+v", continuation, e)
		}
		s.workTick(context.Background(), *e.WakeAt)
		if got := f.sentToAgents(); len(got) != continuation {
			t.Fatalf("after opt-in continuation %d: sent %v", continuation, got)
		}
		failAgain(t, s, f, continuation, errText)
	}

	if e := entryOf(t, s, "s1"); e.WakeAt != nil || e.Work.WakeAt != nil {
		t.Fatalf("account exhaustion exceeded its configured budget: %+v", e)
	}
	s.workTick(context.Background(), time.Now().Add(time.Hour))
	if got := f.sentToAgents(); len(got) != 2 {
		t.Fatalf("bounded opt-in policy sent another continuation: %v", got)
	}
}

func TestAccountExhaustionRetryBudgetCanBeDisabledWhilePending(t *testing.T) {
	s, f := transientService(t)
	f.hello.Agents.Triage.AccountExhaustionMaxRetries = 1
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 no other eligible account"))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	if e.WakeAt == nil {
		t.Fatalf("opt-in continuation was not scheduled: %+v", e)
	}

	f.hello.Agents.Triage.AccountExhaustionMaxRetries = 0
	s.workTick(context.Background(), *e.WakeAt)
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("disabled account-exhaustion policy still sent: %v", got)
	}
	if current := entryOf(t, s, "s1"); current.WakeAt != nil || current.Work.WakeAt != nil {
		t.Fatalf("disabled account-exhaustion policy kept its wake: %+v", current)
	}
}

func TestAccountExhaustionCancelsAlreadyQueuedContinuation(t *testing.T) {
	for _, cause := range []string{
		"API Error: 503 no eligible upstream account",
		"API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)",
		"stream disconnected before completion: custom provider connection failed: DNS 解析失败",
	} {
		t.Run(cause, func(t *testing.T) {
			service, hub := modelRetryService(t)
			session := apiErrorTurn("s1", "API Error: 503 Service Unavailable")
			hub.setSessions("box", session)
			triage(t, service, "s1")
			entry := entryOf(t, service, "s1")
			if entry.WakeAt == nil || entry.Work.On != proto.WaitTransient {
				t.Fatalf("ordinary transient control was not scheduled: %+v", entry)
			}
			session.TurnError, session.LastText = cause, cause
			hub.setSessions("box", session)
			service.workTick(context.Background(), *entry.WakeAt)
			if current := entryOf(t, service, "s1"); len(hub.sentToAgents()) != 0 || current.WakeAt != nil || current.Work.WakeAt != nil {
				t.Fatalf("queued continuation sent %v or kept wake %+v", hub.sentToAgents(), current)
			}
		})
	}
}

// Assistant is the shared classification for the main chat, leader and
// background-supervision conversations, side chats, scheduled-task and health
// chats, and meeting rooms. They all use the same account-exhaustion budget as
// coding Agents: selecting another launcher cannot help when no account is eligible.
func TestAssistantAccountExhaustionDoesNotAutoContinue(t *testing.T) {
	for _, errText := range []string{
		"API Error: 503 no eligible upstream account",
		"API Error: 503 the upstream request failed and no other eligible upstream account",
	} {
		t.Run(errText, func(t *testing.T) {
			s, f := transientService(t)
			c := apiErrorTurn("s1", errText)
			c.Assistant = true
			assertNotAutoContinued(t, s, f, c)
		})
	}
}

func TestLocalNetworkFailureDoesNotAutoContinue(t *testing.T) {
	const longNoHost = `API Error: Post "https://gateway.example.com/v1/projects/example-project/locations/global/publishers/example/models/example-model-long-endpoint-path-beyond-two-hundred-chars:streamGenerateContent?alt=sse": dial tcp: lookup gateway.example.com: no such host`
	for _, tc := range []struct {
		assistant     bool
		kind, errText string
	}{
		{false, "", "API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)"},
		{false, "", "dial tcp 203.0.113.1:443: connect: no route to host"},
		{false, "", longNoHost},
		{false, proto.TurnErrorTransient, "stream disconnected before completion: custom provider connection failed: DNS 解析失败"},
		{true, "", "API Error: Can't reach the API server — check your internet or DNS (ENOTFOUND)"},
		{true, "", `Post "https://api.example.com": proxyconnect tcp: dial tcp 127.0.0.1:7890: i/o timeout`},
	} {
		t.Run(tc.errText, func(t *testing.T) {
			service, hub := modelRetryService(t)
			service.work.switches = &TriageSwitches{Enabled: true, AutoContinue: true, Wake: true, Decide: true}
			session := apiErrorTurn("s1", tc.errText)
			session.Assistant, session.TurnErrorKind = tc.assistant, tc.kind
			assertNotAutoContinued(t, service, hub, session)
			entry, ctx := entryOf(t, service, "s1"), context.Background()
			if entry.Work.On != proto.WaitTransient || len(entry.Work.Questions) != 0 || service.transientRetryTurn(ctx, session) {
				t.Fatalf("local network failure opened a card or mirrored a retry: %+v", entry)
			}
			if stopped, backup := service.stopTransientRetry(ctx, "box", session, &entry, service.triageCfg(ctx)); !stopped || backup {
				t.Fatalf("stopTransientRetry = (%v, %v), want (true, false)", stopped, backup)
			}
		})
	}
}

func TestAutomaticContinuationHasSourceMarker(t *testing.T) {
	s, f := transientService(t)
	f.setSessions("box", apiErrorTurn("s1", "API Error: 503 Service Unavailable"))
	triage(t, s, "s1")
	e := entryOf(t, s, "s1")
	s.workTick(context.Background(), *e.WakeAt)

	got := f.sentToAgents()
	want := "s1: " + autoContinueTextForTest(continueText)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("automatic continuation lacks structured provenance: sent %v, want %q", got, want)
	}
	f.mu.Lock()
	params := f.agentSent[0]
	f.mu.Unlock()
	requireAutoContinueSource(t, params)
}

func TestOrdinaryTransientErrorsStillAutoContinue(t *testing.T) {
	for _, errText := range []string{
		"API Error: 503 Service Unavailable",
		"API Error: 502 Bad Gateway: upstream connect error: connection refused",
		"API Error: 529 overloaded",
		"API Error: Connection lost mid-response",
		"API Error: 429 Too Many Requests",
		"API Error: Can't reach the API server — check your internet or DNS (EAI_AGAIN)",
	} {
		t.Run(errText, func(t *testing.T) {
			s, f := transientService(t)
			f.setSessions("box", apiErrorTurn("s1", errText))
			triage(t, s, "s1")
			e := entryOf(t, s, "s1")
			if e.WakeAt == nil || e.Work.On != proto.WaitTransient {
				t.Fatalf("ordinary transient error was not scheduled: %+v", e)
			}
			s.workTick(context.Background(), *e.WakeAt)
			if got := f.sentToAgents(); len(got) != 1 || got[0] != "s1: "+autoContinueTextForTest(continueText) {
				t.Fatalf("ordinary transient error did not continue exactly once: %v", got)
			}
		})
	}
}
