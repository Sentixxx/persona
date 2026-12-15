package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func hasRelayFrom(s *Service, to, from, needle string) bool {
	for _, m := range append(laterFor(s, to), queuedRelays(s, to)...) {
		if m.From == from && (needle == "" || strings.Contains(m.Text, needle)) {
			return true
		}
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.route != nil && !p.route.standaloneUntil.IsZero() && p.route.at() == to && (needle == "" || strings.Contains("interaction_id="+p.ix.ID, needle)) && s.inputCardSource(p.ix, false) == from {
			return true
		}
	}
	return false
}

// Source 1 (agent_permission): non-six-class tool permissions from an unsupervised agent go to the main
// conversation instead of pushing to the owner, while six-class permissions (secret/form, outward/delete
// approval) still push to the owner. The main conversation's own ordinary permission goes to an independent
// background reviewer when configured (TestSupervisingConversationsRouteTheirOwnInternalCards).
func TestAgentPermissionNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	e.f.mu.Lock()
	e.f.known["bg1"] = true
	e.f.mu.Unlock()
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)
	now := time.Now().UTC()

	// Unsupervised agent permission -> main conversation (conv1), no owner push.
	unsupervised := proto.Interaction{
		ID: "ix_perm_unsupervised", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	uDone := e.raise(unsupervised)
	e.noticeWith("conv1", "interaction_id="+unsupervised.ID)
	if !e.lastShown(unsupervised.ID).Delegating {
		t.Fatal("unsupervised permission was not marked delegating")
	}

	// Main conversation's own internal tool permission actively wakes the independent reviewer.
	mainOwn := proto.Interaction{
		ID: "ix_perm_main_own", MachineID: "server", SessionID: "conv1",
		Kind: proto.IxPermission, ToolName: "Read", Summary: "/tmp/report.md",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	mDone := e.raise(mainOwn)
	waitFor(t, "main permission routed to independent reviewer", func() bool { return hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+mainOwn.ID) })

	// Six-class permission (delete/outward action) -> still pushed to the owner.
	outward := proto.Interaction{
		ID: "ix_perm_outward", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete user records permanently",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	oDone := e.raise(outward)
	waitFor(t, "six-class permission pushed to owner", func() bool { return e.pushesOf(outward.ID) == 1 })

	// Six-class secret/form permission -> still pushed to the owner.
	secretIx := proto.Interaction{
		ID: "ix_perm_secret", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "enter password", Secret: true,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	sDone := e.raise(secretIx)
	waitFor(t, "secret permission pushed to owner", func() bool { return e.pushesOf(secretIx.ID) == 1 })

	e.settle()
	if n := e.pushesOf(unsupervised.ID); n != 0 {
		t.Fatalf("unsupervised non-owner permission pushed %d times", n)
	}
	if !hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+mainOwn.ID) {
		t.Fatal("main own permission was not handed to the background supervisor")
	}
	if !e.lastShown(mainOwn.ID).Delegating {
		t.Fatal("main own permission is not shown as held by a supervisor")
	}
	// The six-class outward permission and the main conversation's own one count under agent_permission; the
	// unsupervised agent's does not (handed to main), and the secret is agent_secret_form.
	waitFor(t, "agent_permission ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardAgentPermission].N == 1
	})

	allow := true
	for _, pair := range []struct {
		id string
		ch <-chan proto.Resolution
	}{
		{unsupervised.ID, uDone}, {mainOwn.ID, mDone}, {outward.ID, oDone}, {secretIx.ID, sDone},
	} {
		if err := e.s.resolve(pair.id, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, pair.ch)
	}
}

// busyMain lists the main conversation as working, then waits until the session lists handed in so far have been taken
// in. Each list's SessionsChanged runs later on the fleet's queue with the list it came with, so newRouteEnv's idle
// one could otherwise drain conv1's queue after a card was put in it, delivering the card the test means to hold.
func busyMain(t *testing.T, e *routeEnv) {
	t.Helper()
	e.supervisorState(proto.StatusWorking, proto.StatusIdle)
	waitFleetOrder(t, e.s)
}

func TestStandalonePermissionWaitsForBusyMain(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	busyMain(t, e)
	ix := askPermission("ix_standalone_busy", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	worker := proto.Session{SessionID: ix.SessionID, MachineID: ix.MachineID, Cwd: "/code/work", Status: proto.StatusBlocked}
	e.sessions(ix.MachineID, worker)
	e.f.setSessions(ix.MachineID, worker)

	done := e.raise(ix)
	waitFor(t, "permission queued for the busy main conversation", func() bool {
		return len(queuedRelays(e.s, "conv1")) == 1
	})
	if q := queuedRelays(e.s, "conv1"); !q[0].Internal {
		t.Fatal("the routed permission relay is not marked internal")
	}
	if n := len(e.f.noticesTo("conv1")); n != 0 {
		t.Fatalf("busy conversation received %d messages", n)
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID,
		"allow": false, "reason": "The agent can proceed without this tool"}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", args); err == nil {
		t.Fatal("an unrelated leader could answer the permission")
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err != nil {
		t.Fatalf("main conversation could not answer its permission: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("agent received %+v, want denial by the assistant", got)
	}
	waitFor(t, "permission relay removed after delivery", func() bool { return len(queuedRelays(e.s, "conv1")) == 0 })
	e.s.askTick(ix.ExpiresAt)
	e.s.drainHeldRelays(context.Background(), ix.ExpiresAt)
	if n := len(e.f.noticesTo("conv1")); n != 1 {
		t.Fatalf("main conversation received %d messages, want one", n)
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("answered permission pushed %d times", n)
	}
}

func TestStandalonePermissionReturnsToAppWhenMainIsUnavailable(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.sessions("server")
	e.f.setSessions("server")
	ix := askPermission("ix_standalone_unavailable", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	done := e.raise(ix)
	waitFor(t, "permission queued for the unavailable main conversation", func() bool {
		return len(queuedRelays(e.s, "conv1")) == 1
	})
	at := ix.CreatedAt.Add(45 * time.Minute)
	e.s.askTick(at)
	if e.lastShown(ix.ID).Delegating {
		t.Fatal("unhandled permission is still held by the unavailable conversation")
	}
	if _, ok := e.s.routedTo(ix.ID, "conv1", true); ok {
		t.Fatal("main conversation can still answer after the app took over")
	}
	e.s.drainHeldRelays(context.Background(), at)
	if q := queuedRelays(e.s, "conv1"); len(q) != 0 {
		t.Fatalf("unavailable conversation still has %d queued messages", len(q))
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	allow := false
	if err := e.s.resolveApproved(context.Background(), ix.ID, proto.Resolution{Allow: &allow}, nil); err != nil {
		t.Fatalf("the app could not answer the card: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || *got.Allow {
		t.Fatalf("agent received %+v, want denial from the app", got)
	}
	if n := len(e.f.noticesTo("conv1")); n != 0 {
		t.Fatalf("recovered conversation received %d stale messages", n)
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("permission fallback pushed %d times", n)
	}
}

func TestStandalonePermissionResolvedWhileQueued(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	busyMain(t, e)
	ix := askPermission("ix_standalone_resolved", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	done := e.raise(ix)
	waitFor(t, "permission queued before resolution", func() bool { return len(queuedRelays(e.s, "conv1")) == 1 })
	if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	waitFor(t, "resolved permission removed from the queue", func() bool { return len(queuedRelays(e.s, "conv1")) == 0 })
	if n := len(e.f.noticesTo("conv1")); n != 0 {
		t.Fatalf("main conversation received %d messages about a resolved permission", n)
	}
}

func TestStandalonePermissionGoesStraightToApp(t *testing.T) {
	for _, private := range []bool{false, true} {
		name := "short-lived"
		if private {
			name = "private"
		}
		t.Run(name, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askPermission("ix_standalone_app", "standalone-agent")
			ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
			ix.Private = private
			if !private {
				ix.ExpiresAt = ix.CreatedAt.Add(superviseTick)
			}
			done := e.raise(ix)
			waitFor(t, "permission shown in its agent's chat", func() bool {
				_, shown := e.shown(ix.ID)
				return shown
			})
			if got := e.lastShown(ix.ID); got.Delegating || got.Private != private {
				t.Fatalf("app received Delegating=%t Private=%t", got.Delegating, got.Private)
			}
			if _, ok := e.s.routedTo(ix.ID, "conv1", true); ok {
				t.Fatal("main conversation can answer a card sent directly to the app")
			}
			if n := e.pushesOf(ix.ID); n != 0 {
				t.Fatalf("card pushed %d times", n)
			}
			if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

// A connector-gate outward-write permission card pushes to the owner with approval behavior unchanged
// and is recorded in the card ledger as category 3 (outbound_write) rather than category 0 (agent_permission).
// Non-permission cards ignore any spoofed OutwardWrite flag.
func TestConnectorGateOutwardWritePushesToOwnerAndCountsAsCategory3(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	raiseNode := func(ix proto.Interaction) <-chan proto.Resolution {
		out := make(chan proto.Resolution, 1)
		go func() {
			res, _ := e.s.nodeInteraction(context.Background(), ix)
			out <- res
		}()
		e.waitPendingID(ix.ID)
		return out
	}

	mainOutward := proto.Interaction{
		ID: "ix_gate_main", MachineID: "server", SessionID: "conv1", SessionTitle: "Main",
		Kind: proto.IxPermission, ToolName: "Feishu", Summary: "Send chat message",
		OutwardWrite: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1},
	}
	mainDone := raiseNode(mainOutward)
	waitFor(t, "main connector gate outward write pushed", func() bool { return e.pushesOf(mainOutward.ID) == 1 })

	agentOutward := proto.Interaction{
		ID: "ix_gate_agent", MachineID: "mac", SessionID: "standalone-agent", SessionTitle: "Task Chat",
		Kind: proto.IxPermission, ToolName: "Feishu", Summary: "Update group settings",
		OutwardWrite: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	agentDone := raiseNode(agentOutward)
	waitFor(t, "agent connector gate outward write pushed", func() bool { return e.pushesOf(agentOutward.ID) == 1 })

	spoofedQuestion := askQuestion("ix_spoofed_q", "standalone-q")
	spoofedQuestion.OutwardWrite = true
	spoofedQuestion.GatedCommand = mainOutward.GatedCommand
	qDone := raiseNode(spoofedQuestion)
	waitFor(t, "non-permission card still routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+spoofedQuestion.ID)
	})

	e.settle()
	if n := e.pushesOf(spoofedQuestion.ID); n != 0 {
		t.Fatalf("spoofed question pushed %d times", n)
	}
	if got := e.lastShown(spoofedQuestion.ID); got.OutwardWrite || got.GatedCommand != nil {
		t.Fatalf("nodeInteraction did not strip permission metadata on question card: %+v", got)
	}
	if got := e.lastShown(mainOutward.ID).GatedCommand; got == nil || got.Risk != proto.GatedCommandWrite || got.LineCount != 1 {
		t.Fatalf("nodeInteraction did not preserve gated command facts on permission card: %+v", got)
	}
	if hasRelayFrom(e.s, "conv1", cardOutboundWrite, "interaction_id="+agentOutward.ID) {
		t.Fatal("connector gate outward write was diverted from owner")
	}

	waitFor(t, "outbound_write ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardOutboundWrite].N == 2
	})
	today := cardsToday(t, e.s)
	if c := today[cardOutboundWrite]; c.Category != cardCatOutward || c.N != 2 {
		t.Fatalf("outbound_write ledger = %+v, want category %d count 2", c, cardCatOutward)
	}
	if c := today[cardAgentPermission]; c.N != 0 {
		t.Fatalf("agent_permission ledger = %+v, want 0", c)
	}
	report := cardLedgerReport(time.Now().In(e.s.location(context.Background())).Format(time.DateOnly),
		e.s.cardsOn(context.Background(), time.Now().In(e.s.location(context.Background())).Format(time.DateOnly)))
	if !strings.Contains(report, "3 outward as the owner: 2 — outbound_write×2\n") || !strings.Contains(report, "None of the six (each one a bug): 0.") {
		t.Fatalf("unexpected ledger report:\n%s", report)
	}

	allow := true
	if err := e.s.resolve(mainOutward.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, mainDone)
	if err := e.s.resolve(agentOutward.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, agentDone)
	if err := e.s.resolve(spoofedQuestion.ID, proto.Resolution{Answers: map[string]string{spoofedQuestion.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, qDone)
}

// Antigravity's ACP permission title and Skill instruction arguments are local data, not evidence
// of an outward action. Their sanitized production shapes take the non-owner route without a push
// or an agent_permission ledger entry; form/secret/owner-proposal precedence is pinned in TestUserApproval.
func TestLocalNonActionPermissionsUseNonOwnerRoute(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"antigravity draft mentioning deletion", proto.Interaction{
			ID: "ix_local_agy_delete", MachineID: "mac", SessionID: "agy-local-draft", Kind: proto.IxPermission,
			ToolName: "File /work/draft.md", ToolInput: []byte(`{"TargetFile":"/work/draft.md","CodeContent":"删除该字段"}`), // i18n-ignore: synthetic Antigravity file payload
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
		{"antigravity draft mentioning a comment", proto.Interaction{
			ID: "ix_local_agy_comment", MachineID: "mac", SessionID: "agy-local-review", Kind: proto.IxPermission,
			ToolName: "File /work/review.md", ToolInput: []byte(`{"Path":"/work/review.md","Content":"Replay the comment"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
		{"Skill instructions with a negated send", proto.Interaction{
			ID: "ix_local_skill", MachineID: "mac", SessionID: "standalone-skill", Kind: proto.IxPermission,
			ToolName: "Skill", ToolInput: []byte(`{"skill":"agent-browser","args":"只读检查、不发送邮件、不改设置"}`), // i18n-ignore: synthetic skill arguments
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			if got := userApproval(tc.ix); got != "" {
				t.Fatalf("local non-action is owner-only: %s", got)
			}
			answered := e.raise(tc.ix)
			e.noticeWith("conv1", "interaction_id="+tc.ix.ID)
			e.settle()
			if n := e.pushesOf(tc.ix.ID); n != 0 {
				t.Fatalf("local non-action pushed to the owner %d times", n)
			}
			if c := cardsToday(t, e.s)[cardAgentPermission]; c.N != 0 {
				t.Fatalf("agent_permission ledger = %+v, want 0", c)
			}
			allow := true
			if err := e.s.resolve(tc.ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, answered)
		})
	}
}

// Ordinary supervisor permissions wake an independent reviewer, including main's
// own permission; the reviewer answers as the assistant and never as the user.
func TestSupervisingConversationsRouteTheirOwnInternalCards(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	e.f.mu.Lock()
	e.f.known["bg1"] = true
	e.f.mu.Unlock()
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)
	for _, source := range []string{"lead1", "conv1", "bg1"} {
		ix := askPermission("ix_own_"+source, source)
		ix.MachineID = "server"
		ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
		done := e.raise(ix)
		to := "conv1"
		if source == "conv1" {
			to = "bg1"
		}
		waitFor(t, "independent reviewer", func() bool {
			return hasRelayFrom(e.s, to, cardAgentPermission, "interaction_id="+ix.ID)
		})
		no := false
		if _, err := runJSON(t, e.s, to, "interaction_answer", map[string]any{"machine": "server", "session_id": source,
			"interaction_id": ix.ID, "allow": no, "reason": "Reviewed the read-only command"}); err != nil {
			t.Fatal(err)
		}
		got := answerOf(t, done)
		if got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("answer = %+v", got)
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatal("internal supervisor permission pushed to owner")
		}
	}
}

// Source 2 (agent_question): non-six-class questions and parsed non-user terminal dialogs from an
// unsupervised agent go to the main conversation without pushing to the owner, while six-class cards
// (elicitation/form, folder trust, delete risk) still push to the owner.
func TestAgentQuestionNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	// Unsupervised ordinary IxQuestion -> main conversation, no push.
	q := askQuestion("ix_q_unsupervised", "standalone-q")
	qDone := e.raise(q)
	waitFor(t, "unsupervised question routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+q.ID)
	})
	for _, msg := range laterFor(e.s, "conv1") {
		if msg.From == cardAgentQuestion && !msg.Internal {
			t.Fatal("the routed question relay is not marked internal")
		}
	}

	// Unsupervised ordinary parsed IxScreen (e.g. default permission mode prompt) -> main conversation, no push.
	scr := proto.Interaction{
		ID: "scr_auto_mode", MachineID: "mac", SessionID: "standalone-scr",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Make auto mode your default permission mode?",
			Rev:      "r1",
			Options: []screen.Option{
				{Key: "1", Label: "Yes, set auto mode", Keys: []string{"enter"}},
				{Key: "2", Label: "No, keep manual mode", Keys: []string{"down", "enter"}},
			},
		},
	}
	scrDone := e.raise(scr)
	waitFor(t, "unsupervised screen routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+scr.ID)
	})

	// Six-class IxScreen (folder trust) -> still pushed to the owner.
	trust := proto.Interaction{
		ID: "scr_trust_folder", MachineID: "mac", SessionID: "standalone-trust",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Quick safety check: Is this a project you trust?",
			Rev:      "r2",
			Options: []screen.Option{
				{Key: "1", Label: "Yes, I trust this folder", Keys: []string{"enter"}},
				{Key: "2", Label: "No, exit", Keys: []string{"down", "enter"}},
			},
		},
	}
	trustDone := e.raise(trust)
	waitFor(t, "folder trust screen pushed to owner", func() bool { return e.pushesOf(trust.ID) == 1 })

	// Six-class IxElicitation -> still pushed to the owner when elicitation clients are reachable.
	e.s.fleet.mu.Lock()
	e.s.fleet.clients.Elicitation = true
	e.s.fleet.mu.Unlock()
	elicit := proto.Interaction{
		ID: "ix_elicit", MachineID: "mac", SessionID: "standalone-elicit",
		Kind: proto.IxElicitation, Summary: "Sign in form",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	elicitDone := e.raise(elicit)
	waitFor(t, "elicitation pushed to owner", func() bool { return e.pushesOf(elicit.ID) == 1 })

	e.settle()
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("unsupervised non-owner question pushed %d times", n)
	}
	if n := e.pushesOf(scr.ID); n != 0 {
		t.Fatalf("unsupervised non-owner screen pushed %d times", n)
	}

	for _, pair := range []struct {
		id  string
		res proto.Resolution
		ch  <-chan proto.Resolution
	}{
		{q.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}, qDone},
		{scr.ID, proto.Resolution{Option: "2"}, scrDone},
		{trust.ID, proto.Resolution{Option: "2"}, trustDone},
		{elicit.ID, proto.Resolution{Action: "decline"}, elicitDone},
	} {
		if err := e.s.resolve(pair.id, pair.res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, pair.ch)
	}
}

// Source 3 (agent_reply): reply reminders go to the task's supervisor (when supervised) or to the
// main conversation (when unsupervised), and never push to the owner.
func TestAgentReplyGoesToSupervisorOrMainNotOwner(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ended := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)

	supervised := proto.Session{
		SessionID: "worker-1", Title: "受督办任务", Cwd: "/code/app",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: ended,
		Asks: "要继续跑全量吗？", AwaitsReply: true,
	}
	unsupervised := proto.Session{
		SessionID: "standalone-reply", Title: "独立对话", Cwd: "/code/other",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: ended,
		Asks: "选方案 A 还是 B？", AwaitsReply: true,
	}
	if err := e.s.remindReply("mac", supervised); err != nil {
		t.Fatal(err)
	}
	if err := e.s.remindReply("mac", unsupervised); err != nil {
		t.Fatal(err)
	}

	if !hasRelayFrom(e.s, "lead1", cardAgentReply, "session_id=worker-1") {
		t.Fatalf("supervised reply reminder did not go to supervisor lead1: %+v", laterFor(e.s, "lead1"))
	}
	if !hasRelayFrom(e.s, "conv1", cardAgentReply, "session_id=standalone-reply") {
		t.Fatalf("unsupervised reply reminder did not go to main conv1: %+v", laterFor(e.s, "conv1"))
	}
	for _, n := range e.f.pushed() {
		if n.Kind == assistantwire.NotifyReply {
			t.Fatalf("agent_reply was still pushed to the owner: %+v", n)
		}
	}
	if c := cardsToday(t, e.s)[cardAgentReply]; c.N != 0 {
		t.Fatalf("agent_reply ledger = %+v, want 0", c)
	}
}

// Source 4 (extension_approval): non-six-class extension approvals (such as internal maintenance tools)
// go to the main conversation without pushing to the owner, while six-class extension approvals
// (outbound writes such as mail_send, or secret/form cards) still push to the owner.
func TestExtensionApprovalNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	// Non-six-class extension approval (like enkeep_rerun) -> main conversation, no owner push.
	extIx := proto.Interaction{
		ID: "ix_ext_rerun", MachineID: "mac", SessionID: "",
		Kind: proto.IxPermission, ToolName: "enkeep_rerun", SessionTitle: "Persona",
		Summary: "Rerun extraction for 2026-10-27", ToolInput: json.RawMessage(`{"from":"2026-10-27"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	extDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.askHub(context.Background(), extIx)
		extDone <- r
	}()
	waitFor(t, "non-owner extension approval routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardExtensionApproval, "interaction_id="+extIx.ID)
	})

	// Six-class outbound extension approval (mail_send, kind 3) -> still pushed to the owner.
	mailIx := proto.Interaction{
		ID: "ix_ext_mail", MachineID: "mac", SessionID: "",
		Kind: proto.IxPermission, ToolName: "mail_send", SessionTitle: "Persona",
		Summary: "Send email to external recipient", ToolInput: json.RawMessage(`{"to":["a@example.com"]}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	mailDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.askHub(context.Background(), mailIx)
		mailDone <- r
	}()
	waitFor(t, "outbound mail_send pushed to owner", func() bool { return e.pushesOf(mailIx.ID) == 1 })

	e.settle()
	if n := e.pushesOf(extIx.ID); n != 0 {
		t.Fatalf("non-owner extension approval pushed %d times", n)
	}
	waitFor(t, "outbound_write ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardOutboundWrite].N == 1
	})
	if c := cardsToday(t, e.s)[cardExtensionApproval]; c.N != 0 {
		t.Fatalf("extension_approval ledger = %+v, want 0", c)
	}

	allow := true
	if err := e.s.resolve(extIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, extDone)
	if err := e.s.resolve(mailIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, mailDone)
}

// Source 5 (schedule_failed): failed non-briefing scheduled runs go to their originating supervisor
// or the main conversation instead of pushing to the owner, while a briefing fallback (a six-class
// owner-subscribed briefing) still pushes to the owner.
func TestScheduleFailedGoesToSupervisorOrMainAndBriefFallbackStillPushes(t *testing.T) {
	s, f := newQuietService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	ctx := context.Background()

	// Unowned one-off follow-up fails -> main conversation (conv1), no owner push.
	s.oneOffFailed(ctx,
		Task{ID: "fu_main", Title: "Check batch", Repeat: repeatOnce},
		ScheduleRun{ID: "run_1", Error: "machine offline"},
	)
	if !hasRelayFrom(s, "conv1", cardScheduleFailed, "fu_main") {
		t.Fatalf("unowned schedule_failed did not go to main conv1: %+v", laterFor(s, "conv1"))
	}

	// Leader-owned one-off follow-up fails -> leader (lead1), no owner push.
	s.oneOffFailed(ctx,
		Task{ID: "fu_lead", Title: "Leader patrol", Repeat: repeatOnce, SessionID: "lead1"},
		ScheduleRun{ID: "run_2", Error: "upstream 503"},
	)
	if !hasRelayFrom(s, "lead1", cardScheduleFailed, "fu_lead") {
		t.Fatalf("leader schedule_failed did not go to lead1: %+v", laterFor(s, "lead1"))
	}

	// Verify no owner push and card_ledger has 0 schedule_failed.
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("schedule_failed still pushed to the owner: %+v", p)
	}
	if c := cardsToday(t, s)[cardScheduleFailed]; c.N != 0 {
		t.Fatalf("schedule_failed ledger = %+v, want 0", c)
	}

	// Six-class briefing fallback (owner-subscribed briefing failed to start) still pushes.
	briefTask := Task{ID: "brief_1", Title: "Morning briefing", Repeat: repeatDaily, Facts: true}
	now := time.Now()
	s.briefReportStart(ctx, briefTask, now)
	s.briefNotStarted(ctx, briefTask,
		ScheduleRun{ID: "run_3", RefID: briefTask.ID, Due: now, Error: "machine offline"},
		false,
	)
	if !s.modules.Loaded("briefing") {
		if c := cardsToday(t, s)[cardBriefFallback]; c.N != 0 || len(f.pushed()) != 0 || s.briefTaskRunCount() != 0 {
			t.Fatalf("briefing hooks without their module produced a fallback: ledger=%+v pushes=%d runs=%d", c, len(f.pushed()), s.briefTaskRunCount())
		}
		return
	}
	waitFor(t, "brief_fallback pushed to owner", func() bool {
		return cardsToday(t, s)[cardBriefFallback].N == 1
	})
}

func withTurn(t *testing.T, e *routeEnv, input proto.Item) {
	t.Helper()
	e.f.mu.Lock()
	e.f.items = []proto.Item{input}
	e.f.mu.Unlock()
}

func ownerTurnAsk(id, session, toolUse, question string) proto.Interaction {
	ix := askQuestion(id, session)
	ix.ToolName = "AskUserQuestion"
	ix.ToolUseID = toolUse
	ix.Questions = []proto.Question{{
		Question: question, Header: "Ask",
		Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
	}}
	return ix
}

func ownerQuestionScreenCard(id, session, question string) proto.Interaction {
	now := time.Now().UTC()
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxScreen,
		// A question that only talks about sending must not be counted as an outward send.
		DecisionClass: proto.DecisionOutward,
		CreatedAt:     now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: question, Rev: "r-owner",
			Options: []screen.Option{
				{Key: "1", Label: "Keep it", Keys: []string{"1"}},
				{Key: "2", Label: "Change it", Keys: []string{"2"}},
			},
		},
	}
}

func (e *routeEnv) ownerRingID(session string) string {
	e.s.ownerQuestionMu.Lock()
	defer e.s.ownerQuestionMu.Unlock()
	if e.s.ownerQuestionRings == nil {
		return ""
	}
	return e.s.ownerQuestionRings["mac\x00"+session].id
}

// An Agent question in a turn the owner started, with no task supervising the session, stays with the owner.
// It is counted as owner_turn_question (kind 2), not as kind 0, and the same ask rings once. The main conversation
// does not answer it. A second, different tool call still rings.
func TestOwnerTurnQuestionStaysClassifiedAndPushesOnce(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, ownerInput())
	const session = "direct-1"
	const ask = "Which branch should we use?"
	list := append([]proto.Session{}, e.agents...)
	list = append(list, proto.Session{SessionID: session, MachineID: "mac", Title: "Direct", Cwd: "/code/direct", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()})
	e.sessions("mac", list...)
	e.f.setSessions("mac", list...)

	// The terminal dialog is pushed first. Its text mentions sending a message and carries DecisionOutward; the
	// ledger still uses the emission source, kind 2, not an outward send and not kind 0.
	screenCard := ownerQuestionScreenCard("scr_mac_"+session+"_r", session, ask+" — 停了再发消息，要不要自动继续？")
	e.raise(screenCard)
	waitFor(t, "owner screen pushed and classified", func() bool {
		c := cardsToday(t, e.s)[cardOwnerTurnQuestion]
		return e.pushesOf(screenCard.ID) == 1 && c.N == 1 && c.Category == cardCatOwnerKnows
	})
	if e.lastShown(screenCard.ID).Delegating {
		t.Fatal("the owner's question is held by a reviewer")
	}
	for _, to := range []string{"conv1", "lead1"} {
		if hasRelayFrom(e.s, to, cardAgentQuestion, "interaction_id="+screenCard.ID) || hasRelayFrom(e.s, to, cardOwnerTurnQuestion, "interaction_id="+screenCard.ID) {
			t.Fatalf("the owner's question was relayed to %s", to)
		}
	}
	if c := cardsToday(t, e.s)[cardAgentQuestion]; c.N != 0 {
		t.Fatalf("agent_question ledger = %+v, want 0", c)
	}
	if c := cardsToday(t, e.s)[cardOutboundWrite]; c.N != 0 {
		t.Fatalf("outbound_write ledger = %+v, want 0", c)
	}

	// The hook card for the same ask replaces the terminal dialog and must not ring again. Wait until that hook
	// owns the ring before raising the duplicate: raise returns once the card is pending, which is before announce.
	q := ownerTurnAsk("ix_owner_q", session, "toolu_1", ask)
	done := e.raise(q)
	waitFor(t, "the hook took the open ask", func() bool {
		return e.ownerRingID(session) == q.ID && e.pushesOf(screenCard.ID, q.ID) == 1
	})
	again := ownerTurnAsk("ix_owner_q_again", session, "toolu_1", "A different wording of the same call")
	e.raise(again)
	waitFor(t, "the duplicate hook did not ring", func() bool {
		return e.ownerRingID(session) == again.ID && e.pushesOf(screenCard.ID, q.ID, again.ID) == 1
	})
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 1 || c.Category != cardCatOwnerKnows {
		t.Fatalf("owner_turn_question ledger = %+v, want kind 2 once", c)
	}
	if c := cardsToday(t, e.s)[cardOutboundWrite]; c.N != 0 {
		t.Fatalf("outbound_write ledger = %+v, want 0", c)
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": session, "interaction_id": q.ID,
		"answers": map[string]string{ask: "Yes"}, "reason": "main would answer",
	}); err == nil || !strings.Contains(err.Error(), "only they answer") {
		t.Fatalf("main conversation answer: %v", err)
	}

	// A different tool call is a different question and rings once on its own.
	other := ownerTurnAsk("ix_owner_q_other", session, "toolu_2", "What should we do after lunch?")
	otherDone := e.raise(other)
	waitFor(t, "the other question pushed", func() bool {
		return e.pushesOf(other.ID) == 1 && cardsToday(t, e.s)[cardOwnerTurnQuestion].N == 2
	})

	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{ask: "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	_ = e.s.resolve(again.ID, proto.Resolution{Answers: map[string]string{"A different wording of the same call": "No"}})
	if err := e.s.resolve(other.ID, proto.Resolution{Answers: map[string]string{"What should we do after lunch?": "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, otherDone)
}

// A question from an Agent an open task supervises still goes to that supervisor and is not pushed,
// even when the latest turn reads as the owner's.
func TestSupervisedAgentQuestionStillGoesToSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, ownerInput())
	q := ownerTurnAsk("ix_worker_q", "worker-1", "toolu_worker", "Which branch should we use?")
	done := e.raise(q)
	notice := e.noticeWith("lead1", "interaction_id="+q.ID)
	if !strings.Contains(notice, "signal=ask") {
		t.Fatalf("supervised question was not handed to its supervisor:\n%s", notice)
	}
	if !e.lastShown(q.ID).Delegating {
		t.Fatal("supervised question is not held for its supervisor")
	}
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("supervised question pushed %d times", n)
	}
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 0 {
		t.Fatalf("supervised question counted as owner_turn_question: %+v", c)
	}
	if c := cardsToday(t, e.s)[cardAgentQuestion]; c.N != 0 {
		t.Fatalf("supervised question counted on the owner: %+v", c)
	}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": "worker-1", "interaction_id": q.ID,
		"answers": map[string]string{q.Questions[0].Question: "Yes"}, "reason": "supervisor answers",
	}); err != nil {
		t.Fatalf("supervisor could not answer: %v", err)
	}
	if got := answerOf(t, done); got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("resolution = %+v, want the supervisor's answer", got)
	}
}

// A turn the hub started is not the owner's. The question is relayed and not pushed.
func TestHubTurnQuestionStillRoutesToMain(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	q := ownerTurnAsk("ix_hub_q", "standalone-q", "toolu_hub", "Which branch should we use?")
	done := e.raise(q)
	waitFor(t, "hub-started question routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+q.ID)
	})
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("hub-started question pushed %d times", n)
	}
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 0 {
		t.Fatalf("hub-started question counted as owner_turn_question: %+v", c)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

func TestPrivateStandaloneCardDoesNotStartProjectManager(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }})
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, "POST", "/api/v1/projects", `{"id":"dormant","name":"Dormant"}`, 201, &p)
	subject := testProjectSubject(t, "session", runtimeListID("mac", "standalone-agent"))
	if _, err := s.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	if got := s.ResolveSessionRoute(ctx, "mac", proto.Session{SessionID: "standalone-agent"}); got.ProjectNodeKey != p.NodeKey {
		t.Fatalf("fixture session has no tree route: %+v", got)
	}
	ix := askPermission("ix_private_project", "standalone-agent")
	ix.Private = true
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	pnd := &pending{ix: ix}
	s.fleet.mu.Lock()
	s.fleet.interactions = map[string]*pending{ix.ID: pnd}
	s.fleet.mu.Unlock()
	if !s.handNonOwnerCard(ix) {
		t.Fatal("private card fell through to another surface")
	}
	if len(f.started()) != 0 {
		t.Fatal("private permission started the project manager")
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if !pnd.ix.Private || pnd.ix.Delegating || pnd.route != nil {
		t.Fatalf("unexpected private card: %+v", pnd.ix)
	}
}

// projectMasterStarts makes a Project Master's start succeed (its start is not waited on) or fail (it never shows up on
// its computer within a short confirmation, as when the start cannot spawn under a terminal parent).
func projectMasterStarts(t *testing.T, _ *routeEnv, ok bool) {
	t.Helper()
	if ok {
		setLeaderTiming(t, 0, 0)
		return
	}
	setLeaderTiming(t, 0, 300*time.Millisecond)
}

// triageCard is a manager triage card (persona_triage) about session's blocked turn, as openCard makes it.
func triageCard(id, session string) proto.Interaction {
	ix := askQuestion(id, session)
	ix.ToolName = assistantwire.WorkCardTool
	ix.Summary = "The agent waits for a decision"
	return ix
}

// assignProjectSession files mac/session under a new active project, so the project's master is its reviewer.
func assignProjectSession(t *testing.T, s *Service, id, session string) assistantwire.ProjectRecord {
	t.Helper()
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, "POST", "/api/v1/projects", `{"id":"`+id+`","name":"`+id+`"}`, 201, &p)
	subject := testProjectSubject(t, "session", runtimeListID("mac", session))
	if _, err := s.projectStore().AssignProject(t.Context(), subject.Filing(assistantwire.ProjectAssignment{
		ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	return p
}

func unavailableReasons(s *Service, id string) []string {
	var out []string
	for _, d := range workEventsOf(s, "ask_internal_unavailable") {
		if d["id"] == id {
			reason, _ := d["reason"].(string)
			out = append(out, reason)
		}
	}
	return out
}

// A triage card about a session with no supervised to-do whose Project Master cannot be started (a transient reviewer
// failure) is never pushed to the owner: it stays on the apps, is audited, survives a re-announce (a manager restart)
// without a push, and reaches the master once a later supervise tick can resolve it.
func TestTriageCardNonOwnerReviewerFailureFailsClosed(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	assignProjectSession(t, e.s, "triage-failing", "standalone-t")
	projectMasterStarts(t, e, false)

	q := triageCard("ix_triage_fail", "standalone-t")
	done := e.raise(q)
	waitFor(t, "transient reviewer failure audited", func() bool {
		return slices.Contains(unavailableReasons(e.s, q.ID), "reviewer_transient")
	})
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("triage card pushed %d times while its reviewer was unavailable", n)
	}
	if shown := e.lastShown(q.ID); shown.Delegating {
		t.Fatal("unreviewed triage card is shown as delegated")
	}
	if _, ok := e.s.pendingIx(q.ID); !ok {
		t.Fatal("unreviewed triage card was dropped instead of kept answerable in the apps")
	}

	// A re-announce of the same pending card (as after a restart, while routing still fails) does not push either.
	e.s.announce(q)
	waitFor(t, "re-announce audited", func() bool { return len(unavailableReasons(e.s, q.ID)) >= 2 })
	e.settle()
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("re-announced triage card pushed %d times", n)
	}
	if c := cardsToday(t, e.s); c[cardAgentQuestion].N != 0 || c[cardWorkTriage].N != 0 {
		t.Fatalf("unreviewed triage card counted on the owner: %+v", c)
	}

	// The next supervise tick looks again; with the master startable it is routed to it.
	projectMasterStarts(t, e, true)
	e.s.retryUnreviewedQuestions(time.Now())
	waitFor(t, "triage card routed after retry", func() bool {
		ix, ok := e.shown(q.ID)
		return ok && ix.Delegating
	})
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("retried triage card pushed %d times", n)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// A transient failure is retried a bounded number of times, then the card stays shown without further lookups.
func TestUnreviewedQuestionRetryIsBounded(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	assignProjectSession(t, e.s, "triage-bounded", "standalone-b")
	projectMasterStarts(t, e, false)
	q := triageCard("ix_triage_bounded", "standalone-b")
	done := e.raise(q)
	waitFor(t, "first failure", func() bool { return len(unavailableReasons(e.s, q.ID)) == 1 })
	for i := 2; i <= reviewerRetryMax+1; i++ {
		e.s.retryUnreviewedQuestions(time.Now())
		waitFor(t, "retry audited", func() bool { return len(unavailableReasons(e.s, q.ID)) == i })
	}
	e.s.retryUnreviewedQuestions(time.Now())
	e.settle()
	if n := len(unavailableReasons(e.s, q.ID)); n != reviewerRetryMax+1 {
		t.Fatalf("reviewer lookups = %d, want %d", n, reviewerRetryMax+1)
	}
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("exhausted triage card pushed %d times", n)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// With a Project Master the reviewer resolves: the triage card goes to the master, held for it, and is not pushed.
func TestTriageCardNonOwnerRoutedToProjectMaster(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	projectMasterStarts(t, e, true)
	assignProjectSession(t, e.s, "triage-routed", "standalone-r")
	q := triageCard("ix_triage_routed", "standalone-r")
	done := e.raise(q)
	waitFor(t, "triage card routed", func() bool {
		ix, ok := e.shown(q.ID)
		return ok && ix.Delegating
	})
	e.s.fleet.mu.Lock()
	route := e.s.fleet.interactions[q.ID].route
	e.s.fleet.mu.Unlock()
	if route == nil || route.at() == "" || route.at() == "conv1" || route.at() == "standalone-r" || route.todo != "" {
		t.Fatalf("triage card did not wait on its project master: %+v", route)
	}
	e.settle()
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("routed triage card pushed %d times", n)
	}
	if len(unavailableReasons(e.s, q.ID)) != 0 {
		t.Fatal("a resolvable reviewer was reported unavailable")
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// Only when Assistant is not configured at all does an Agent's question keep its legacy owner fallback. The push is
// counted as work_triage, not as an Agent's own question, and the reminder never rings a triage card again.
func TestTriageCardLegacyFallbackOnlyWithoutAssistant(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	setSettings(t, e.s, func(v *Settings) { v.Main, v.BackgroundSupervisor, v.Leaders = "", "", nil })
	q := triageCard("ix_triage_legacy", "standalone-l")
	done := e.raise(q)
	waitFor(t, "legacy triage card pushed", func() bool { return e.pushesOf(q.ID) == 1 })
	waitFor(t, "legacy push counted", func() bool { return cardsToday(t, e.s)[cardWorkTriage].N == 1 })
	if c := cardsToday(t, e.s)[cardAgentQuestion]; c.N != 0 {
		t.Fatalf("triage push counted as an Agent's question: %+v", c)
	}
	if got := cardsToday(t, e.s)[cardWorkTriage]; got.Category != cardCatNone {
		t.Fatalf("work_triage category = %d, want none of the six", got.Category)
	}

	e.s.fleet.mu.Lock()
	p := e.s.fleet.interactions[q.ID]
	told := p != nil && p.told
	p.stopReminderLocked()
	e.s.fleet.mu.Unlock()
	if !told {
		t.Fatal("legacy fallback card was not told to the owner")
	}
	e.s.firePendingReminder(q.ID, p)
	e.settle()
	if n := e.pushesOf(q.ID); n != 1 {
		t.Fatalf("triage card reminder pushed again: %d pushes", n)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// The 2026-12 incident: sessions with no supervised to-do, filed under a project whose master is hibernated without a
// conversation handle and cannot start. Neither the manager's triage card (persona_triage) nor a parsed terminal
// dialog from such a session reaches the owner's phone; each is audited with the reviewer error, and the ledger counts
// no agent_question (nor work_triage) for them.
func TestTodoLessProjectChildCardsStayOffPhoneWhileMasterCannotStart(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	assignProjectSession(t, e.s, "incident-project", "tree-child")
	projectMasterStarts(t, e, false)

	triage := triageCard("ix_incident_triage", "tree-child")
	now := time.Now().UTC()
	scr := proto.Interaction{
		ID: "scr_incident_dialog", MachineID: "mac", SessionID: "tree-child", Kind: proto.IxScreen,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Which interaction do you prefer for region cropping?", Rev: "r-incident",
			Options: []screen.Option{
				{Key: "1", Label: "Drag a box", Keys: []string{"1"}},
				{Key: "2", Label: "Type coordinates", Keys: []string{"2"}},
			},
		},
	}
	if !e.s.internalCard(scr) || e.s.inputCardSource(scr, false) != cardAgentQuestion {
		t.Fatal("the parsed dialog is not an internal Agent question")
	}
	for _, ix := range []proto.Interaction{triage, scr} {
		e.raise(ix)
		waitFor(t, "card "+ix.ID+" audited without a reviewer", func() bool {
			return slices.Contains(unavailableReasons(e.s, ix.ID), "reviewer_transient")
		})
	}
	e.settle()
	for _, ix := range []proto.Interaction{triage, scr} {
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("card %s pushed %d times while its project master could not start", ix.ID, n)
		}
		if _, ok := e.s.pendingIx(ix.ID); !ok {
			t.Fatalf("card %s was dropped instead of kept answerable in the apps", ix.ID)
		}
		var withError bool
		for _, d := range workEventsOf(e.s, "ask_internal_unavailable") {
			if d["id"] == ix.ID {
				msg, _ := d["error"].(string)
				withError = withError || msg != ""
			}
		}
		if !withError {
			t.Fatalf("card %s was audited without the reviewer error", ix.ID)
		}
	}
	if c := cardsToday(t, e.s); c[cardAgentQuestion].N != 0 || c[cardWorkTriage].N != 0 {
		t.Fatalf("cards of a to-do-less project child counted on the owner: %+v", c)
	}
	for _, ix := range []proto.Interaction{triage, scr} {
		_ = e.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
	}
}

// "No reviewer configured" is audited as reviewer_unconfigured and never retried; any other failure (a master still
// starting included) is reviewer_transient; the audited error text is bounded.
func TestUnreviewedQuestionReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "reviewer_unconfigured"},
		{errNoInternalReviewer, "reviewer_unconfigured"},
		{fmt.Errorf("resolve internal reviewer: %w", errProjectManagerStarting), "reviewer_transient"},
		{context.DeadlineExceeded, "reviewer_transient"},
	} {
		if got := reviewerUnavailableReason(tc.err); got != tc.want {
			t.Errorf("reason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	event := reviewerUnavailableEvent("ix", cardAgentQuestion, "reviewer_transient", errors.New(strings.Repeat("é", reviewerErrorMax)))
	msg, _ := event["error"].(string)
	if msg == "" || len(msg) > reviewerErrorMax+len("…") || !utf8.ValidString(msg) {
		t.Fatalf("audited error is not bounded valid text: %d bytes", len(msg))
	}
	if _, ok := reviewerUnavailableEvent("ix", cardAgentQuestion, "reviewer_unconfigured", nil)["error"]; ok {
		t.Fatal("an event without a cause carries an error")
	}

	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	q := triageCard("ix_unconfigured", "standalone-u")
	e.s.fleet.mu.Lock()
	e.s.fleet.interactions[q.ID] = &pending{ix: q}
	e.s.fleet.mu.Unlock()
	e.s.showUnreviewedQuestion(q, cardAgentQuestion, errNoInternalReviewer)
	e.s.fleet.mu.Lock()
	retry := e.s.fleet.interactions[q.ID].reviewerRetry
	e.s.fleet.mu.Unlock()
	if retry {
		t.Fatal("an unconfigured reviewer was scheduled for a retry")
	}
	if got := unavailableReasons(e.s, q.ID); !slices.Equal(got, []string{"reviewer_unconfigured"}) {
		t.Fatalf("reasons = %v, want [reviewer_unconfigured]", got)
	}
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("unconfigured-reviewer card pushed %d times", n)
	}
}
