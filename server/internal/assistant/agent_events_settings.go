package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The agent event limits in persona_settings (agent_events.go): each a whole number within its bounds.
const (
	agentEventRunesKey    = "assistant.agent_event_runes"
	agentBriefRunesKey    = "assistant.agent_brief_runes"
	agentEventBatchMaxKey = "assistant.agent_event_batch_max"
)

// agentEventLimit is one limit's bounds, its value now, and where it is kept.
type agentEventLimit struct {
	lo, hi int
	now    func(agentEventLimits) int
	field  func(*Settings) **int
}

var agentEventLimitsByKey = map[string]agentEventLimit{
	agentEventRunesKey: {agentevent.MinEventRunes, agentevent.MaxEventRunes,
		func(l agentEventLimits) int { return l.event }, func(v *Settings) **int { return &v.AgentEventRunes }},
	agentBriefRunesKey: {agentevent.MinBriefRunes, agentevent.MaxBriefRunes,
		func(l agentEventLimits) int { return l.brief }, func(v *Settings) **int { return &v.AgentBriefRunes }},
	agentEventBatchMaxKey: {agentevent.MinBatchMax, agentevent.MaxBatchMax,
		func(l agentEventLimits) int { return l.batch }, func(v *Settings) **int { return &v.AgentEventBatchMax }},
}

// agentEventLimitSetter is the persona_settings setter of the limit kept under key. A value out of bounds is refused,
// not clamped: the owner sees what was asked for is not what would be kept.
func (s *Service) agentEventLimitSetter(key string) func(context.Context, json.RawMessage) (*ownChange, error) {
	lim := agentEventLimitsByKey[key]
	return func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
		var n *int
		if err := json.Unmarshal(raw, &n); err != nil || n == nil || *n < lim.lo || *n > lim.hi {
			return nil, i18n.Err("assistant-agent_events.bad_limit", i18n.Args{"min": lim.lo, "max": lim.hi})
		}
		value := *n
		before := lim.now(s.agentEventLimits(ctx))
		if value == before {
			return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-agent_events.limit_unchanged", i18n.Args{"setting": key})}, nil
		}
		if s.store() == nil {
			return nil, errors.New("no database on this hub")
		}
		return &ownChange{cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-agent_events.change_limit", i18n.Args{
				"setting": i18n.T(l, "assistant-settings_tool."+settingTitles[key]), "before": before, "after": value})
		}, apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { *lim.field(v) = &value; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return i18n.T(s.lang(ctx), "assistant-agent_events.limit_saved", i18n.Args{"setting": key, "value": value}), nil
		}}, nil
	}
}
