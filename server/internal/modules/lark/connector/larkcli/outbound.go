package larkcli

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/proto"
)

const sendAsUserScope = "im:message:send_as_user"

var _ connectorwire.OutboundSender = (*Connector)(nil)

// PrepareOutbound returns read-only sender options for Lark chats through
// lark-cli. It never performs writes and honors private/excluded chat
// visibility controls without leaking excluded chat metadata.
func (c *Connector) PrepareOutbound(ctx context.Context, req connectorwire.OutboundPrepare) (connectorwire.OutboundPrepareResult, error) {
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundPrepareResult{Supported: false}, nil
	}
	lang := c.lang(ctx)
	target := strings.TrimSpace(req.Target)
	if !validChatID(target) {
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options: []connectorwire.OutboundOption{{
				OptionKey:         "bot",
				Label:             i18n.T(lang, "assistant-outbound.sender_bot_label"),
				Identity:          connectorwire.OutboundIdentityBot,
				ChatScope:         connectorwire.OutboundChatScopeUnknown,
				Disabled:          true,
				UnavailableReason: i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"),
			}},
		}, nil
	}
	if c == nil || c.runner == nil {
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options: []connectorwire.OutboundOption{{
				OptionKey:         "bot",
				Label:             i18n.T(lang, "assistant-outbound.sender_bot_label"),
				Identity:          connectorwire.OutboundIdentityBot,
				ChatScope:         connectorwire.OutboundChatScopeUnknown,
				Disabled:          true,
				UnavailableReason: i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
			}},
		}, nil
	}

	c.inboxMu.Lock()
	visInvalid := c.managedInboxVisibilityInvalid
	_, visExcluded := c.inboxExcludeChats[target]
	_, visManagedExcluded := c.managedInboxExcludeChats[target]
	c.inboxMu.Unlock()
	explicitlyExcluded := visInvalid || visExcluded || visManagedExcluded

	botChat, botErr := c.runner.GetChatAs(ctx, "bot", target)
	auth, authErr := c.runner.AuthStatus(ctx)

	var (
		chatType string
		chatMode string
		chatName string
		recKind  string
	)
	if botErr == nil {
		chatType = botChat.ChatType
		chatMode = botChat.ChatMode
		chatName = strings.TrimSpace(botChat.Name)
	}
	if !explicitlyExcluded && authErr == nil && auth.LoggedIn && !auth.Expired &&
		((chatType == "" && chatMode == "") || chatName == "") {
		rec := c.conversationChat(ctx, target)
		recKind = rec.kind
		if chatType == "" && chatMode == "" {
			switch rec.kind {
			case "dm":
				chatType = "p2p"
			case "group":
				chatType = "group"
			}
		}
		if chatName == "" {
			chatName = strings.TrimSpace(rec.name)
		}
	}

	// Re-acquire inboxMu after external CLI calls to close any TOCTOU window if
	// visibility controls changed concurrently, matching threads.go ChatTitle.
	c.inboxMu.Lock()
	excluded := c.replyChatExcludedLocked(target, chatType, chatMode)
	if !excluded && chatName == "" && (recKind == "dm" || chatType == "p2p" || chatMode == "p2p") {
		chatName = c.inboxChatTitleLocked(target)
	}
	c.inboxMu.Unlock()
	if excluded {
		chatName = ""
	}

	botScope := connectorwire.OutboundChatScopeUnknown
	userScope := connectorwire.OutboundChatScopeUnknown
	if !excluded {
		if direct, known := directChatType(chatType, chatMode); known {
			if direct {
				userScope = connectorwire.OutboundChatScopeOwnerDM
				if botErr == nil {
					botScope = connectorwire.OutboundChatScopeBotDM
				} else {
					botScope = connectorwire.OutboundChatScopeOwnerDM
				}
			} else {
				botScope = connectorwire.OutboundChatScopeGroup
				userScope = connectorwire.OutboundChatScopeGroup
			}
		}
	}

	botOpt := connectorwire.OutboundOption{
		OptionKey:      "bot",
		Label:          i18n.T(lang, "assistant-outbound.sender_bot_label"),
		Detail:         outboundScopeDetail(lang, botScope, chatName),
		Identity:       connectorwire.OutboundIdentityBot,
		ChatScope:      botScope,
		ResolvedTarget: target,
		ResolvedName:   chatName,
	}
	if botErr != nil {
		botOpt.Disabled = true
		botOpt.UnavailableReason = outboundBotUnavailableReason(lang, botErr, botScope)
	}
	options := []connectorwire.OutboundOption{botOpt}

	hasSendAsUser := authErr == nil && auth.LoggedIn && !auth.Expired && slices.Contains(auth.GrantedScopes, sendAsUserScope)
	defaultIsUser := connectorwire.PreferredOutboundIdentity(ctx) == connectorwire.OutboundIdentityUser
	if hasSendAsUser || defaultIsUser {
		userLabel := i18n.T(lang, "assistant-outbound.sender_user_label")
		if authErr == nil {
			if name := strings.TrimSpace(auth.UserName); name != "" {
				userLabel = i18n.T(lang, "assistant-outbound.sender_user_label_named", i18n.Args{"name": name})
			}
		}
		userOpt := connectorwire.OutboundOption{
			OptionKey:      "user",
			Label:          userLabel,
			Detail:         outboundScopeDetail(lang, userScope, chatName),
			Identity:       connectorwire.OutboundIdentityUser,
			ChatScope:      userScope,
			ResolvedTarget: target,
			ResolvedName:   chatName,
		}
		switch {
		case authErr != nil:
			userOpt.Disabled = true
			userOpt.UnavailableReason = outboundUserUnavailableReason(lang, authErr)
		case !auth.LoggedIn || auth.Expired:
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
		case !slices.Contains(auth.GrantedScopes, sendAsUserScope):
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_missing_send_as_user")
		}
		options = append(options, userOpt)
	}

	return connectorwire.OutboundPrepareResult{
		Supported: true,
		Options:   options,
	}, nil
}

// SendOutbound delivers one approved message through lark-cli strictly as the
// chosen option's identity ("bot" or "user"). It never falls back to another
// identity on failure.
func (c *Connector) SendOutbound(ctx context.Context, req connectorwire.OutboundSend) (connectorwire.OutboundSendResult, error) {
	lang := c.lang(ctx)
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}, nil
	}
	identity := req.OptionKey
	if identity != "bot" && identity != "user" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "unsupported lark-cli sender option",
		}, nil
	}
	target := strings.TrimSpace(req.Target)
	if !validChatID(target) {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"),
		}, nil
	}
	if strings.TrimSpace(req.Text) == "" || strings.TrimSpace(req.RequestKey) == "" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires non-empty text and request_key",
		}, nil
	}
	if c == nil || c.runner == nil {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}, nil
	}

	raw, err := c.runner.SendTextAs(ctx, identity, target, req.Text, req.RequestKey)
	if err != nil {
		return mapOutboundSendError(lang, err), nil
	}
	ref := proto.CleanMessageRef(adapter.SentMessageID(raw))
	return connectorwire.OutboundSendResult{
		Outcome:      connectorwire.OutboundOutcomeSent,
		MessageRef:   ref,
		RecallAction: recallActionMessageSend,
		Target: map[string]string{
			"chat":     target,
			"identity": identity,
		},
	}, nil
}

func (c *Connector) inboxChatTitleLocked(chatID string) string {
	prefix := "larkcli:chat:" + chatID
	if thing, ok := c.inboxThings[prefix]; ok && !c.replyThingExcludedLocked(thing) {
		if title := strings.TrimSpace(thing.Title); title != "" && title != chatID {
			return title
		}
	}
	var (
		bestTitle  string
		bestAt     time.Time
		bestThread string
	)
	for thread, thing := range c.inboxThings {
		if !strings.HasPrefix(thread, prefix+":thread:") || c.replyThingExcludedLocked(thing) {
			continue
		}
		title := strings.TrimSpace(thing.Title)
		if title == "" || title == chatID {
			continue
		}
		if bestTitle == "" || thing.At.After(bestAt) || (thing.At.Equal(bestAt) && thread < bestThread) {
			bestTitle, bestAt, bestThread = title, thing.At, thread
		}
	}
	return bestTitle
}

func outboundScopeDetail(lang i18n.Lang, scope connectorwire.OutboundChatScope, name string) string {
	switch scope {
	case connectorwire.OutboundChatScopeGroup:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_group", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_group_unnamed")
	case connectorwire.OutboundChatScopeOwnerDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_owner_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_owner_dm_unnamed")
	case connectorwire.OutboundChatScopeBotDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_bot_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_bot_dm_unnamed")
	default:
		return ""
	}
}

func outboundBotUnavailableReason(lang i18n.Lang, err error, scope connectorwire.OutboundChatScope) string {
	switch adapter.KindOf(err) {
	case adapter.KindBotNotInChat:
		if scope == connectorwire.OutboundChatScopeOwnerDM {
			return i18n.T(lang, "assistant-outbound.bot_not_in_dm")
		}
		return i18n.T(lang, "assistant-outbound.bot_not_in_chat")
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func outboundUserUnavailableReason(lang i18n.Lang, err error) string {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func mapOutboundSendError(lang i18n.Lang, err error) connectorwire.OutboundSendResult {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"),
		}
	case adapter.KindRateLimited:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	case adapter.KindBotNotInChat:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_not_in_chat"),
		}
	case adapter.KindMissingPermission:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_missing_permission"),
		}
	case adapter.KindTimeout:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	default:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	}
}
