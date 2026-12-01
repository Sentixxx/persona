package assistantwire

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The finished push's text and whether a turn finished normally (#2396): a quiet task's conversation pushes nothing
// on a normal finish, but an error, a cut-off answer or a stuck turn is still told.
func TestFinishedTextAndNormalFinish(t *testing.T) {
	for _, c := range []struct {
		name   string
		s      proto.Session
		text   string
		normal bool
	}{
		{"last words", proto.Session{LastText: "没有新邮件。"}, "没有新邮件。", true},
		{"no words", proto.Session{}, "", true},
		{"done work line", proto.Session{LastText: "好了", Work: &proto.WorkState{Phase: proto.WorkDone, Line: "合并了 PR"}}, "合并了 PR", true},
		{"stuck", proto.Session{LastText: "等部署", Work: &proto.WorkState{Phase: proto.WorkBlocked, Line: "在等部署跑完"}}, "在等部署跑完", false},
		{"model error", proto.Session{LastText: "没有新邮件。", TurnError: "unexpected status 503"}, "没有新邮件。", false},
		{"turn error kind only", proto.Session{LastText: "没有新邮件。", TurnErrorKind: proto.TurnErrorTransient}, "没有新邮件。", false},
		{"host failure reason", proto.Session{LastText: "没有新邮件。", FailureReason: "runtime crashed"}, "没有新邮件。", false},
		{"cut off", proto.Session{LastText: "API Error: 529 overloaded"}, "API Error: 529 overloaded", false},
		{"working line is not the text", proto.Session{LastText: "查完了", Work: &proto.WorkState{Phase: proto.WorkWorking, Line: "在查"}}, "查完了", true},
	} {
		if got := FinishedText(c.s); got != c.text {
			t.Errorf("%s: text %q, want %q", c.name, got, c.text)
		}
		if got := NormalFinish(c.s); got != c.normal {
			t.Errorf("%s: normal %v, want %v", c.name, got, c.normal)
		}
	}
}

func TestRuntimeCapabilities(t *testing.T) {
	for _, tc := range []struct {
		agent string
		want  RuntimeCapabilities
	}{
		{"", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{"claude", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{"codex", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{"traex", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{"agy", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{" AGY ", RuntimeCapabilities{ReportsTurnErrors: true, ChatBridgeFinish: true}},
		{"dsh", RuntimeCapabilities{}},
		{"unknown-runtime", RuntimeCapabilities{}},
	} {
		if got := RuntimeCapabilitiesOf(tc.agent); got != tc.want {
			t.Errorf("RuntimeCapabilitiesOf(%q) = %+v, want %+v", tc.agent, got, tc.want)
		}
		if got := ReportsTurnErrors(tc.agent); got != tc.want.ReportsTurnErrors {
			t.Errorf("ReportsTurnErrors(%q) = %v, want %v", tc.agent, got, tc.want.ReportsTurnErrors)
		}
		if got := SupportsChatBridgeFinish(tc.agent); got != tc.want.ChatBridgeFinish {
			t.Errorf("SupportsChatBridgeFinish(%q) = %v, want %v", tc.agent, got, tc.want.ChatBridgeFinish)
		}
	}
}

// A Claude Code, Codex, TRAE CLI, or Antigravity conversation that is not the main one may go unpushed:
// unknown runtimes do not reliably report failed turns on the session, and the main conversation's turns
// are the user's. Any turn carrying TurnError, TurnErrorKind, FailureReason, CutOff, or WorkBlocked is pushed as ever.
func TestQuietTaskFinish(t *testing.T) {
	ok := proto.Session{SessionID: "own-q", LastText: "没有新邮件。"}
	claude, codex, traex, agy, runtime := ok, ok, ok, ok, ok
	claude.Agent, codex.Agent, traex.Agent, agy.Agent, runtime.Agent = "claude", "codex", "traex", "agy", "dsh"
	failed := ok
	failed.TurnError = "unexpected status 503"
	codexFailed := codex
	codexFailed.TurnError, codexFailed.TurnErrorKind = "unexpected status 503 Service Unavailable", proto.TurnErrorTransient
	agyFailed := agy
	agyFailed.TurnError, agyFailed.TurnErrorKind = "quota exhausted", proto.TurnErrorUsageLimit
	agyHostFailed := agy
	agyHostFailed.FailureReason = "process exited unexpectedly"
	for _, c := range []struct {
		name string
		s    proto.Session
		main string
		want bool
	}{
		{"claude (empty agent), normal finish", ok, "main-1", true},
		{"claude (explicit agent), normal finish", claude, "main-1", true},
		{"no main conversation yet", ok, "", true},
		{"headless codex, normal finish", codex, "main-1", true},
		{"headless codex, failed turn", codexFailed, "main-1", false},
		{"headless codex, made the main conversation", codex, "own-q", false},
		{"traex, normal finish", traex, "main-1", true},
		{"agy, normal finish", agy, "main-1", true},
		{"agy, no main conversation yet", agy, "", true},
		{"agy, failed turn", agyFailed, "main-1", false},
		{"agy, host failure", agyHostFailed, "main-1", false},
		{"agy, made the main conversation", agy, "own-q", false},
		{"a runtime", runtime, "main-1", false},
		{"made the main conversation", ok, "own-q", false},
		{"model error", failed, "main-1", false},
	} {
		if got := QuietTaskFinish(c.s, c.main); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSupervisedFinish(t *testing.T) {
	agy := proto.Session{SessionID: "lead-1", Agent: "agy", LastText: "All tasks healthy."}
	agyFailed := agy
	agyFailed.TurnError = "503 Service Unavailable"
	unknown := proto.Session{SessionID: "lead-1", Agent: "dsh", LastText: "All tasks healthy."}
	for _, c := range []struct {
		name        string
		s           proto.Session
		supervising bool
		want        bool
	}{
		{"agy supervising normal finish", agy, true, true},
		{"agy not supervising", agy, false, false},
		{"agy supervising failed turn", agyFailed, true, false},
		{"unknown runtime supervising", unknown, true, false},
	} {
		if got := SupervisedFinish(c.s, c.supervising); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Claude Code's own lines for a refused request are cut-offs at the start of an answer, and only there; a reply
// that only starts like one is a reply (#1710).
func TestCutOffRefusals(t *testing.T) {
	for text, want := range map[string]bool{
		"You've hit your session limit · resets 4:20pm (UTC)":                      true,
		"You’ve hit your weekly limit · resets Sep 28, 4pm (UTC)":                  true,
		"Please run /login · API Error: 403 forbidden":                             true,
		"Login expired · Please run /login":                                        true,
		"You've hit your target of 90% coverage; next I'll look at the rate limit": false,
		"Fixed it. If you see \"Please run /login\", sign in again.":               false,
	} {
		if got := CutOff(text); got != want {
			t.Errorf("CutOff(%q) = %v, want %v", text, got, want)
		}
	}
}
