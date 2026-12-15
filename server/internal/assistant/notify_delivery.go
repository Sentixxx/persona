package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) claimNotifyQuote(ctx context.Context, machine, session, quote string, now time.Time) string {
	quote = strings.Join(strings.Fields(quote), " ")
	if machine == "" || session == "" || utf8.RuneCountInString(quote) < urgentQuoteMin {
		return assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	var history struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": urgentQuoteTurns}, &history); err != nil {
		return assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	for _, item := range slices.Backward(history.Items) {
		if item.Queued || item.TS.IsZero() || item.TS.After(now) || !ownerWrote([]proto.Item{item}, quote, now) {
			continue
		}
		raw, _ := json.Marshal([]any{machine, session, item.Seq, item.TS.UTC(), item.Text})
		digest := sha256.Sum256(raw)
		token := hex.EncodeToString(digest[:])
		s.notifs.mu.Lock()
		defer s.notifs.mu.Unlock()
		const key = "assistant.notify_owner_quotes"
		store := s.store()
		if store == nil {
			return assistantwire.PushHeldDecisionGateQuoteUnverified
		}
		type quoteClaim struct {
			Key string    `json:"key"`
			At  time.Time `json:"at"`
		}
		var claims []quoteClaim
		if _, err := store.Setting(ctx, key, &claims); err != nil {
			return assistantwire.PushHeldDecisionGateQuoteUnverified
		}
		active := claims[:0]
		for _, claim := range claims {
			if claim.Key == token {
				return assistantwire.PushHeldDecisionGateQuoteUsed
			}
			if now.Sub(claim.At) <= urgentQuoteWindow {
				active = append(active, claim)
			}
		}
		if len(active) >= 200 {
			return assistantwire.PushHeldDecisionGateQuoteUnverified
		}
		claims = append(active, quoteClaim{token, now.UTC()})
		if err := store.PutSetting(ctx, key, claims); err != nil {
			return assistantwire.PushHeldDecisionGateQuoteUnverified
		}
		return ""
	}
	return assistantwire.PushHeldDecisionGateQuoteUnverified
}

func (s *Service) notifyGate(ctx context.Context, machine, session, level, quote string) (assistantwire.PushGateClass, string) {
	if level == assistantwire.LevelP2 {
		return assistantwire.PushGateSilent, assistantwire.PushHeldDecisionGate
	}
	if level == assistantwire.LevelP0 {
		return assistantwire.PushGateUrgent, ""
	}
	if task, ok := s.scheduledRoundOf(ctx, machine, session); ok && task.ownerSubscribed() {
		return assistantwire.PushGateSubscribed, ""
	}
	if strings.TrimSpace(quote) != "" && !s.quietModeOn(ctx) {
		if reason := s.claimNotifyQuote(ctx, machine, session, quote, time.Now()); reason != "" {
			return assistantwire.PushGateSilent, reason
		}
		return assistantwire.PushGateSubscribed, ""
	}
	return assistantwire.PushGateSilent, assistantwire.PushHeldDecisionGate
}

func (s *Service) phoneNotifyHeld(ctx context.Context, machine, session, space, level, quote string) string {
	level = cappedLevel(NotifyPush, level, s.trackPushCap(ctx, session))
	if !s.quietModeOn(ctx) {
		_, reason := s.notifyGate(ctx, machine, session, level, quote)
		return reason
	}
	if level == "" {
		level = assistantwire.LevelP1
		if s.isMain(ctx, session) {
			level = assistantwire.LevelP0
		}
	}
	if attention := s.attentionNow(ctx); attention.Active() {
		decision := assistantwire.DecideAttention(attention, assistantwire.AttentionPush{
			Level: level, Track: space, MachineID: machine, SessionID: session,
		})
		if decision.Hold {
			return decision.Reason
		}
	}
	if s.hello(ctx).QuietPush && level != assistantwire.LevelP0 {
		if level == assistantwire.LevelP2 {
			return "ln_p2_silent"
		}
		return "ln_p1_held"
	}
	return ""
}

func gateText(lang i18n.Lang, reason string, phone bool) string {
	key := "decision_gate_notice"
	if phone {
		key = "phone_notify_decision_gate"
	}
	switch reason {
	case assistantwire.PushHeldDecisionGateQuoteUsed:
		key = "decision_gate_quote_used"
		if phone {
			key = "phone_notify_quote_used"
		}
	case assistantwire.PushHeldDecisionGateQuoteUnverified:
		key = "decision_gate_quote_unverified"
		if phone {
			key = "phone_notify_quote_unverified"
		}
	case assistantwire.PushHeldDecisionGate:
	default:
		key = "phone_notify_ln_held"
	}
	return i18n.T(lang, "assistant-notify."+key)
}

func notifySuppressesCopies(res NotifyResult) bool {
	return res.Held || res.Reason == "muted" || res.Reason == "ln_notify_cooldown_10m"
}

// Where a notify_user notice went, from the hub's answer (assistantwire.NotifyResult): the tool tells the model so it
// never assumes the user was alerted when nobody was (#8138), and the north star counts the notice as an interruption
// only when a device took it (north_star.go).

// Why no device took a notify_user notice when it was made (the work event's "missed", the readout's notify_missed).
const (
	missedNoDevice = "no_device" // no phone, computer or browser could take it
	missedFiltered = "filtered"  // every device that could turned it off
	missedKept     = "kept"      // only offline devices keep it for their next connection
	missedHeld     = "held"      // low-distraction mode kept it for the briefing, and no connected device took it
	missedHubAway  = "hub_away"  // the hub was away: the manager's outbox keeps it until the hub is back
)

// notifyMissed is why no device took the notice res answers for, "" when one did or the hub did not say (a hub before
// it reported devices: counted as before, an interruption).
func notifyMissed(res NotifyResult) string {
	switch {
	case res.Queued:
		return missedHubAway
	case res.Devices != nil && *res.Devices > 0:
		return ""
	case res.Reason == "muted" || res.Reason == "ln_notify_cooldown_10m":
		return res.Reason
	case res.Devices == nil:
		return ""
	case res.Held:
		return missedHeld
	case res.Kept > 0:
		return missedKept
	case res.Reason == missedFiltered:
		return missedFiltered
	}
	return missedNoDevice
}

// notifyAnswerText is notify_user's result for the model, in the user's language l: sent to how many devices, held for
// the briefing, kept until a device or the hub is back, or received by nothing, and then where its copies to the chat
// channels went (copies, channels_copies.go). A hub that does not report devices keeps the old answer.
func notifyAnswerText(l i18n.Lang, res NotifyResult, copies []pushCopy) string {
	text := notifyDeliveryText(l, res, copies)
	if !res.Held && res.GradingBasis == assistantwire.GradingBasisScheduledBriefing {
		text += " (push_grading=" + res.GradingBasis + ")"
	}
	return text
}

func notifyDeliveryText(l i18n.Lang, res NotifyResult, copies []pushCopy) string {
	copies = slices.DeleteFunc(slices.Clone(copies), func(c pushCopy) bool { return c.state == copySkipped }) // a channel this hub does not have is not mentioned
	if len(copies) == 0 {
		return notifyDevicesText(l, res)
	}
	// A copy went to a chat channel (#8268): the devices part no longer says the user was not alerted, since the copy
	// may well have reached them; it says so only when no device took it and every copy failed too.
	var lead string
	switch {
	case res.Queued:
		lead = i18n.T(l, "assistant-notify.hub_away_copied")
	case notifySuppressesCopies(res), res.Devices == nil, *res.Devices > 0:
		lead = notifyDevicesText(l, res)
	case res.Kept > 0:
		lead = i18n.T(l, "assistant-notify.kept_copied", i18n.Args{"count": res.Kept})
	case res.Reason == missedFiltered:
		lead = i18n.T(l, "assistant-notify.filtered_copied")
	default:
		lead = i18n.T(l, "assistant-notify.no_device_copied")
	}
	out, reached := lead, false
	for _, c := range copies {
		name := c.name
		if c.channel == channel.Feishu {
			name = i18n.T(l, "assistant-channels_runs.feishu")
		}
		key := "assistant-notify.copy_pending"
		switch c.state {
		case copySent:
			key = "assistant-notify.copy_sent"
		case copyFailed:
			key = "assistant-notify.copy_failed"
		}
		out = i18n.T(l, "assistant-notify.then", i18n.Args{"first": out, "second": i18n.T(l, key, i18n.Args{"name": name})})
		reached = reached || c.state != copyFailed
	}
	if !reached && notifyMissed(res) != "" {
		out = i18n.T(l, "assistant-notify.then", i18n.Args{"first": out, "second": i18n.T(l, "assistant-notify.not_alerted")})
	}
	return out
}

// notifyDevicesText is notify_user's answer about the devices alone: what it says when no copy went to a chat channel.
func notifyDevicesText(l i18n.Lang, res NotifyResult) string {
	switch {
	case res.Queued:
		return i18n.T(l, "assistant-notify.hub_away_notice")
	case res.Reason == "muted":
		return i18n.T(l, "assistant-notify.muted_notice")
	case res.Reason == "ln_notify_cooldown_10m":
		return i18n.T(l, "assistant-notify.cooldown_notice")
	case res.Held:
		switch res.Reason {
		case assistantwire.PushHeldDecisionGate, assistantwire.PushHeldDecisionGateQuoteUsed, assistantwire.PushHeldDecisionGateQuoteUnverified:
			return gateText(l, res.Reason, false)
		}
		// ln mode kept it off the phone (a non-main conversation's ordinary notice): say so, so the model does not
		// believe the user was alerted.
		return i18n.T(l, "assistant-notify.ln_held_notice")
	case res.Devices == nil:
		return i18n.T(l, "assistant-notify.dispatched_notice")
	case *res.Devices > 0:
		return i18n.T(l, "assistant-notify.sent_notice", i18n.Args{"count": *res.Devices})
	case res.Kept > 0:
		return i18n.T(l, "assistant-notify.kept_notice", i18n.Args{"count": res.Kept})
	case res.Reason == missedFiltered:
		return i18n.T(l, "assistant-notify.filtered_notice")
	}
	return i18n.T(l, "assistant-notify.no_device_notice")
}
