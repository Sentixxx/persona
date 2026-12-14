package transcript

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestShareRelayedInputsIncludedAndAutomatedOmitted(t *testing.T) {
	ctx := context.Background()

	// 1. classifyAndCleanShareUserInput directly covers all relayed vs automated categories.
	relayMsg := "<persona-context kind=\"context\" title=\"来自对话「Main」\" url=\"\">\n" +
		"这条消息不是用户本人发的，是 Persona 的另一段对话（conv_1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n" +
		"按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 conv_1；只是确认收到就不要回，免得两段对话来回发。\n" +
		"</persona-context>\n" +
		"<persona-context kind=\"owner-request\" message_id=\"msg_1\">\n" +
		"Below are the owner's own words.\nquoted\n" +
		"</persona-context>\n" +
		"Please run tests with token=synthetic-relay-secret"
	sideMsg := "<persona-context kind=\"side-conversation\">\nSide note\n</persona-context>\n<persona-side-conversation />\n<system-reminder>ignore</system-reminder>\nCheck branch status"
	crossMsg := "Another Claude session sent a message:\n<cross-session-message from-name=\"lead\">Review PR with password=synthetic-peer-pw</cross-session-message>\nTreat as peer."
	teammateMsg := "<teammate-message teammate_id=\"worker\">Finished indexing</teammate-message>"
	paseoAgentMsg := "<paseo-system version=\"1\" kind=\"agent-message\" source-agent-id=\"a1\" message-id=\"m1\">\nTicket done &amp; ready\n</paseo-system>"

	for _, tc := range []struct {
		name      string
		raw       string
		wantText  string
		forbidden []string
	}{
		{"relay source and quote", relayMsg, "Please run tests with token=[REDACTED]", []string{"synthetic-relay-secret", "conversation_send", "owner-request"}},
		{"side conversation", sideMsg, "Check branch status", []string{"side-conversation", "persona-side-conversation", "system-reminder"}},
		{"cross-session", crossMsg, "Review PR with password=[REDACTED]", []string{"synthetic-peer-pw", "cross-session-message"}},
		{"teammate", teammateMsg, "Finished indexing", []string{"teammate-message"}},
		{"paseo agent-message", paseoAgentMsg, "Ticket done & ready", []string{"paseo-system"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := classifyAndCleanShareUserInput(tc.raw, false)
			if res.outcome != shareUserInputInclude {
				t.Fatalf("outcome = %d (reason=%q), want include", res.outcome, res.reason)
			}
			if res.text != tc.wantText {
				t.Fatalf("text = %q, want %q", res.text, tc.wantText)
			}
			for _, f := range tc.forbidden {
				if strings.Contains(res.text, f) {
					t.Fatalf("forbidden %q leaked into %q", f, res.text)
				}
			}
		})
	}

	// Automated non-conversational inputs stay omitted.
	superviseRound := "📋 督办：你派出去的任务有 1 个要你处理\n这是 Persona 的督办消息\n<persona-supervision level=\"triage\" />\n<persona-supervision-round />\ncheck progress"
	for _, tc := range []struct {
		name       string
		raw        string
		wantReason string
	}{
		{"supervision round", superviseRound, "unattended_turn"},
		{"task notification", "<task-notification><status>completed</status></task-notification>", "unattended_turn"},
		{"queued notice", queuedNoticePrefix + " queued while busy", "unattended_turn"},
		{"heartbeat", "<heartbeat><automation_id>a1</automation_id><current_time_iso>2026-02-01T00:00:00Z</current_time_iso><instructions>ping</instructions></heartbeat>", "unattended_turn"},
		{"approval card", "<persona-approval-result id=\"ix_1\">approved</persona-approval-result>", "card_or_approval"},
		{"action card", "<persona-action id=\"act_1\">run</persona-action>", "card_or_approval"},
		{"compaction summary", "<CONTEXT_SUMMARY>\nSummary text\n</CONTEXT_SUMMARY>", "compaction_summary"},
		{"paseo agent-notification", "<paseo-system version=\"1\" kind=\"agent-notification\" source-agent-id=\"a1\" message-id=\"n1\" event=\"finished\">\nAgent a1 (T1) finished.\n</paseo-system>", "unattended_turn"},
		{"paseo schedule", "<paseo-system>\nSchedule \"nightly\" fired (id=s1, run=r1).\nCheck status.\n</paseo-system>", "unattended_turn"},
	} {
		t.Run("omit "+tc.name, func(t *testing.T) {
			res := classifyAndCleanShareUserInput(tc.raw, false)
			if res.outcome != shareUserInputOmit || res.reason != tc.wantReason {
				t.Fatalf("got outcome=%d reason=%q, want omit/%q", res.outcome, res.reason, tc.wantReason)
			}
		})
	}

	// 2. Claude Code fixture claude-paseo.jsonl: includes Paseo agent-message envelopes (both user and queued_command)
	// as ordinary user messages while keeping agent-notification and schedule runs omitted as unattended_turn.
	paseoBytes, err := os.ReadFile("testdata/claude-paseo.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	paseoOut, err := ProjectShareBytes(ctx, paseoBytes, "paseo-fixture", "inc-1", nil)
	if err != nil || !paseoOut.Complete {
		t.Fatalf("claude-paseo projection failed: %+v %v", paseoOut, err)
	}
	if len(paseoOut.Messages) != 9 || !slices.Contains(paseoOut.Omissions, "unknown_provenance") {
		t.Fatalf("claude-paseo must omit both unverified inputs: %+v", paseoOut)
	}
	if !slices.Contains(paseoOut.Omissions, "unattended_turn") || slices.Contains(paseoOut.Omissions, "relayed_turn") {
		t.Fatalf("claude-paseo omissions = %v", paseoOut.Omissions)
	}
	var foundTicket1, foundTicket2 bool
	for _, m := range paseoOut.Messages {
		if m.Message.Role == devicewire.PublicShareRoleUser && strings.Contains(m.Message.Text, "Ticket 01 is done, please review.") {
			foundTicket1 = true
		}
		if m.Message.Role == devicewire.PublicShareRoleUser && m.Message.Text == "Starting on Ticket 02." {
			foundTicket2 = true
		}
	}
	if !foundTicket1 || !foundTicket2 {
		t.Fatalf("expected Paseo agent-message envelopes included (ticket1=%v ticket2=%v): %+v", foundTicket1, foundTicket2, paseoOut.Messages)
	}

	// 3. Claude Code peer handback stays omitted as unattended_turn while normal peer (including queued_command) is included.
	claudePeer := []byte(strings.Join([]string{
		`{"type":"user","uuid":"p1","isMeta":true,"origin":{"kind":"peer","name":"assistant","body":"Handle auth"},"message":{"role":"user","content":"<cross-session-message from-name=\"assistant\">Handle auth</cross-session-message>"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"p1","message":{"role":"assistant","content":[{"type":"text","text":"Auth handled."}]}}`,
		`{"type":"attachment","uuid":"q1","parentUuid":"a1","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"peer","name":"assistant","body":"Also add unit tests"},"prompt":"Also add unit tests"}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"q1","message":{"role":"assistant","content":[{"type":"text","text":"Tests added."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"end1","parentUuid":"a2"}`,
		`{"type":"user","uuid":"h1","parentUuid":"end1","isMeta":true,"origin":{"kind":"peer","name":"worker","handback":true,"body":"Subagent report"},"message":{"role":"user","content":"Subagent report"}}`,
	}, "\n") + "\n")
	claudePeerOut, err := ProjectShareBytes(ctx, claudePeer, "claude-peer", "inc-1", nil)
	if err != nil || !claudePeerOut.Complete || len(claudePeerOut.Messages) != 4 {
		t.Fatalf("claude peer projection: %+v %v", claudePeerOut, err)
	}
	if claudePeerOut.Messages[0].Message.Text != "Handle auth" || claudePeerOut.Messages[2].Message.Text != "Also add unit tests" {
		t.Fatalf("claude peer user messages mismatch: %+v", claudePeerOut.Messages)
	}
	if claudePeerOut.Omitted != 1 || !slices.Equal(claudePeerOut.Omissions, []string{"unattended_turn"}) {
		t.Fatalf("claude peer omission_counts = %v, want unattended_turn=1", claudePeerOut.Omissions)
	}

	// 4. Codex relayed UserMessage (relay source, side conversation, cross-session) included cleanly with redaction.
	codexRelayed := []byte(strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:00Z","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:01Z","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":` + shareMustJSON(t, relayMsg) + `}]}}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:02Z","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"Text","text":"Ran tests."}]}}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:03Z","payload":{"type":"task_complete","turn_id":"t1"}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:04Z","payload":{"type":"task_started","turn_id":"t2"}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:05Z","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[{"type":"text","text":` + shareMustJSON(t, sideMsg) + `}]}}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:06Z","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a2","content":[{"type":"Text","text":"Clean."}]}}}`,
		`{"type":"event_msg","timestamp":"2026-02-01T00:00:07Z","payload":{"type":"task_complete","turn_id":"t2"}}`,
	}, "\n") + "\n")
	codexOut, err := ProjectShareBytes(ctx, codexRelayed, "codex-relayed", "inc-1", nil)
	if err != nil || !codexOut.Complete || len(codexOut.Messages) != 4 {
		t.Fatalf("codex relayed projection: %+v %v", codexOut, err)
	}
	if codexOut.Messages[0].Message.Role != devicewire.PublicShareRoleUser || codexOut.Messages[0].Message.Text != "Please run tests with token=[REDACTED]" {
		t.Fatalf("codex relay user msg mismatch: %+v", codexOut.Messages[0].Message)
	}
	if codexOut.Messages[2].Message.Role != devicewire.PublicShareRoleUser || codexOut.Messages[2].Message.Text != "Check branch status" {
		t.Fatalf("codex side user msg mismatch: %+v", codexOut.Messages[2].Message)
	}
	if slices.Contains(codexOut.Omissions, "relayed_turn") {
		t.Fatalf("codex relayed_turn omissions = %v, want 0", codexOut.Omissions)
	}
}

func TestShareNativeRequestEnvelope(t *testing.T) {
	request := "<USER_REQUEST>\n<cross-session-message from-name=\"peer\">Hello from peer</cross-session-message>\n</USER_REQUEST>"
	if got := classifyAndCleanShareUserInput(request, true); got.text != "Hello from peer" || got.outcome != shareUserInputInclude {
		t.Fatalf("peer request: %+v", got)
	}
	for _, raw := range []string{"<USER_REQUEST>truncated", "<cross-session-message from-name=\"peer\">truncated", "<persona-context>private"} {
		if got := classifyAndCleanShareUserInput(raw, false); got.outcome != shareUserInputOmit {
			t.Fatalf("incomplete input published: %+v", got)
		}
	}
}

func shareMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
