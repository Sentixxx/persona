package extmgr

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (live *extraBotRuntime) allows(method string, params feishuCallParams, chat string) bool {
	if chat == "" || params.Guest != "" || params.Handoff != "" || params.TodoReminderPairing != nil || params.FullAnswer {
		return false
	}
	if params.ChatID != "" && !slices.ContainsFunc(live.msgChat.order, func(id string) bool {
		return live.msgChat.m[id] == chat
	}) {
		return false
	}
	if params.ReplyTo != "" && live.msgChat.m[params.ReplyTo] != chat {
		return false
	}
	switch method {
	case assistantwire.FeishuPost, assistantwire.FeishuText, assistantwire.FeishuCotCreate, assistantwire.FeishuCardCreate:
		return true
	case assistantwire.FeishuCardUpdate, assistantwire.FeishuCardStream, assistantwire.FeishuCardSettings:
		return live.cards.m[params.CardID] == chat
	case assistantwire.FeishuCotAppend, assistantwire.FeishuCotComplete:
		return live.cots.m[params.CotID] == params.MessageID && live.msgChat.m[params.MessageID] == chat
	case assistantwire.FeishuReact, assistantwire.FeishuUnreact, assistantwire.FeishuUpdateCard,
		assistantwire.FeishuMessages, assistantwire.FeishuResource, assistantwire.FeishuSave:
		return live.msgChat.m[params.MessageID] == chat
	case assistantwire.FeishuUserName:
		return params.OpenID != ""
	}
	return false
}

func (h *Manager) extraFeishuCall(ctx context.Context, method string, params feishuCallParams) (any, error) {
	h.bots.mu.Lock()
	live := h.extraBots.live[params.Bot]
	if live == nil || live.set.Owner == nil || !live.set.Enabled || live.ctx.Err() != nil || !live.conn.State().Connected {
		h.bots.mu.Unlock()
		return nil, errBotOff
	}
	owner := live.set.Owner
	chat := firstNonEmpty(params.ChatID, owner.ChatID)
	if !live.allows(method, params, chat) {
		h.bots.mu.Unlock()
		return nil, &rpc.Error{Code: assistantwire.CodeChatDenied, Message: i18n.T(h.botLang(ctx), "hub-bots.extra_denied")}
	}
	h.bots.mu.Unlock()
	current := func() bool {
		return h.extraBots.live[params.Bot] == live && live.ctx.Err() == nil && live.set.Owner != nil &&
			live.set.Owner.OpenID == owner.OpenID && live.set.Owner.At.Equal(owner.At)
	}
	remember := func(message, card, cot string) {
		h.bots.mu.Lock()
		defer h.bots.mu.Unlock()
		if !current() {
			return
		}
		if message != "" {
			live.msgChat.put(message, chat)
		}
		if card != "" {
			live.cards.put(card, chat)
		}
		if cot != "" && message != "" {
			live.cots.put(cot, message)
		}
	}
	api := live.api
	var err error
	result := map[string]any{}
	switch method {
	case assistantwire.FeishuPost, assistantwire.FeishuText:
		var id string
		id, err = live.post(ctx, method, chat, params)
		if err == nil {
			remember(id, "", "")
		}
		result["message_id"] = id
	case assistantwire.FeishuUpdateCard:
		err = api.UpdateCard(ctx, params.MessageID, params.Card)
	case assistantwire.FeishuCardCreate:
		var card string
		card, err = api.CardCreate(ctx, params.Card)
		if err == nil {
			remember("", card, "")
		}
		result["card_id"] = card
	case assistantwire.FeishuCardUpdate:
		err = api.CardUpdate(ctx, params.CardID, params.Card, params.Sequence)
	case assistantwire.FeishuCardStream:
		err = api.CardStream(ctx, params.CardID, params.Element, params.Text, params.Sequence)
	case assistantwire.FeishuCardSettings:
		err = api.CardSettings(ctx, params.CardID, params.Streaming, params.Sequence)
	case assistantwire.FeishuCotCreate:
		var cot, message string
		cot, message, err = api.CotCreate(ctx, chat, params.ReplyTo, params.InThread)
		if err == nil {
			remember(message, "", cot)
		}
		result["cot_id"], result["message_id"] = cot, message
	case assistantwire.FeishuCotAppend:
		err = api.CotAppend(ctx, params.CotID, params.MessageID, params.Events)
	case assistantwire.FeishuCotComplete:
		err = api.CotComplete(ctx, params.CotID, params.MessageID, params.Reason)
	case assistantwire.FeishuReact:
		result["reaction_id"], err = api.React(ctx, params.MessageID, params.Emoji)
	case assistantwire.FeishuUnreact:
		err = api.Unreact(ctx, params.MessageID, params.ReactionID)
	case assistantwire.FeishuMessages:
		result["items"], err = api.Message(ctx, params.MessageID)
	case assistantwire.FeishuUserName:
		result["name"], err = api.UserName(ctx, params.OpenID)
	case assistantwire.FeishuResource, assistantwire.FeishuSave:
		var resource any
		resource, err = h.feishuResource(ctx, method, params, api, func() bool {
			h.bots.mu.Lock()
			defer h.bots.mu.Unlock()
			return current()
		})
		if err == nil {
			return resource, nil
		}
	}
	if err == nil {
		return result, nil
	}
	// The caller gets a fixed line; the log keeps the platform's reason (no credentials in it), as the primary bot's does.
	h.logf("bots[%s]: %s: %s", params.Bot, method, live.scrub(err.Error()))
	message := i18n.T(h.botLang(ctx), "hub-bots.extra_request_failed")
	var callErr *rpc.Error
	if errors.As(err, &callErr) {
		return nil, &rpc.Error{Code: callErr.Code, Message: message}
	}
	if code := botcard.ErrorCode(err); code != 0 {
		return nil, feishuCoded(&botcard.APIError{Op: "request", Code: code, Msg: message})
	}
	return nil, feishuCoded(errors.New(message))
}

func (live *extraBotRuntime) post(ctx context.Context, method, chat string, params feishuCallParams) (string, error) {
	send := func(kind, typ, content string) (string, error) {
		key := callerKey(params.UUID, feishuMaxUUID-4)
		if key != "" && kind != "t" {
			key = "k:" + key + ":" + kind
		}
		if params.ReplyTo != "" {
			if key == "" {
				key = feishuReplyUUIDIn(params.ReplyTo, kind, content, params.InThread)
			}
			return live.api.Reply(ctx, params.ReplyTo, typ, content, key, params.InThread)
		}
		if key == "" {
			key = feishuSendUUID()
		}
		return live.api.Send(ctx, "chat_id", chat, typ, content, key)
	}
	if method == assistantwire.FeishuText {
		return send("t", botcard.TypeText, botcard.TextContent(params.Text))
	}
	id, err := send("c", botcard.TypeInteractive, params.Card)
	if err != nil && params.Fallback != "" && botcard.CardRejected(err) {
		return send("f", botcard.TypePost, botcard.PostMarkdown(params.Fallback))
	}
	return id, err
}
