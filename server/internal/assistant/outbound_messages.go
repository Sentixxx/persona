package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const outboundIdentityKey = "assistant.outbound_identity"

// outboundChatTitleTimeout bounds the best-effort read-only chat title lookup
// before showing a manual message_send approval card. It is a variable so tests
// can tighten it for deterministic timeout fallback verification.
var (
	outboundChatTitleTimeout = 1500 * time.Millisecond
	outboundPrepareWait      = 10 * time.Second
)

var (
	errOutboundAuditUnrecorded  = errors.New("message not sent: cannot persist audit")
	errOutboundAlreadyAttempted = errors.New("this message was already attempted; inspect its audit and destination before a manual retry")
	errOutboundSendRefused      = errors.New("message not sent")
	errOutboundSendUnavailable  = errors.New("selected sender is unavailable")
)

// MessageAuthorization is deliberately separate from a computer/directory grant:
// a repository's "send" permission must never authorize an unrelated chat message.
type MessageAuthorization struct {
	Delegation *agentCommunicationScope `json:"delegation,omitempty"`
	Channel    string                   `json:"channel"`
	Target     string                   `json:"target"` // empty explicitly means every chat in this channel
	Scenario   string                   `json:"scenario"`
	Identity   string                   `json:"identity"`
}

func validMessageIdentity(identity string) bool { return identity == "bot" || identity == "user" }

func messageScopeText(l i18n.Lang, scope MessageAuthorization) string {
	if delegated := scope.Delegation; delegated != nil {
		return i18n.T(l, "assistant-agent_communication.scope", i18n.Args{
			"agent": delegated.MachineID + "/" + delegated.SessionID, "task": delegated.TodoID,
			"recipients": strings.Join(delegated.Recipients, ", "), "topic": delegated.Topic,
			"deadline": delegated.ExpiresAt.UTC().Format(time.RFC3339), "identity": scope.Channel + "/" + scope.Identity,
			"groups": fmt.Sprint(delegated.AllowGroups), "everyone": fmt.Sprint(delegated.AllowEveryone),
		})
	}
	target := scope.Target
	if target == "" {
		target = i18n.T(l, "assistant-outbound.all_chats")
	}
	return i18n.T(l, "assistant-outbound.scope_confirm", i18n.Args{
		"channel": scope.Channel, "target": target,
		"scenario": i18n.T(l, "assistant-outbound."+scope.Scenario),
		"identity": i18n.T(l, "assistant-outbound."+scope.Identity),
	})
}

func checkMessageAuthorization(g StandingAuthorization) error {
	m := g.Messages
	if m.Delegation != nil {
		return checkAgentCommunicationAuthorization(g)
	}
	if m.Channel != "larkcli" || !validMessageIdentity(m.Identity) ||
		!slices.Contains([]string{"inbox_reply", "assistant_message"}, m.Scenario) ||
		(m.Target != "" && !validMessageChat(m.Target)) {
		return errors.New("message scope needs channel larkcli, an exact oc_ chat (or empty for all chats), scenario inbox_reply or assistant_message, and identity bot or user")
	}
	if g.MachineID != "" || g.Directory != "" || len(g.Actions) != 1 || g.Actions[0] != "send" ||
		len(g.Conditions) != 0 || !g.Reversible {
		return errors.New("message grants must be reversible, contain only send, and have no computer, directory or unverified conditions")
	}
	return nil
}

func validMessageChat(target string) bool {
	if !strings.HasPrefix(target, "oc_") || len(target) < 4 || len(target) > 200 {
		return false
	}
	for _, ch := range target[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_') {
			return false
		}
	}
	return true
}

func (s *Service) outboundIdentity(ctx context.Context) (string, error) {
	identity := "bot" // the existing lark-cli sender; other connectors keep their own defaults
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, outboundIdentityKey, &identity); err != nil {
			return "", err
		}
	}
	if !validMessageIdentity(identity) {
		return "", errors.New("invalid stored outward-message identity")
	}
	return identity, nil
}

func (s *Service) setOutboundIdentity(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var identity string
	if json.Unmarshal(raw, &identity) != nil || !validMessageIdentity(identity) {
		return nil, errors.New("identity must be bot or user")
	}
	before, err := s.outboundIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if before == identity {
		return &ownChange{summary: "Outward-message identity is unchanged."}, nil
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-outbound.identity_change", i18n.Args{"identity": i18n.T(l, "assistant-outbound."+identity)})
	}, apply: func(ctx context.Context) (string, error) {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.store() == nil {
			return "", errors.New("outward messages need persistent settings")
		}
		if err := s.store().PutSetting(ctx, outboundIdentityKey, identity); err != nil {
			return "", err
		}
		return identity, nil
	}}, nil
}

func (s *Service) messageGrant(ctx context.Context, channel, target, scenario, identity string) (*StandingAuthorization, error) {
	if channel != "larkcli" || !validMessageChat(target) {
		return nil, nil
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Authorizations {
		m := g.Messages
		if m != nil && m.Delegation == nil && g.ID != "" && !g.GrantedAt.IsZero() && checkStandingGrant(g) == nil && m.Channel == channel && m.Scenario == scenario &&
			m.Identity == identity && (m.Target == "" || m.Target == target) {
			return &g, nil
		}
	}
	return nil, nil
}

type outboundApproval struct {
	Recipient                                                                                                   string
	delegated                                                                                                   *StandingAuthorization
	ID, Kind, Surface, Scenario, Identity, Machine, Session, Thread, EditedFrom, SelectedSender, Decision, Todo string
}
type outboundApprovalKey struct{}

type outboundAuditStore interface {
	RecordSentAsUser(context.Context, db.SentAsUser) (int64, error)
	SetSentAsUserOutcome(context.Context, int64, string) error
	ClaimSend(context.Context, string, string, string) (string, error)
	SettleSend(context.Context, string, string) error
}

type outboundAuditResultStore interface {
	SetSentAsUserResult(context.Context, int64, string, string) error
}

type outboundAuditSettlementStore interface {
	SetSentAsUserSettlement(context.Context, int64, string, string, string, map[string]string) error
}

type outboundSendStateStore interface {
	SendState(context.Context, string) (string, error)
}

func (s *Service) userDirectSendState(ctx context.Context, sendID string) (string, error) {
	if sendID == "" {
		return "", nil
	}
	st, ok := s.store().(outboundSendStateStore)
	if !ok {
		return "", nil
	}
	return st.SendState(ctx, "inbox:"+sendID)
}

type outboundSendSettlement struct {
	already          bool
	messageRef       string
	recallAction     string
	target           map[string]string
	auditOutcome     string
	releaseSendClaim bool
}

func outboundAuditText(s string) string {
	if s == "" {
		return ""
	}
	clean := strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	raw, _ := json.Marshal(map[string]string{"text": clean})
	return proto.WrittenText(raw, connector.SentTextMost)
}

// Persist the complete attempt before contacting the transport. An unavailable
// audit store stops an automatic send, rather than silently losing its evidence.
func (s *Service) auditedMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (bool, string, error)) (bool, error) {
	return s.auditedOutboundMessage(ctx, source, target, text, sendID, a, func() (outboundSendSettlement, error) {
		already, ref, err := send()
		return outboundSendSettlement{already: already, messageRef: ref}, err
	})
}

func (s *Service) auditedOutboundMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (outboundSendSettlement, error)) (bool, error) {
	st, ok := s.store().(outboundAuditStore)
	if !ok {
		return false, errOutboundAuditUnrecorded
	}
	attempt := "outbound-audit:" + sendID
	if a.Kind == "user_direct" {
		// Share the exact sent_messages claim namespace with extmgr.sendInboxOnce
		// so direct /reply retries switching between selected_sender=="" and
		// selected_sender!="" cannot double-send after an uncertain outcome.
		attempt = "inbox:" + sendID
	}
	state, err := st.ClaimSend(ctx, attempt, a.Machine, a.Session)
	if err != nil {
		return false, fmt.Errorf("%w: claim attempt: %w", errOutboundAuditUnrecorded, err)
	}
	if state != "" {
		if a.Kind == "user_direct" {
			if state == db.SendStateDelivered {
				return true, nil
			}
			return false, unknownSuggestionReply()
		}
		return false, errOutboundAlreadyAttempted
	}
	marshal := func(v any) json.RawMessage { raw, _ := json.Marshal(v); return raw }
	var through map[string]string
	if a.Kind == "user_direct" {
		through = map[string]string{
			"kind":            "user_direct",
			"surface":         a.Surface,
			"selected_sender": a.SelectedSender,
			"outcome":         "pending",
		}
	} else {
		through = map[string]string{"kind": a.Kind, "authorization_id": a.ID, "scenario": a.Scenario, "outcome": "pending"}
		if a.Kind == "card" {
			through["interaction_id"] = a.ID
			if a.SelectedSender != "" {
				through["selected_sender"] = a.SelectedSender
			}
			if editedFrom := outboundAuditText(a.EditedFrom); editedFrom != "" {
				through["edited_from"] = editedFrom
			}
		} else if a.Kind == outboundApprovalCompositeOneShot {
			if a.Decision != "" {
				through["decision_id"] = a.Decision
			}
			if a.Todo != "" {
				through["todo_id"] = a.Todo
			}
			if a.SelectedSender != "" {
				through["selected_sender"] = a.SelectedSender
			}
		}
	}
	targetMeta := map[string]string{"chat": target, "identity": a.Identity}
	if a.Recipient != "" && a.Recipient != target {
		targetMeta["recipient"] = a.Recipient
	}
	if a.delegated != nil {
		through["selected_sender"] = a.SelectedSender
		through["todo_id"] = a.Todo
		through["topic"] = a.delegated.Messages.Delegation.Topic
	}
	if a.Thread != "" {
		targetMeta["thread"] = a.Thread
	}
	if a.SelectedSender != "" {
		targetMeta["connector"] = source
	}
	id, err := st.RecordSentAsUser(ctx, db.SentAsUser{Connector: source, Action: "message_send",
		Text:       outboundAuditText(text),
		Summary:    clipRunesTo(oneLine(text), 300),
		Target:     marshal(targetMeta),
		Origin:     marshal(map[string]string{"machine_id": a.Machine, "session_id": a.Session}),
		LetThrough: marshal(through)})
	if err != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = st.SettleSend(relCtx, attempt, "") // no transport call happened
		relCancel()
		return false, fmt.Errorf("%w: %w", errOutboundAuditUnrecorded, err)
	}
	if a.Kind != "user_direct" {
		if gateErr := s.checkApprovedOutbound(ctx, a, text); gateErr != nil {
			relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if ss, ok := st.(outboundAuditSettlementStore); ok {
				_ = ss.SetSentAsUserSettlement(relCtx, id, "refused", "", "", nil)
			} else if rs, ok := st.(outboundAuditResultStore); ok {
				_ = rs.SetSentAsUserResult(relCtx, id, "refused", "")
			} else {
				_ = st.SetSentAsUserOutcome(relCtx, id, "refused")
			}
			_ = st.SettleSend(relCtx, attempt, "") // no transport call happened
			relCancel()
			return false, gateErr
		}
	}
	settled, err := send()
	outcome := "sent"
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if err != nil {
		outcome = "failed_or_unknown"
		if settled.auditOutcome != "" {
			outcome = settled.auditOutcome
		}
	} else {
		if settled.already {
			outcome = "already_delivered"
		}
		ref = proto.CleanMessageRef(settled.messageRef)
		recallAction = settled.recallAction
		targetMerge = settled.target
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var saveErr error
	if ss, ok := st.(outboundAuditSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, id, outcome, ref, recallAction, targetMerge)
	} else if rs, ok := st.(outboundAuditResultStore); ok {
		saveErr = rs.SetSentAsUserResult(saveCtx, id, outcome, ref)
	} else {
		saveErr = st.SetSentAsUserOutcome(saveCtx, id, outcome)
	}
	if saveErr != nil {
		_ = st.SettleSend(saveCtx, attempt, db.SendStateUnknown)
		if a.Kind == "user_direct" {
			s.logf("outbound audit %d settlement failed: %v", id, saveErr)
			return false, unknownSuggestionReply()
		}
		return false, fmt.Errorf("delivery may have occurred; audit %d is pending; inspect before retrying: %w", id, saveErr)
	}
	state = db.SendStateDelivered
	if err != nil {
		if a.Kind == "user_direct" && settled.releaseSendClaim {
			state = ""
		} else {
			state = db.SendStateUnknown // even a known failure needs a deliberate, manual retry
		}
	}
	if settleErr := st.SettleSend(saveCtx, attempt, state); settleErr != nil {
		if a.Kind == "user_direct" {
			s.logf("outbound send %s settle failed (audit %d): %v", attempt, id, settleErr)
			return false, unknownSuggestionReply()
		}
		return false, fmt.Errorf("delivery may have occurred; inspect audit %d before retrying: %w", id, settleErr)
	}
	return settled.already, err
}

func messageTarget(thread string) string {
	if !strings.HasPrefix(thread, "larkcli:chat:") {
		return ""
	}
	target, _, _ := strings.Cut(strings.TrimPrefix(thread, "larkcli:chat:"), ":")
	if !validMessageChat(target) {
		return ""
	}
	return target
}

func connectorMessage(target, text string) connector.InboxReply {
	return connector.InboxReply{Thread: "larkcli:chat:" + target, Text: text}
}

// Called only after the suggestion has been persisted. Its normal version and
// send-once guards still decide whether this exact draft can be consumed.
func (s *Service) autoSendSuggestion(ctx context.Context, id string, version int) (bool, error) {
	b := &s.inbox
	b.mu.Lock()
	it := b.items[id]
	var target, machine, session, text string
	if it != nil && it.open() && it.Source == "larkcli" && it.Connector != nil && it.Connector.CanReply {
		g := currentSuggestion(it)
		if g != nil && g.Version == version && g.Kind == SuggestReply && g.Conversation == nil && !g.Handback && len(g.Changes) == 0 {
			target = messageTarget(it.Connector.Thread)
			text = g.Text
			if it.Agent != nil {
				machine, session = it.Agent.MachineID, it.Agent.SessionID
			}
		}
	}
	b.mu.Unlock()
	if target == "" {
		return false, nil
	}
	// Re-read the grant before transport if screening waited for the model.
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		return false, err
	}
	grant, err := s.messageGrant(ctx, "larkcli", target, "inbox_reply", identity)
	if err != nil || grant == nil {
		return false, err
	}
	if err := s.checkInboxOutbound(ctx, machine, session, text); err != nil {
		return false, err
	}
	if s.outboundPrivacyNeedsOwner(ctx, text) {
		return false, nil // leave the existing draft and its owner approval in the Inbox
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	ctx = context.WithValue(ctx, outboundApprovalKey{}, outboundApproval{ID: grant.ID, Kind: "standing_authorization",
		Scenario: "inbox_reply", Identity: identity, Machine: machine, Session: session})
	_, err = s.actOnSuggestion(ctx, id, suggestionReq{Version: version, Action: suggestConfirm}, true)
	return true, err
}

func (s *Service) lookupOutboundChatTitle(ctx context.Context, channel, target string) string {
	if channel == "" || target == "" {
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundChatTitleTimeout)
	defer cancel()
	var res assistantwire.InboxChatTitleResult
	if err := s.appCall(lookupCtx, AppInbox, assistantwire.InboxChatTitle,
		assistantwire.InboxChatTitleParams{Source: channel, Target: target}, &res); err != nil {
		return ""
	}
	return sanitizeOutboundDisplay(res.Title, maxOutboundChatTitleRunes)
}

func formatOutboundTarget(l i18n.Lang, target, title string) string {
	title = sanitizeOutboundDisplay(title, maxOutboundChatTitleRunes)
	if title == "" || title == target {
		return target
	}
	return i18n.T(l, "assistant-outbound.target_with_name", i18n.Args{"name": title, "target": target})
}

func formatOutboundSendSummary(l i18n.Lang, channel, targetDisplay, identity string, msg parsedOutboundMessage) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-outbound.send_confirm", i18n.Args{
		"channel":  channel,
		"target":   targetDisplay,
		"identity": i18n.T(l, "assistant-outbound."+identity),
	}))
	if len(msg.mentionLabels) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_mentions", i18n.Args{
			"mentions": strings.Join(msg.mentionLabels, ", "),
		}))
	}
	b.WriteString("\n\n")
	b.WriteString(i18n.T(l, "assistant-outbound.send_body", i18n.Args{
		"text": msg.editableText,
	}))
	return b.String()
}

func isOutboundScopeChanged(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-outbound.scope_changed"
}

func isOutboundPreTransportError(err error) bool {
	if errors.Is(err, errOutboundAlreadyAttempted) || errors.Is(err, errOutboundUpgradeTransport) ||
		errors.Is(err, errOutboundAuditUnrecorded) || errors.Is(err, errOutboundSendRefused) ||
		errors.Is(err, errOutboundSendUnavailable) {
		return true
	}
	var rpcErr *rpc.Error
	return errors.As(err, &rpcErr) && (rpcErr.Code == assistantwire.CodeInboxSendUnrecorded || rpcErr.Code == assistantwire.CodeInboxSendDenied)
}

func (s *Service) prepareOutboundOptions(ctx context.Context, channel, target string, prepared parsedOutboundMessage, defaultIdentity string) []assistantwire.InboxOutboundOption {
	prepCtx, cancel := context.WithTimeout(ctx, outboundPrepareWait)
	defer cancel()
	var res assistantwire.InboxOutboundPrepareResult
	err := s.appCall(prepCtx, AppInbox, assistantwire.InboxOutboundPrepare, assistantwire.InboxOutboundPrepareParams{
		Channel:         channel,
		Target:          target,
		Text:            prepared.editableText,
		Mentions:        preparedOutboundMentions(prepared.bindings),
		DefaultIdentity: connectorwire.OutboundIdentity(defaultIdentity),
	}, &res)
	if err != nil || len(res.Options) == 0 {
		return nil
	}
	return res.Options
}

// chooseDefaultSender selects the initial DefaultSender for an approval card
// with SenderOptions. It NEVER auto-promotes DefaultSender to a personal
// ("user") identity when the preferred sender is disabled or absent, so older
// clients that omit selected_sender safely receive HTTP 400 rather than
// silently sending as the owner.
func chooseDefaultSender(options []assistantwire.InboxOutboundOption, preferredChannel, preferredIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	for _, opt := range options {
		if opt.Connector == preferredChannel && opt.OptionKey == preferredIdentity && string(opt.Identity) == preferredIdentity {
			return opt.Key
		}
	}
	if preferredIdentity == "bot" {
		for _, opt := range options {
			if opt.Identity == connectorwire.OutboundIdentityBot {
				return opt.Key
			}
		}
	}
	return ""
}

func toProtoSenderOptions(options []assistantwire.InboxOutboundOption) []proto.SenderOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitizeOutboundDisplay(opt.Label, 80),
			Detail:            sanitizeOutboundDisplay(opt.Detail, 160),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, 200),
			Hint:              sanitizeOutboundDisplay(opt.Hint, 200),
		}
	}
	return out
}

func preparedOutboundChatTitle(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) string {
	for _, opt := range options {
		if opt.Key == defaultSender {
			if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
				return title
			}
			break
		}
	}
	for _, opt := range options {
		if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
			return title
		}
	}
	return ""
}

func (s *Service) sendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, sendApproval outboundApproval) (bool, error) {
	if sendApproval.Kind != "user_direct" {
		if err := s.checkApprovedOutbound(ctx, sendApproval, sendText); err != nil {
			return false, err
		}
	}
	auditTarget := dispatchTarget
	if sendApproval.delegated != nil && chosen.ResolvedTarget != "" {
		auditTarget = chosen.ResolvedTarget
	}
	return s.auditedOutboundMessage(ctx, chosen.Connector, auditTarget, auditText, sendID, sendApproval, func() (outboundSendSettlement, error) {
		if sendApproval.Kind == assistantwire.AgentCommunicationTool {
			cfg, err := s.inboxConfigFresh(ctx)
			if err != nil || outboundTargetExcludedByVisibility(cfg.Visibility, channel, chosen.Connector, dispatchTarget, chosen.DispatchTarget, chosen.ResolvedTarget, chosen.ChatScope) {
				return outboundSendSettlement{}, errors.New("recipient excluded by visibility settings")
			}
			if err := s.checkOutbound(ctx, sendApproval.Machine, sendApproval.Session, "message_send", sendText); err != nil {
				return outboundSendSettlement{}, err
			}
			if s.outboundPrivacyNeedsOwner(ctx, sendText) {
				return outboundSendSettlement{}, errors.New("message needs separate privacy approval")
			}
			current, err := s.agentCommunicationGrant(ctx, sendApproval.Machine, sendApproval.Session, sendApproval.ID, dispatchTarget, time.Now())
			if err != nil {
				return outboundSendSettlement{}, err
			}
			if !reflect.DeepEqual(current, sendApproval.delegated) || current.Messages.Channel != chosen.Connector || current.Messages.Identity != string(chosen.Identity) {
				return outboundSendSettlement{}, errors.New("communication grant changed before delivery")
			}
		}
		var out assistantwire.InboxOutboundSendResult
		if callErr := s.appCall(ctx, AppInbox, assistantwire.InboxOutboundSend, assistantwire.InboxOutboundSendParams{
			Connector:      chosen.Connector,
			OptionKey:      chosen.OptionKey,
			RequestKey:     sendID,
			Channel:        channel,
			Target:         dispatchTarget,
			ResolvedTarget: chosen.ResolvedTarget,
			Text:           sendText,
			Mentions:       mentions,
		}, &out); callErr != nil {
			return outboundSendSettlement{}, callErr
		}
		switch out.Outcome {
		case connectorwire.OutboundOutcomeSent:
			return outboundSendSettlement{
				messageRef:   out.MessageRef,
				recallAction: out.RecallAction,
				target:       out.Target,
			}, nil
		case connectorwire.OutboundOutcomeAlreadyDelivered:
			return outboundSendSettlement{
				already:      true,
				messageRef:   out.MessageRef,
				recallAction: out.RecallAction,
				target:       out.Target,
			}, nil
		case connectorwire.OutboundOutcomeRefused:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errOutboundSendRefused
			}
			return outboundSendSettlement{}, fmt.Errorf("%w: %s", errOutboundSendRefused, reason)
		case connectorwire.OutboundOutcomeUnavailable:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errOutboundSendUnavailable
			}
			return outboundSendSettlement{}, fmt.Errorf("%w: %s", errOutboundSendUnavailable, reason)
		default:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errors.New("outbound delivery outcome is unknown")
			}
			return outboundSendSettlement{}, errors.New(reason)
		}
	})
}

func (s *Service) toolMessageSend(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	var in struct {
		Channel  string            `json:"channel"`
		Target   string            `json:"target"`
		Text     string            `json:"text"`
		Mentions []outboundMention `json:"mentions,omitempty"`
		Key      string            `json:"idempotency_key"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return "", err
	}
	if in.Channel != "larkcli" || !validMessageChat(in.Target) || strings.TrimSpace(in.Text) == "" ||
		len(in.Text) > maxOutboundMessageBytes || strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 {
		return "", errors.New("channel larkcli, an exact oc_ target, text (1–16000 bytes), and a stable idempotency_key are required")
	}
	prepared, err := prepareOutboundMessage(in.Text, in.Mentions)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prepared.wireText) == "" || len(prepared.wireText) > maxOutboundMessageBytes {
		return "", errors.New("channel larkcli, an exact oc_ target, text (1–16000 bytes), and a stable idempotency_key are required")
	}
	if s.selfPolicy(ctx, session).ConfirmOutbound || s.justMeNow(machine, session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	if err := s.checkOutbound(ctx, machine, session, "message_send", prepared.wireText); err != nil {
		return "", err
	}
	sendID := "outbound:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	// Read the default under the same lock as identity changes and the grant.
	s.standingMu.Lock()
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		s.standingMu.Unlock()
		return "", err
	}
	a := outboundApproval{Scenario: "assistant_message", Identity: identity, Machine: machine, Session: session}
	// Serialize revocation and identity changes with the final grant check and send.
	// Never hold this lock while waiting for a manual approval.
	grant, err := s.messageGrant(ctx, in.Channel, in.Target, a.Scenario, identity)
	if err != nil {
		s.standingMu.Unlock()
		return "", err
	}
	s.standingMu.Unlock()
	needsPrivacyReview := grant != nil && s.outboundPrivacyNeedsOwner(ctx, prepared.wireText)
	if grant != nil && !needsPrivacyReview {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.selfPolicy(ctx, session).ConfirmOutbound || s.justMeNow(machine, session) {
			return "", errors.New("this conversation cannot send outward messages")
		}
		a.ID, a.Kind = grant.ID, "standing_authorization"
		ctx = context.WithValue(ctx, outboundApprovalKey{}, a)
		already, err := s.connectorReply(ctx, in.Channel, connectorMessage(in.Target, prepared.wireText), sendID)
		if err != nil {
			return "", err
		}
		if already {
			return "", i18n.Err("assistant-outbound.already_delivered")
		}
		return `{"sent":true}`, nil
	}

	var (
		prepOptions []assistantwire.InboxOutboundOption
		prepLoaded  bool
	)
	if grant == nil && identity == "bot" && in.Channel == "larkcli" && validMessageChat(in.Target) {
		if _, matched := s.hasCompositeOneShot(machine, session, in.Channel, identity, in.Target, prepared.wireText); matched {
			prepOptions = s.prepareOutboundOptions(ctx, in.Channel, in.Target, prepared, identity)
			prepLoaded = true
			chosenBot, scopeOK := compositeBotOption(prepOptions, in.Target)
			if len(prepOptions) > 0 && chosenBot != nil && scopeOK {
				needsPrivacyReview = s.outboundPrivacyNeedsOwner(ctx, prepared.wireText)
				if !needsPrivacyReview {
					var (
						consumed    compositeOneShotGrant
						hasConsumed bool
					)
					s.standingMu.Lock()
					if s.selfPolicy(ctx, session).ConfirmOutbound || s.justMeNow(machine, session) {
						s.standingMu.Unlock()
						return "", errors.New("this conversation cannot send outward messages")
					}
					curIdentity, idErr := s.outboundIdentity(ctx)
					if idErr != nil {
						s.standingMu.Unlock()
						return "", idErr
					}
					if curIdentity == "bot" {
						consumed, hasConsumed = s.consumeCompositeOneShot(machine, session, in.Channel, curIdentity, in.Target, prepared.wireText)
					} else {
						identity = curIdentity
						a.Identity = curIdentity
						prepLoaded = false
					}
					s.standingMu.Unlock()
					if hasConsumed {
						sendApproval := a
						sendApproval.ID = consumed.ID
						sendApproval.Kind = outboundApprovalCompositeOneShot
						sendApproval.Decision = consumed.DecisionID
						sendApproval.Todo = consumed.TodoID
						sendApproval.Identity = "bot"
						sendApproval.SelectedSender = string(chosenBot.Key)
						dispatchTarget := chosenBot.DispatchTarget
						if dispatchTarget == "" {
							dispatchTarget = in.Target
						}
						already, sendErr := s.sendPreparedOutbound(ctx, chosenBot, in.Channel, dispatchTarget, prepared.wireText, prepared.wireText, sendID, preparedOutboundMentions(prepared.bindings), sendApproval)
						if sendErr != nil {
							return "", sendErr
						}
						if already {
							return "", i18n.Err("assistant-outbound.already_delivered")
						}
						return `{"sent":true}`, nil
					}
				}
			}
		}
	}

	if !prepLoaded {
		prepOptions = s.prepareOutboundOptions(ctx, in.Channel, in.Target, prepared, identity)
	}
	defaultSender := chooseDefaultSender(prepOptions, in.Channel, identity)
	chatTitle := preparedOutboundChatTitle(prepOptions, defaultSender)
	if chatTitle == "" {
		chatTitle = s.lookupOutboundChatTitle(ctx, in.Channel, in.Target)
	}
	lang := s.lang(ctx)
	targetDisplay := formatOutboundTarget(lang, in.Target, chatTitle)
	summary := formatOutboundSendSummary(lang, in.Channel, targetDisplay, identity, prepared)
	if needsPrivacyReview {
		summary = i18n.T(lang, "assistant-outbound.privacy_review") + "\n\n" + summary
	}
	now := time.Now().UTC()
	a.ID, a.Kind = "ix_"+randomHex(6), "card"

	var (
		applyMu      sync.Mutex
		appliedOK    bool
		applyFailure error
		declineOnce  sync.Once
	)
	recordFailure := func(err error) {
		applyMu.Lock()
		applyFailure = err
		applyMu.Unlock()
	}
	recordDecline := func(declineCtx context.Context) {
		if needsPrivacyReview {
			return
		}
		declineOnce.Do(func() {
			reset := map[string]bool{}
			if in.Channel == "larkcli" && validMessageChat(in.Target) {
				reset[in.Target] = true
			}
			for _, opt := range prepOptions {
				if opt.Connector == "larkcli" && validMessageChat(opt.DispatchTarget) {
					reset[opt.DispatchTarget] = true
				}
			}
			for target := range reset {
				// Declining any larkcli group card (even when default identity is "user")
				// resets any pending bot streak for that chat without ever learning a user rule.
				s.ownerMessageSendDecided(declineCtx, machine, session, "larkcli", target, a.Scenario, "bot", false, a.ID)
			}
		})
	}

	var suggestion *proto.RuleSuggestion
	if grant == nil && !needsPrivacyReview && ruleMessageSendEligible(in.Channel, in.Target, a.Scenario, identity) {
		botGroupDefault := len(prepOptions) == 0
		for _, opt := range prepOptions {
			if opt.Key == defaultSender && !opt.Disabled &&
				opt.Connector == "larkcli" &&
				opt.Identity == connectorwire.OutboundIdentityBot &&
				opt.ChatScope == connectorwire.OutboundChatScopeGroup &&
				(opt.DispatchTarget == "" || opt.DispatchTarget == in.Target) {
				botGroupDefault = true
				break
			}
		}
		if botGroupDefault {
			suggestion = s.messageSendRuleSuggestion(ctx, in.Channel, in.Target, a.Scenario, identity, lang)
		}
	}

	ix := proto.Interaction{
		ID:            a.ID,
		MachineID:     machine,
		SessionID:     session,
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		SessionTitle:  "Persona",
		OutwardWrite:  true,
		Private:       needsPrivacyReview,
		DecisionClass: proto.DecisionOutward,
		Summary:       summary,
		EditableText:  prepared.editableText,
		SenderOptions: toProtoSenderOptions(prepOptions),
		DefaultSender: defaultSender,
		Suggestion:    suggestion,
		CreatedAt:     now,
		ExpiresAt:     now.Add(settingCardWait),
	}
	op := approvalops.Operation{
		Replacement: machine + "\x00" + session + "\x00message_send\x00" + in.Channel + "\x00" + in.Target + "\x00" + in.Key,
		Denied:      "the owner did not approve: nothing was sent.",
		Unanswered:  "the approval was closed or unanswered before the owner decided: nothing was sent. Do not assume the owner declined and do not retry automatically.",
		Discard: func(discardCtx context.Context, status string) {
			if status == "denied" {
				recordDecline(discardCtx)
			}
		},
		Apply: func(applyCtx context.Context, res proto.Resolution) (string, error) {
			applyCtx = outboundgate.WithCaller(applyCtx, outboundgate.CallerOf(ctx))
			if s.selfPolicy(applyCtx, session).ConfirmOutbound || s.justMeNow(machine, session) {
				err := errors.New("this conversation cannot send outward messages")
				recordFailure(err)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
			}
			if !res.UserAllowed() || needsPrivacyReview && res.Remembered {
				err := errors.New("the owner did not approve: nothing was sent.")
				recordFailure(err)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
			}
			var chosen *assistantwire.InboxOutboundOption
			if len(prepOptions) == 0 {
				if res.SelectedSender != "" {
					recordFailure(errInvalidSenderSelection)
					return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
				}
			} else {
				selectedKey := res.SelectedSender
				if selectedKey == "" {
					selectedKey = defaultSender
				}
				for i := range prepOptions {
					if prepOptions[i].Key == selectedKey {
						chosen = &prepOptions[i]
						break
					}
				}
				if chosen == nil || chosen.Disabled {
					recordFailure(errInvalidSenderSelection)
					return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
				}
			}
			finalWireText := prepared.wireText
			finalEditableText := prepared.editableText
			survivingMentions := preparedOutboundMentions(prepared.bindings)
			edited := false
			if res.EditedText != "" {
				if res.Remembered || !res.PlainAllowWithEditedText() {
					recordFailure(errInvalidEditedAnswer)
					return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidEditedAnswer)
				}
				if chosen != nil && chosen.Connector != "larkcli" {
					if !utf8.ValidString(res.EditedText) {
						recordFailure(errOutboundEditedUTF8)
						return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errOutboundEditedUTF8)
					}
					if strings.TrimSpace(res.EditedText) == "" {
						recordFailure(errOutboundEditedEmpty)
						return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errOutboundEditedEmpty)
					}
					if len(res.EditedText) > maxOutboundMessageBytes {
						recordFailure(errOutboundEditedLimit)
						return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errOutboundEditedLimit)
					}
					finalEditableText = res.EditedText
					edited = finalEditableText != prepared.editableText
					if edited {
						survivingMentions = survivingOutboundMentions(res.EditedText, prepared.bindings)
					}
				} else {
					wire, changed, editErr := applyEditedOutboundText(prepared, res.EditedText)
					if editErr != nil {
						recordFailure(editErr)
						return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, editErr)
					}
					finalWireText = wire
					finalEditableText = res.EditedText
					if res.EditedText != prepared.editableText {
						survivingMentions = survivingOutboundMentions(res.EditedText, prepared.bindings)
					}
					edited = changed
				}
			}
			var (
				already        bool
				sendErr        error
				actualChannel  = in.Channel
				actualTarget   = in.Target
				actualIdentity = identity
			)
			if len(prepOptions) == 0 {
				sendApproval := a
				if edited {
					sendApproval.EditedFrom = prepared.wireText
				}
				// The owner approved the sender on this card, not a later default.
				s.standingMu.Lock()
				sendCtx := context.WithValue(applyCtx, outboundApprovalKey{}, sendApproval)
				already, sendErr = s.connectorReply(sendCtx, in.Channel, connectorMessage(in.Target, finalWireText), sendID)
				s.standingMu.Unlock()
			} else {
				if res.SelectedSender == "" {
					// An older client relying on the card's default must fail closed if the
					// owner's default outward-message identity changed while the card waited.
					s.standingMu.Lock()
					curIdentity, idErr := s.outboundIdentity(applyCtx)
					s.standingMu.Unlock()
					if idErr != nil {
						recordFailure(idErr)
						return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, idErr)
					}
					if curIdentity != identity {
						staleErr := i18n.Err("assistant-outbound.scope_changed")
						recordFailure(staleErr)
						return "", fmt.Errorf("%w: %w", approvalops.ErrStale, staleErr)
					}
				}
				sendText := finalEditableText
				auditText := finalEditableText
				editedFrom := prepared.editableText
				if chosen.Connector == "larkcli" {
					sendText = finalWireText
					auditText = finalWireText
					editedFrom = prepared.wireText
				}
				sendApproval := a
				sendApproval.Identity = string(chosen.Identity)
				sendApproval.SelectedSender = string(chosen.Key)
				if edited {
					sendApproval.EditedFrom = editedFrom
				}
				// Scope both audit idempotency and transport request_key to the intent-level
				// sendID (machine, session, idempotency_key) so retrying under a different
				// sender or across standing-grant / prepare-fallback transitions can never
				// double-send or bypass SendStateUnknown.
				dispatchTarget := chosen.DispatchTarget
				if dispatchTarget == "" {
					dispatchTarget = in.Target
				}
				actualChannel = chosen.Connector
				actualTarget = dispatchTarget
				actualIdentity = string(chosen.Identity)
				already, sendErr = s.sendPreparedOutbound(applyCtx, chosen, in.Channel, dispatchTarget, sendText, auditText, sendID, survivingMentions, sendApproval)
			}
			if sendErr != nil {
				recordFailure(sendErr)
				if isOutboundScopeChanged(sendErr) {
					return "", fmt.Errorf("%w: %w", approvalops.ErrStale, sendErr)
				}
				if isOutboundPreTransportError(sendErr) {
					return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, sendErr)
				}
				return "", sendErr
			}
			if already {
				dupErr := i18n.Err("assistant-outbound.already_delivered")
				recordFailure(dupErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, dupErr)
			}
			applyMu.Lock()
			appliedOK = true
			applyMu.Unlock()
			if !needsPrivacyReview && !edited && res.EditedText == "" &&
				(chosen == nil || chosen.ChatScope == connectorwire.OutboundChatScopeGroup) {
				s.ownerMessageSendDecided(applyCtx, machine, session, actualChannel, actualTarget, a.Scenario, actualIdentity, true, ix.ID)
			}
			if edited {
				out, _ := json.Marshal(struct {
					Sent   bool   `json:"sent"`
					Edited bool   `json:"edited"`
					Text   string `json:"text"`
				}{Sent: true, Edited: true, Text: res.EditedText})
				return string(out), nil
			}
			return `{"sent":true}`, nil
		},
	}

	outcome, err := s.waitPreparedCard(ctx, ix, op)
	if outcome.Clarifying {
		return outcome.Text, nil
	}
	if err != nil {
		return "", err
	}
	applyMu.Lock()
	ok := appliedOK
	failure := applyFailure
	applyMu.Unlock()
	if ok {
		return outcome.Text, nil
	}
	if failure != nil {
		return "", failure
	}
	if strings.HasPrefix(outcome.Text, op.Denied) {
		recordDecline(ctx)
	}
	return "", errors.New(outcome.Text)
}

func validOutboundChannel(channel string) bool {
	if channel == "" || len(channel) > 64 || !utf8.ValidString(channel) || strings.TrimSpace(channel) != channel {
		return false
	}
	if strings.Contains(channel, "..") {
		return false
	}
	for i := 0; i < len(channel); i++ {
		c := channel[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func validOutboundToken(raw string, maxBytes int) bool {
	if raw == "" || len(raw) > maxBytes || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return false
	}
	if raw == "." || raw == ".." || strings.Contains(raw, "..") || strings.HasPrefix(raw, "-") {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
		switch r {
		case '/', '\\', '?', '#', '%', '*', '<', '>', '"', '\'', '`', '{', '}', '[', ']', '|', ';', '&', '$', '!':
			return false
		}
	}
	return true
}

func validOutboundTarget(target string) bool {
	if target == agentCommunicationLegacyTarget || !validOutboundToken(target, 200) {
		return false
	}
	if strings.HasPrefix(target, "oc_") {
		return validMessageChat(target)
	}
	return true
}

func (s *Service) outboundSendBlocked(ctx context.Context, machine, session string) bool {
	if s.selfPolicy(ctx, session).ConfirmOutbound || s.justMeNow(machine, session) {
		return true
	}
	if t, open := s.openTodoOfAgent(machine, session); open && s.todoPolicyBlocked(ctx, machine, t) {
		return true
	}
	return false
}

func outboundVisibilityApplies(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID string) bool {
	if cfg == nil || (!cfg.DirectChats && len(cfg.Chats) == 0) {
		return false
	}
	return (channel != "" && cfg.AppliesTo(channel)) || (connectorID != "" && cfg.AppliesTo(connectorID))
}

func outboundAnyAliasExcludedByChats(cfg *assistantwire.InboxVisibilityConfig, channel, rawTarget string, canonicalTargets []string, options []assistantwire.InboxOutboundOption) bool {
	if cfg == nil || len(cfg.Chats) == 0 {
		return false
	}
	matchesChat := func(id string) bool {
		if id == "" {
			return false
		}
		for _, excluded := range cfg.Chats {
			if strings.TrimSpace(excluded) == id {
				return true
			}
		}
		return false
	}
	channelApplies := outboundVisibilityApplies(cfg, channel, "")
	if channelApplies && matchesChat(rawTarget) {
		return true
	}
	anyOptionApplies := false
	for _, opt := range options {
		if !outboundVisibilityApplies(cfg, channel, opt.Connector) {
			continue
		}
		anyOptionApplies = true
		if matchesChat(rawTarget) || matchesChat(opt.DispatchTarget) || matchesChat(opt.ResolvedTarget) {
			return true
		}
	}
	for _, ct := range canonicalTargets {
		if ct == "" {
			continue
		}
		applies := channelApplies || anyOptionApplies || ((channel == "larkcli" || channel == "lark") && outboundVisibilityApplies(cfg, "larkcli", "lark"))
		if applies && matchesChat(ct) {
			return true
		}
	}
	return false
}

func outboundTargetExcludedByVisibility(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID, rawTarget, dispatchTarget, resolvedTarget string, scope connectorwire.OutboundChatScope) bool {
	if !outboundVisibilityApplies(cfg, channel, connectorID) {
		return false
	}
	for _, excluded := range cfg.Chats {
		ex := strings.TrimSpace(excluded)
		if ex == "" {
			continue
		}
		if (rawTarget != "" && ex == rawTarget) ||
			(dispatchTarget != "" && ex == dispatchTarget) ||
			(resolvedTarget != "" && ex == resolvedTarget) {
			return true
		}
	}
	return cfg.DirectChats && scope != connectorwire.OutboundChatScopeGroup
}

func (s *Service) prepareOutboundRequest(ctx context.Context, params assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	prepCtx, cancel := context.WithTimeout(i18n.With(ctx, s.lang(ctx)), outboundPrepareWait)
	defer cancel()
	var res assistantwire.InboxOutboundPrepareResult
	err := s.appCall(prepCtx, AppInbox, assistantwire.InboxOutboundPrepare, params, &res)
	if err != nil {
		return assistantwire.InboxOutboundPrepareResult{}, err
	}
	return res, nil
}

const agentCommunicationKey = "assistant.agent_communication"

const agentCommunicationLegacyTarget = assistantwire.AgentCommunicationTool

type agentCommunicationScope struct {
	MachineID     string    `json:"machine_id"`
	SessionID     string    `json:"session_id"`
	TodoID        string    `json:"todo_id,omitempty"`
	Recipients    []string  `json:"recipients"`
	Topic         string    `json:"topic"`
	ExpiresAt     time.Time `json:"expires_at"`
	AllowGroups   bool      `json:"allow_groups"`
	AllowEveryone bool      `json:"allow_everyone"`
}

func checkAgentCommunicationAuthorization(g StandingAuthorization) error {
	m := g.Messages
	d := m.Delegation
	if !validOutboundChannel(m.Channel) || !validMessageIdentity(m.Identity) || m.Scenario != "assistant_message" ||
		(m.Target != "" && m.Target != agentCommunicationLegacyTarget) ||
		g.MachineID != "" || g.Directory != "" || len(g.Actions) != 1 || g.Actions[0] != "send" || len(g.Conditions) != 0 || !g.Reversible {
		return errors.New("communication grants allow only reversible messaging with an explicit channel and identity")
	}
	if !validOutboundToken(d.MachineID, 200) || !validOutboundToken(d.SessionID, 200) ||
		(d.TodoID != "" && !validOutboundToken(d.TodoID, 200)) || strings.ContainsAny(d.Topic, "\r\n\x00") ||
		strings.TrimSpace(d.Topic) == "" || len(d.Topic) > 1000 || d.ExpiresAt.IsZero() || len(d.Recipients) == 0 || len(d.Recipients) > 32 {
		return errors.New("communication grants need an exact machine/session, topic, deadline and 1–32 recipients")
	}
	seen := map[string]bool{}
	for _, recipient := range d.Recipients {
		if !validOutboundTarget(recipient) || seen[recipient] {
			return errors.New("communication recipients must be unique exact identifiers")
		}
		seen[recipient] = true
	}
	return nil
}

func (s *Service) agentCommunicationEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	if s.store() == nil {
		return false, nil
	}
	_, err := s.store().Setting(ctx, agentCommunicationKey, &enabled)
	return enabled, err
}

func (s *Service) setAgentCommunication(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var enabled bool
	if json.Unmarshal(raw, &enabled) != nil || string(raw) == "null" {
		return nil, errors.New("agent communication must be true or false")
	}
	before, err := s.agentCommunicationEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if before == enabled {
		return &ownChange{summary: "assistant.agent_communication is unchanged."}, nil
	}
	return &ownChange{decisionClass: "outward", cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-agent_communication.setting_change", i18n.Args{"enabled": fmt.Sprint(enabled)})
	}, apply: func(ctx context.Context) (string, error) {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.store() == nil {
			return "", errors.New("communication grants need persistent settings")
		}
		if current, err := s.agentCommunicationEnabled(ctx); err != nil || current != before {
			return "", errOutboundSettingsChanged
		}
		err := s.store().PutSetting(ctx, agentCommunicationKey, enabled)
		if err == nil {
			s.mcpChanges.Notify()
		}
		return fmt.Sprint(enabled), err
	}}, nil
}

func (s *Service) communicationOriginAllowed(ctx context.Context, machine, session string) bool {
	allowed := func(machine, session string) bool {
		row, found := s.nodeSession(machine, session)
		return machine != "" && session != "" && (!found || row.Origin != OriginInbox) &&
			!s.isInboxSession(ctx, session) && !s.isInboxOrigin(ctx, machine, session, true)
	}
	caller := outboundgate.NewCaller(s.canonical(machine), session)
	tree := s.sessionTreeStore()
	if !caller.Known() || tree == nil || !allowed(machine, session) {
		return false
	}
	check := func(lookup outboundgate.Lookup) outboundgate.Lookup {
		return func(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
			node, err := lookup(ctx, machine, session)
			if err != nil || node == nil {
				return nil, err
			}
			if !allowed(node.MachineID, node.SessionID) ||
				node.ResumeHandle != "" && !allowed(sessiontree.RuntimeMachine(*node), node.ResumeHandle) ||
				node.Depth > 0 && node.ParentSessionID == "" {
				return nil, errors.New("unverified communication origin")
			}
			return node, nil
		}
	}
	gate := outboundgate.NewGate(check(outboundgate.NewProjectFallbackLookup(tree.SessionTreeGet)), nil).
		WithResumeLookup(check(tree.SessionTreeGetByHandle))
	return gate.CheckPolicy(ctx, caller, "message_send") == nil
}

func (s *Service) agentCommunicationGrant(ctx context.Context, machine, session, id, target string, now time.Time) (*StandingAuthorization, error) {
	enabled, err := s.agentCommunicationEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errors.New("agent communication is disabled")
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Authorizations {
		if g.ID != id {
			continue
		}
		if id == "" || g.Messages == nil || g.Messages.Delegation == nil || checkStandingGrant(g) != nil || g.GrantedAt.IsZero() {
			break
		}
		d := g.Messages.Delegation
		if d.MachineID != machine || d.SessionID != session {
			return nil, errors.New("communication grant belongs to another Agent")
		}
		if now.Before(g.GrantedAt) || !now.Before(d.ExpiresAt) || d.ExpiresAt.After(g.GrantedAt.Add(24*time.Hour)) {
			return nil, errors.New("communication grant expired")
		}
		if target != "" && !slices.Contains(d.Recipients, target) {
			return nil, errors.New("recipient is outside the communication grant")
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return nil, err
		}
		if row, ok := s.nodeSession(machine, session); ok && (row.Assistant || row.Origin == OriginInbox) {
			return nil, errors.New("Assistant and Inbox sessions cannot read communication grant messages or send them")
		}
		if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest ||
			!s.communicationOriginAllowed(ctx, machine, session) || s.outboundSendBlocked(ctx, machine, session) {
			return nil, errors.New("this conversation cannot read communication grant messages or send them")
		}
		if err := s.checkOutboundFor(ctx, outboundgate.NewCaller(s.canonical(machine), session), "message_send", ""); err != nil {
			return nil, err
		}
		if d.TodoID != "" {
			t, found, err := s.todo(ctx, d.TodoID)
			if err != nil {
				return nil, err
			}
			if !found || t.DoneAt != nil || t.CancelledAt != nil {
				return nil, errors.New("communication grant task has ended")
			}
			// The task is an additional fence, not a replacement for the exact session: once this Agent is
			// detached or reassigned, an old, still-open task must not keep the grant usable.
			active, ok := s.openTodoOfAgent(d.MachineID, d.SessionID)
			if !ok || active.ID != d.TodoID {
				return nil, errors.New("communication grant task is no longer attached to this Agent")
			}
		}
		if !time.Now().Before(d.ExpiresAt) {
			return nil, errors.New("communication grant expired")
		}
		return &g, nil
	}
	return nil, errors.New("communication grant was revoked or does not exist")
}

func (s *Service) hasCommunicationGrant(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	enabled, err := s.agentCommunicationEnabled(ctx)
	if err != nil || !enabled {
		return false
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return false
	}
	for _, grant := range list.Authorizations {
		if grant.Messages == nil || grant.Messages.Delegation == nil || grant.Messages.Delegation.SessionID != session {
			continue
		}
		if _, err := s.agentCommunicationGrant(ctx, machine, session, grant.ID, "", time.Now()); err == nil {
			return true
		}
	}
	return false
}

func (s *Service) toolAgentCommunication(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	var in struct {
		Action          string            `json:"action"`
		AuthorizationID string            `json:"authorization_id"`
		Target          string            `json:"target"`
		Text            string            `json:"text"`
		Key             string            `json:"idempotency_key"`
		Mentions        []outboundMention `json:"mentions,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return "", err
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return "", errors.New("communication grants are unavailable to guests")
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot use communication grants")
	}
	if in.Action == "list" {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		list, err := s.standingAuthorizations(ctx)
		if err != nil {
			return "", err
		}
		grants := []StandingAuthorization{}
		for _, g := range list.Authorizations {
			if current, err := s.agentCommunicationGrant(ctx, machine, session, g.ID, "", time.Now()); err == nil {
				grants = append(grants, *current)
			}
		}
		b, err := json.Marshal(grants)
		return string(b), err
	}
	if in.Action != "send" && in.Action != "read" {
		return "", errors.New("action must be list, send or read")
	}
	if !validOutboundTarget(in.Target) {
		return "", errors.New("an exact recipient is required")
	}
	s.standingMu.Lock()
	g, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
	s.standingMu.Unlock()
	if err != nil {
		return "", err
	}
	if in.Action == "read" {
		// Newest page only, no cursor/history or arbitrary connector action is exposed.
		var page connectorwire.ThreadPage
		err := s.appCall(ctx, assistantwire.AppInbox, assistantwire.InboxThreadPage,
			assistantwire.InboxThreadPageParams{Source: g.Messages.Channel, Thread: in.Target}, &page)
		if err != nil {
			return "", err
		}
		if page.Chat.ID != in.Target || (page.Chat.Kind != "dm" && !(page.Chat.Kind == "group" && g.Messages.Delegation.AllowGroups)) {
			return "", errors.New("read destination is outside the communication grant")
		}
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		current, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
		if err != nil {
			return "", err
		}
		page.Messages = slices.DeleteFunc(page.Messages, func(m connectorwire.ThreadMessage) bool { return m.At.Before(current.GrantedAt) })
		// A quote carries the quoted text without its original timestamp. Do not let a new message disclose
		// something said before approval through that embedded copy; expose only the new message itself.
		for i := range page.Messages {
			page.Messages[i].ReplyTo = nil
		}
		// The Agent needs the conversation identity and new messages, not the thread's side-panel body,
		// labels, URLs, avatar or reply action.
		page.Chat = connectorwire.ThreadChat{ID: page.Chat.ID, Kind: page.Chat.Kind}
		cfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return "", err
		}
		scope := connectorwire.OutboundChatScopeOwnerDM
		if page.Chat.Kind == "group" {
			scope = connectorwire.OutboundChatScopeGroup
		}
		if outboundTargetExcludedByVisibility(cfg.Visibility, g.Messages.Channel, g.Messages.Channel, in.Target, in.Target, page.Chat.ID, scope) {
			return "", errors.New("recipient excluded by visibility settings")
		}
		// Privacy policy may have changed while the connector read was in flight, and a visibility query may
		// outlast the grant as well. Release nothing unless both the grant and the current conversation policy
		// still allow it.
		if s.outboundSendBlocked(ctx, machine, session) {
			return "", errors.New("this conversation cannot read communication grant messages")
		}
		final, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(g, final) || !reflect.DeepEqual(current, final) {
			return "", errors.New("communication grant changed during read")
		}
		page.Before = ""
		b, err := json.Marshal(page)
		return string(b), err
	}
	if strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 {
		return "", errors.New("a stable idempotency_key is required")
	}
	if inboxRawAtTagRe.MatchString(in.Text) {
		return "", errors.New("delegated messages require structured mentions")
	}
	prepared, err := prepareOutboundMessage(in.Text, in.Mentions)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prepared.wireText) == "" || len(prepared.wireText) > maxOutboundMessageBytes || utf8.RuneCountInString(prepared.wireText) > 4000 || strings.ContainsRune(prepared.wireText, 0) {
		return "", errors.New("delegated message text must contain 1–4000 characters and at most 16000 bytes")
	}
	for _, m := range prepared.bindings {
		if m.isAll && !g.Messages.Delegation.AllowEveryone {
			return "", errors.New("communication grant does not allow everyone mentions")
		}
	}
	if s.outboundPrivacyNeedsOwner(ctx, prepared.wireText) {
		return "", errors.New("message needs separate privacy approval; communication grant cannot bypass it")
	}
	if err := s.checkOutbound(ctx, machine, session, "message_send", prepared.wireText); err != nil {
		return "", err
	}
	prep, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{Channel: g.Messages.Channel, Target: in.Target, Text: prepared.editableText, Mentions: preparedOutboundMentions(prepared.bindings), DefaultIdentity: connectorwire.OutboundIdentity(g.Messages.Identity)})
	if err != nil {
		return "", err
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return "", err
	}
	if outboundAnyAliasExcludedByChats(cfg.Visibility, g.Messages.Channel, in.Target, prep.CanonicalTargets, prep.Options) {
		return "", errors.New("recipient excluded by visibility settings")
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		opt := &prep.Options[i]
		if opt.Disabled || opt.Connector != g.Messages.Channel || string(opt.Identity) != g.Messages.Identity {
			continue
		}
		// Never authorize a connector redirect or an unclassified destination.
		if opt.DispatchTarget != "" && opt.DispatchTarget != in.Target {
			continue
		}
		resolvedTarget := strings.TrimSpace(opt.ResolvedTarget)
		if resolvedTarget != "" && !validOutboundTarget(opt.ResolvedTarget) {
			continue
		}
		if resolvedTarget != "" && resolvedTarget != in.Target {
			// A recipient may be a person's user id rather than a conversation id.
			// Only accept the unique canonical target reported by this prepare call;
			// visibility and the final transport check still use both identifiers.
			if opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM || len(prep.CanonicalTargets) != 1 || prep.CanonicalTargets[0] != resolvedTarget {
				continue
			}
		}
		switch opt.ChatScope {
		case connectorwire.OutboundChatScopeGroup:
			if !g.Messages.Delegation.AllowGroups {
				continue
			}
		case connectorwire.OutboundChatScopeOwnerDM, connectorwire.OutboundChatScopeBotDM:
		default:
			continue
		}
		if outboundTargetExcludedByVisibility(cfg.Visibility, g.Messages.Channel, opt.Connector, in.Target, opt.DispatchTarget, opt.ResolvedTarget, opt.ChatScope) {
			continue
		}
		if chosen != nil {
			return "", errors.New("communication sender is ambiguous")
		}
		chosen = opt
	}
	if chosen == nil {
		return "", errors.New("no verified sender within the communication grant (group permission or identity unavailable)")
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	current, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
	if err != nil {
		return "", err
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	if !reflect.DeepEqual(g, current) {
		return "", errors.New("communication grant changed during preparation")
	}
	a := outboundApproval{ID: current.ID, Kind: assistantwire.AgentCommunicationTool, Scenario: current.Messages.Scenario, Identity: current.Messages.Identity, Machine: machine, Session: session, Todo: current.Messages.Delegation.TodoID, SelectedSender: string(chosen.Key), Recipient: in.Target, delegated: current}
	sendID := "agent-communication:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	already, err := s.sendPreparedOutbound(ctx, chosen, g.Messages.Channel, in.Target, prepared.wireText, prepared.wireText, sendID, preparedOutboundMentions(prepared.bindings), a)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]bool{"sent": !already, "already_delivered": already})
	return string(b), err
}
