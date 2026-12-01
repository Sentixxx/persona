package sessiontree

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClassifyTurnError maps structured turn error metadata and error text onto retryable vs non-retryable.
// Retryable: 429, 5xx, overloaded, transient upstream failures.
// Non-retryable: auth (401/403), quota/usage limits, invalid model, and client 4xx errors.
func ClassifyTurnError(turnErr, kind, code string) proto.SessionTreeErrorClass {
	msg := strings.TrimSpace(turnErr)
	k := strings.ToLower(strings.TrimSpace(kind))
	c := strings.ToLower(strings.TrimSpace(code))
	if msg == "" && k == "" && c == "" {
		return proto.SessionTreeErrorNone
	}
	// Explicit non-retryable codes and kinds win first.
	switch k {
	case proto.TurnErrorUsageLimit, proto.TurnErrorUser, proto.TurnErrorStopped:
		return proto.SessionTreeErrorNonRetryable
	}
	switch c {
	case proto.TurnErrorImagesTooLarge, proto.TurnErrorModelFallbackUnavailable:
		return proto.SessionTreeErrorNonRetryable
	}
	low := strings.ToLower(msg + " " + c + " " + k)
	for _, needle := range []string{
		"invalid_api_key", "invalid api key", "authentication", "unauthorized", "forbidden",
		"401", "403", "insufficient_quota", "quota exceeded", "billing", "credit balance",
		"model_not_found", "invalid_model", "invalid model", "does not exist", "unknown model",
		"bad request", "unprocessable", "400 ", "404 ", "422 ", "status 400", "status 404", "status 422",
	} {
		if strings.Contains(low, needle) {
			return proto.SessionTreeErrorNonRetryable
		}
	}
	if modelretry.AccountExhausted(msg) || modelretry.Permanent(msg) {
		return proto.SessionTreeErrorNonRetryable
	}
	if k == proto.TurnErrorTransient {
		return proto.SessionTreeErrorRetryable
	}
	if modelretry.Temporary(msg) || modelretry.UpstreamServerError(msg) {
		return proto.SessionTreeErrorRetryable
	}
	for _, needle := range []string{
		"429", "rate limit", "rate_limit", "too many requests", "overloaded", "overloaded_error",
		"500", "502", "503", "504", "529", "service unavailable", "bad gateway", "gateway timeout",
		"internal server error", "temporarily unavailable", "try again later",
	} {
		if strings.Contains(low, needle) {
			return proto.SessionTreeErrorRetryable
		}
	}
	// Unknown structured turn errors fail fast to 'error' instead of retrying blindly.
	return proto.SessionTreeErrorNonRetryable
}

// RetryDelay returns the bounded backoff duration for 1-based retry attempt number (1 => 15s, 2 => 45s by default).
func RetryDelay(attempt int, cfg proto.SessionTreeRuntimeConfig) time.Duration {
	norm := NormalizeRuntimeConfig(cfg)
	if len(norm.RetryBackoffSeconds) == 0 {
		return 15 * time.Second
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(norm.RetryBackoffSeconds) {
		idx = len(norm.RetryBackoffSeconds) - 1
	}
	return time.Duration(norm.RetryBackoffSeconds[idx]) * time.Second
}

// NextErrorTransition evaluates a structured turn error for node and computes the exact next state,
// bounded backoff schedule, retry anchor update, and whether to emit the single final-failure parent event.
//
// Callers MUST invoke this before marking a turn done so an errored turn never flashes 'done'.
// Passing the same non-empty retry anchor returns NoOp=true so old transcript errors never re-trigger.
func NextErrorTransition(node proto.SessionTreeNode, anchor, turnErr, kind, code string, cfg proto.SessionTreeRuntimeConfig, now time.Time) proto.SessionTreeErrorDecision {
	norm := NormalizeRuntimeConfig(cfg)
	class := ClassifyTurnError(turnErr, kind, code)
	if class == proto.SessionTreeErrorNone {
		return proto.SessionTreeErrorDecision{Class: proto.SessionTreeErrorNone, NoOp: true}
	}
	cleanAnchor := strings.TrimSpace(anchor)
	if cleanAnchor != "" && cleanAnchor == strings.TrimSpace(node.RetryAnchor) {
		return proto.SessionTreeErrorDecision{
			NoOp:        true,
			Class:       class,
			NextState:   node.State,
			RetryCount:  node.RetryCount,
			RetryAfter:  node.RetryAfter,
			RetryAnchor: node.RetryAnchor,
		}
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if class == proto.SessionTreeErrorRetryable && node.RetryCount < norm.MaxRetries {
		nextAttempt := node.RetryCount + 1
		delay := RetryDelay(nextAttempt, norm)
		return proto.SessionTreeErrorDecision{
			Class:       class,
			NextState:   proto.SessionTreeStateRetrying,
			RetryCount:  nextAttempt,
			RetryAfter:  ts.Add(delay),
			RetryAnchor: cleanAnchor,
		}
	}
	suggestion := finalFailureSuggestion(node, class, turnErr, kind, code)
	return proto.SessionTreeErrorDecision{
		Class:           class,
		NextState:       proto.SessionTreeStateError,
		RetryCount:      node.RetryCount,
		RetryAnchor:     cleanAnchor,
		EmitParentEvent: !node.FinalFailureNotified,
		Suggestion:      suggestion,
	}
}

func finalFailureSuggestion(node proto.SessionTreeNode, class proto.SessionTreeErrorClass, turnErr, kind, code string) string {
	pool := cmp.Or(strings.TrimSpace(node.DefaultPool), "default")
	reason := strings.TrimSpace(turnErr)
	if len(reason) > 160 {
		reason = reason[:160] + "..."
	}
	if class == proto.SessionTreeErrorRetryable {
		return fmt.Sprintf("Child %s failed after bounded retries on pool %q (%s). Consider retrying on another execution pool or runtime.",
			node.EntityRef(), pool, cmp.Or(reason, kind, code, "transient upstream error"))
	}
	return fmt.Sprintf("Child %s hit a non-retryable turn error on pool %q (%s). Consider switching to another execution pool or runtime.",
		node.EntityRef(), pool, cmp.Or(reason, kind, code, "non-retryable error"))
}
