package ai

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// MessagesClaudeModel reports whether model identifies a Claude-family model whose Messages API accepts
// Anthropic thinking controls (thinking.disabled, or the model-specific sonnet-5-5 / low-effort fallback).
func MessagesClaudeModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	if strings.Contains(m, "sonnet-5-5") || messagesThinkingDisabledUnsupported(m) {
		return true
	}
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m == "claude" || strings.HasPrefix(m, "claude-") || strings.HasPrefix(m, "claude_") ||
		strings.Contains(m, ".claude-") || strings.Contains(m, ".claude_")
}

// MessagesLowestEffort returns the weakest valid Messages output_config.effort level present in efforts,
// or "" when none of low/medium/high/xhigh/max is listed.
func MessagesLowestEffort(efforts []string) string {
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		for _, candidate := range efforts {
			if strings.EqualFold(strings.TrimSpace(candidate), level) {
				return level
			}
		}
	}
	return ""
}

// ProviderModelCapabilities returns the declared thinking levels (AllEfforts when present, else Efforts) and
// explicit NoEffort flag for model from the provider's catalog. An unlisted model or empty list means unknown.
func ProviderModelCapabilities(models []proto.ProviderModel, model string) (efforts []string, noEffort bool) {
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return nil, true
		}
		if len(candidate.AllEfforts) > 0 {
			return slices.Clone(candidate.AllEfforts), false
		}
		if len(candidate.Efforts) > 0 {
			return slices.Clone(candidate.Efforts), false
		}
		return nil, false
	}
	return nil, false
}

// MessagesEffortForModel applies the provider's declared model capabilities on the Messages API.
// Three capability states apply when thinking-off is requested:
//  1. NoEffort == true: omit thinking and output_config.
//  2. Declared efforts non-empty: Claude models and models whose declared catalog explicitly lists off/none/disabled
//     preserve "off" (thinking.disabled, or Claude's model-specific fallback); other non-Claude models degrade to the
//     lowest declared Messages-supported level rather than thinking.disabled.
//  3. Unknown catalog (unlisted model or empty efforts with !NoEffort): preserve the requested effort so "off" sends
//     thinking.disabled and relies on the HTTP 400 strip-and-retry cache if a gateway rejects it.
func MessagesEffortForModel(models []proto.ProviderModel, model, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ""
	}
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return ""
		}
		levels := candidate.Efforts
		if len(candidate.AllEfforts) > 0 {
			levels = candidate.AllEfforts
		}
		if len(levels) == 0 {
			return effort
		}
		if ChatNoThinking(effort) {
			if MessagesClaudeModel(model) || slices.ContainsFunc(levels, ChatNoThinking) {
				return effort
			}
			return MessagesLowestEffort(levels)
		}
		if slices.ContainsFunc(levels, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(effort)) }) {
			return effort
		}
		return ""
	}
	return effort
}

// ChatEffortForModel applies the provider's declared model capabilities without treating an empty list as a
// declaration of "no efforts" (empty currently means unknown). NoEffort is explicit and always wins. AllEfforts is
// the direct API's complete list when present; older Efforts-only entries keep off as a separate control.
func ChatEffortForModel(models []proto.ProviderModel, model, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ""
	}
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return ""
		}
		levels, direct := candidate.Efforts, len(candidate.AllEfforts) > 0
		if direct {
			levels = candidate.AllEfforts
		}
		if len(levels) == 0 {
			return effort
		}
		if ChatNoThinking(effort) {
			if !direct || slices.ContainsFunc(levels, ChatNoThinking) {
				return effort
			}
			return ""
		}
		if slices.ContainsFunc(levels, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), effort) }) {
			return effort
		}
		return ""
	}
	return effort
}
