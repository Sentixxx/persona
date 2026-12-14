package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func formatRelayWait(d time.Duration, lang i18n.Lang) string {
	if d < time.Minute {
		secs := max(1, int(d/time.Second))
		return i18n.T(lang, "assistant-conversations.queue_wait_sec", i18n.Args{"count": secs})
	}
	mins := int(d / time.Minute)
	if mins < 60 {
		return i18n.T(lang, "assistant-conversations.queue_wait_min", i18n.Args{"count": mins})
	}
	hours := mins / 60
	rem := mins % 60
	if rem == 0 {
		return i18n.T(lang, "assistant-conversations.queue_wait_hour", i18n.Args{"count": hours})
	}
	return i18n.T(lang, "assistant-conversations.queue_wait_hour_min", i18n.Args{"hours": hours, "minutes": rem})
}

// DescribeRelayWait produces a concise localized explanation of why a queued conversation_send
// has not yet been delivered to its target conversation.
func DescribeRelayWait(lang i18n.Lang, running, starting, ownerTurn, ownerPresence, rateLimited, offline bool, queuePos, queueLen int) string {
	switch {
	case offline:
		return i18n.T(lang, "assistant-conversations.relay_wait_offline")
	case rateLimited:
		return i18n.T(lang, "assistant-conversations.relay_wait_rate_limit")
	case ownerTurn:
		return i18n.T(lang, "assistant-conversations.relay_wait_owner_turn")
	case running || starting:
		if queueLen > 1 && queuePos > 1 {
			return i18n.T(lang, "assistant-conversations.relay_wait_running_pos", i18n.Args{"pos": queuePos, "total": queueLen})
		}
		return i18n.T(lang, "assistant-conversations.relay_wait_running")
	case ownerPresence:
		return i18n.T(lang, "assistant-conversations.relay_wait_owner_presence")
	case queueLen > 1 && queuePos > 1:
		return i18n.T(lang, "assistant-conversations.relay_wait_queued_pos", i18n.Args{"pos": queuePos, "total": queueLen})
	default:
		return i18n.T(lang, "assistant-conversations.relay_wait_default")
	}
}

// WakePhase is the delivery evidence available for a supervisor's reminder.
type WakePhase struct{ code string }

func WakeQueued() WakePhase     { return WakePhase{"queued"} }
func WakeConfirming() WakePhase { return WakePhase{"pending_confirmation"} }
func WakeDelivered() WakePhase  { return WakePhase{"delivered"} }

func (p WakePhase) MarshalText() ([]byte, error) { return []byte(p.code), nil }

func (p *WakePhase) UnmarshalText(data []byte) error {
	switch string(data) {
	case WakeQueued().code:
		*p = WakeQueued()
	case WakeDelivered().code:
		*p = WakeDelivered()
	default:
		*p = WakeConfirming()
	}
	return nil
}

func (p WakePhase) Detail(lang i18n.Lang, age time.Duration, recipient, blocker, taskDetail string) string {
	key := "assistant-conversations.stuck_wake_confirming"
	switch p {
	case WakeQueued():
		key = "assistant-conversations.stuck_wake_queued"
	case WakeDelivered():
		key = "assistant-conversations.stuck_wake_delivered"
	}
	return i18n.T(lang, key, i18n.Args{
		"waited":     formatRelayWait(age, lang),
		"supervisor": recipient, "reason": blocker, "detail": taskDetail,
	})
}
