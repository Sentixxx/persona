package inboxreconcile

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

var quotaLine = lazyre.New(`^(?:⚠\x{FE0F}?[ \t]*)?(?:RESOURCE_EXHAUSTED(?: \(code 429\))?:[ \t]*)?(?:Individual|Third-party) quota reached\b`)

func TurnFailure(sess proto.Session) (text string, permanent bool) {
	text = strings.TrimSpace(sess.TurnError)
	kind := strings.TrimSpace(sess.TurnErrorKind)
	code := strings.TrimSpace(sess.TurnErrorCode)
	if text == "" {
		if last := strings.TrimSpace(sess.LastText); assistantwire.CutOff(last) || quotaLine.MatchString(last) {
			text = last
		}
	}
	permanent = proto.UnrecoverableTurnErrorCode(text) != "" || kind == proto.TurnErrorUnrecoverable ||
		kind == proto.TurnErrorUser || kind == proto.TurnErrorUsageLimit || assistantwire.UsageLimitText(text) || quotaLine.MatchString(text) ||
		sess.TurnErrorResumes || (sess.TurnErrorResetsAt != nil && !sess.TurnErrorResetsAt.IsZero()) ||
		code == proto.TurnErrorUpstreamInvalidArgument || isPermanentTurnErrorCode(code, text) ||
		assistantwire.ImageLimitErrorText(text) || assistantwire.ContextTooLongErrorText(text) || assistantwire.ToolSearchRefused(text)
	return text, permanent
}

func isPermanentTurnErrorCode(code, text string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn,
		proto.TurnErrorAuthFailed,
		proto.TurnErrorModelFallbackUnavailable,
		proto.TurnErrorImagesTooLarge,
		proto.TurnErrorContextTooLong,
		proto.TurnErrorToolSearchUnsupported,
		proto.TurnErrorCompactionSealed:
		return true
	case proto.TurnErrorModelRoute:
		return !modelretry.GatewayOrUpstreamFailure(text)
	default:
		return false
	}
}

func TransientTurnErrorCode(code string) bool {
	switch code {
	case proto.TurnErrorRateLimited, "capacity_unavailable", proto.TurnErrorUpstreamUnavailable:
		return true
	default:
		return false
	}
}

func RecoverableWorkerInterrupt(text string) bool {
	if strings.EqualFold(text, "the Antigravity CLI signed in again") {
		return true
	}
	switch text {
	case "agy acp exited (0)", "agy acp exited (SIGTERM)", "agy acp exited (SIGKILL)":
		return true
	default:
		return false
	}
}
