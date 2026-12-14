package turnfailure

import (
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

func TestTurnErrorCodes(t *testing.T) {
	for text, want := range map[string]string{
		"Not logged in · Please run /login":                                            proto.TurnErrorNotLoggedIn,
		"Invalid API key · Please run /login":                                          proto.TurnErrorAuthFailed,
		"Failed to authenticate. API Error: 401 invalid x-api-key":                     proto.TurnErrorAuthFailed,
		"OAuth token has expired. Please obtain a new token":                           proto.TurnErrorAuthFailed,
		"There's an issue with the selected model (x). It may not exist.":              proto.TurnErrorModelRoute,
		`API Error: 400 {"error":{"message":"no account match for model speech_o50"}}`: proto.TurnErrorModelRoute,
		"API Error: 429 rate limit exceeded":                                           proto.TurnErrorRateLimited,
		"API Error: 503 No capacity available for model large":                         proto.TurnErrorCapacityUnavailable,
		"API Error: 503 model not available, at capacity":                              proto.TurnErrorCapacityUnavailable,
		"API Error: 429 no capacity available":                                         proto.TurnErrorRateLimited,
		"API Error: 401 no capacity available":                                         proto.TurnErrorAuthFailed,
		"Individual quota reached. No capacity available.":                             proto.TurnErrorRateLimited,
		"API Error: 503 Service Unavailable":                                           "",
		"API Error: 503 no eligible upstream account is currently available":           proto.TurnErrorUpstreamUnavailable,
		"API Error: 503 no eligible upstream account for model claude-sonnet-4-5":      proto.TurnErrorUpstreamUnavailable,
		"API Error: 529 Overloaded":                                                    "",
		"API Error: Connection error.":                                                 "",
	} {
		if got := Code(text); got != want {
			t.Errorf("Code(%q) = %q, want %q", text, got, want)
		}
	}
	if !User(proto.TurnErrorNotLoggedIn) || User(proto.TurnErrorRateLimited) ||
		User(proto.TurnErrorUpstreamUnavailable) || User("") {
		t.Error("userTurnError")
	}
}

func TestClassifyLauncherError(t *testing.T) {
	for text, want := range map[string]string{
		`API Error: 400 {"error":{"message":"Bare Claude model name cannot be routed"}}`: errKindModelRoute,
		`API Error: 400 no account match for model speech_o50`:                           errKindModelRoute,
		`API Error: 503 no eligible upstream account is currently available`:             errKindUpstream,
		`API Error: 503 no eligible upstream account for model claude-sonnet-4-5`:        errKindUpstream,
		`session.start: context deadline exceeded`:                                       errKindTimeout,
		`90 秒内没有回答`:                                             errKindTimeout,
		`API Error: 401 {"error":"invalid or missing API key"}`: errKindAuth,
		`Not logged in · Please run /login`:                     errKindAuth,
		"⚠ Verification Required":                               errKindAuth,
		"Verification Required":                                 errKindAuth,
		"`model_provider = \"trae\"` requires Trae auth. Please run `traecli auth login --sso`":                                                                   errKindAuth,
		`ERROR codex_models_manager: No Trae auth token available for Trae model fetch`:                                                                           errKindAuth,
		`error: unknown option '--plugin-dir'`:                                                                                                                    errKindCLIOutdated,
		`Claude Code version 2.0.1 is no longer supported, please update`:                                                                                         errKindCLIOutdated,
		`Method not found: session/set_mode`:                                                                                                                      errKindCLIOutdated,
		`This Antigravity CLI (agy) is too old to switch to the "accept-edits" mode: it has no session/set_mode. Please update agy.`:                              errKindCLIOutdated,
		`Claude Code 还没完成首次引导（hasCompletedOnboarding 未置为 true）：请在这台机器的终端里运行一次 claude`:                                                                             errKindOnboarding,
		`claude did not become ready within 1m0s of starting: this machine's Claude Code has not completed its first-run setup (hasCompletedOnboarding is unset)`: errKindOnboarding,
		`zsh: command not found: work`: errKindOther,
	} {
		if got := ClassifyLauncherError(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestLauncherHealthClassifiesUsageLimits(t *testing.T) {
	for text, want := range map[string]string{
		"You've hit your session limit · resets 4:20pm (Asia/Shanghai)":                              errKindUsageLimit,
		"Error: You've hit your weekly limit · resets Sep 28, 4pm (America/New_York)":                errKindUsageLimit,
		"You've hit your limit · resets 9am (UTC)":                                                   errKindUsageLimit,
		"Claude AI usage limit reached|1790000000":                                                   errKindUsageLimit,
		"ERROR: You've hit your usage limit. Upgrade to Pro (<url>) or try again at 3:05 PM.":        errKindUsageLimit,
		`stream error: {"codex_error_info":"usage_limit_exceeded"}`:                                  errKindUsageLimit,
		`turn/completed: {"codexErrorInfo":"usageLimitExceeded"}`:                                    errKindUsageLimit,
		"API Error: Request rejected (429) · quota reached":                                          errKindOther,
		`API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"rate limit"}}`: errKindOther,
		`API Error: 403 {"error":"monthly quota exceeded"}`:                                          errKindAuth,
		"You've hit your stride, nice work":                                                          errKindOther,
	} {
		if got := ClassifyLauncherError(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestContextTooLongCodePrecedence(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			"under tool search refused",
			"API Error: 400 request is not representable on this edge: ToolSearch is not supported on this endpoint; prompt length 1202961 exceeds max length 1040384",
			proto.TurnErrorToolSearchUnsupported,
		},
		{
			"under image limit",
			"API Error: 400 Request too large (max 32MB); prompt length 1202961 exceeds max length 1040384",
			proto.TurnErrorImagesTooLarge,
		},
		{
			"over account exhausted",
			"prompt length 1202961 exceeds max length 1040384; no eligible upstream account",
			proto.TurnErrorContextTooLong,
		},
		{
			"account exhausted alone still maps upstream",
			"API Error: no eligible upstream account",
			proto.TurnErrorUpstreamUnavailable,
		},
		{
			"command too long is not context overflow",
			"command too long",
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Code(tc.text); got != tc.want {
				t.Fatalf("Code(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}

	// Output-side max_tokens errors must never map to context_too_long; whatever the launcher/rate fallback
	// yields, the new code is excluded.
	if got := Code("API Error: 400 max_tokens 1000000 exceeds the maximum output token limit of 64000"); got == proto.TurnErrorContextTooLong {
		t.Fatalf("output token error classified as context_too_long: %q", got)
	}
}
