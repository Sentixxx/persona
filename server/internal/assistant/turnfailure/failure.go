// Package turnfailure classifies launcher and conversation failures without manager state.
//
//persona:layer application
package turnfailure

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
)

const (
	errKindAuth        = string(assistantwire.LauncherErrorAuth)
	errKindCLIOutdated = string(assistantwire.LauncherErrorCLIOutdated)
	errKindModelRoute  = string(assistantwire.LauncherErrorModelRoute)
	errKindOnboarding  = string(assistantwire.LauncherErrorOnboarding)
	errKindOther       = string(assistantwire.LauncherErrorOther)
	errKindTimeout     = string(assistantwire.LauncherErrorTimeout)
	errKindUpstream    = string(assistantwire.LauncherErrorUpstream)
	errKindUsageLimit  = string(assistantwire.LauncherErrorUsageLimit)
)

var rateLimited = lazyre.New(`(?i)\b429\b|rate[ _-]?limit|too many requests|usage limit`)

func Code(text string) string {
	if code := proto.UnrecoverableTurnErrorCode(text); code != "" {
		return code
	}
	t := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(strings.ToLower(t), "not logged in"):
		return proto.TurnErrorNotLoggedIn
	case strings.Contains(t, "There's an issue with the selected model"):
		return proto.TurnErrorModelRoute
	case assistantwire.ToolSearchRefused(t):
		// Before the classes below: a gateway's words for it may say "not supported" next to "model". The node resent
		// the turn once with every tool loaded and starts the conversation that way from now on (#10365).
		return proto.TurnErrorToolSearchUnsupported
	case assistantwire.ImageLimitErrorText(t):
		// Accumulated pictures pushed the request past the model API's size or multi-image limit (#13045).
		return proto.TurnErrorImagesTooLarge
	case assistantwire.ContextTooLongErrorText(t):
		// The conversation's input exceeded the context/gateway length ceiling, including the numeric
		// "prompt length <N> exceeds max length <M>" forms (#24951). After the image class (an image overflow can
		// also phrase a size limit) and before account-exhausted/launcher classes, preserving the shared chain's
		// precedence ToolSearchRefused -> Image -> ContextTooLong -> AccountExhausted -> ClassifyLauncherError.
		return proto.TurnErrorContextTooLong
	case modelretry.AccountExhausted(t):
		// Explicit upstream account-pool exhaustion (#13372): ahead of model_route in case the message also names the model.
		return proto.TurnErrorUpstreamUnavailable
	}
	kind := ClassifyLauncherError(t)
	switch kind {
	case errKindUsageLimit:
		return proto.TurnErrorRateLimited
	case errKindUpstream:
		return proto.TurnErrorUpstreamUnavailable
	case errKindAuth:
		return proto.TurnErrorAuthFailed
	}
	if modelretry.CapacityUnavailable(t) && !rateLimited.MatchString(t) {
		return proto.TurnErrorCapacityUnavailable
	}
	if kind == errKindModelRoute {
		return proto.TurnErrorModelRoute
	}
	if rateLimited.MatchString(t) {
		return proto.TurnErrorRateLimited
	}
	return ""
}

func User(code string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn, proto.TurnErrorAuthFailed, proto.TurnErrorModelRoute, proto.TurnErrorModelFallbackUnavailable, proto.TurnErrorImagesTooLarge, proto.TurnErrorContextTooLong:
		return true
	}
	return false
}

var launcherErrorKinds = []struct {
	kind string
	re   *lazyre.Regexp
}{
	// First: its markers are specific to the node's onboarding messages (node/claudeonboarding.go). Both the Chinese
	// and the English message carry hasCompletedOnboarding, so no Chinese literal is needed here (i18n baseline).
	{errKindOnboarding, lazyre.New(`hasCompletedOnboarding|first-run setup`)},
	// Then the limit: its words name no other cause, and its line may carry a prefix ("Error: …"). Claude Code's own
	// line ("You've hit your session limit · resets 4:20pm (…)", an older "Claude AI usage limit reached|…") and
	// Codex's (its message, its error kinds in a rollout and the app-server). A gateway's 429, "rate limit" or "quota"
	// is not a subscription's limit and stays in its class.
	{errKindUsageLimit, lazyre.New(`(?i)\byou(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|usage limit reached|usage_limit_exceeded|usageLimitExceeded|\bindividual quota reached\b`)},
	// Before model_route: an exhausted upstream pool message may also name the requested model ("no eligible upstream
	// account for model …"), which is a pool outage rather than a bad model name (#13372).
	{errKindUpstream, lazyre.New(`(?i)no other eligible account|no eligible upstream|upstream attempt budget`)},
	{errKindModelRoute, lazyre.New(`(?i)bare claude model name|cannot be routed|no account match|model[^.\n]{0,60}(not found|not supported|not available|does not exist|unknown)|unknown model|invalid model`)},
	{errKindAuth, lazyre.New(`(?i)\b40[13]\b|invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|authentication_error|unauthori[sz]ed|not logged in|please run /login|token (has )?expired|permission_error|forbidden|requires \w+ auth|no \w+ auth token|auth login|verification[ _-]?required`)},
	// A JSON-RPC "Method not found" is a CLI that predates a method its runtime calls (an Antigravity CLI without
	// session/set_mode, #14533): updating the CLI is the fix.
	{errKindCLIOutdated, lazyre.New(`(?i)unknown option|unrecognized option|unexpected argument|method not found|please (update|upgrade)|(update|upgrade) (claude|codex|your)|version[^.\n]{0,40}(too old|no longer supported|not supported|outdated)|minimum (required )?version|requires (a )?newer`)},
	{errKindTimeout, lazyre.New(`(?i)context deadline exceeded|deadline exceeded|timed? ?out|秒内没有回答`)},
}

func ClassifyLauncherError(text string) string {
	if kind, _ := proto.CLIErrorKind(text); kind == proto.CLIErrorQuota {
		return errKindUsageLimit
	} else if kind == proto.CLIErrorSignedOut {
		return errKindAuth
	}
	for _, k := range launcherErrorKinds {
		if k.re.MatchString(text) {
			return k.kind
		}
	}
	return errKindOther
}

// RateLimited reports gateway request throttling and usage-limit wording.
func RateLimited(text string) bool { return rateLimited.MatchString(text) }
