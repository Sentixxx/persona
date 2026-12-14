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
	if chat != live.set.Owner.ChatID && params.ReplyTo == "" && !slices.ContainsFunc(live.msgChat.order, func(id string) bool {
		return live.msgChat.m[id] == chat
	}) {
		return false
	}
	switch method {
	case assistantwire.FeishuPost, assistantwire.FeishuText, assistantwire.FeishuCotCreate, assistantwire.FeishuCardCreate:
		return true
	case assistantwire.FeishuCardUpdate, assistantwire.FeishuCardStream, assistantwire.FeishuCardSettings:
		return live.cards.m[params.CardID] == chat
	case assistantwire.FeishuCotAppend, assistantwire.FeishuCotComplete:
		return params.MessageID != "" && live.cots.m[params.CotID] == params.MessageID
	case assistantwire.FeishuReact, assistantwire.FeishuUnreact, assistantwire.FeishuUpdateCard,
		assistantwire.FeishuMessages, assistantwire.FeishuResource, assistantwire.FeishuSave:
		return params.MessageID != ""
	case assistantwire.FeishuUserName:
		return params.OpenID != ""
	}
	return false
}

func (h *Manager) extraBotDenied(ctx context.Context) error {
	return &rpc.Error{Code: assistantwire.CodeChatDenied, Message: i18n.T(h.botLang(ctx), "hub-bots.extra_denied")}
}

func (h *Manager) extraFeishuCall(ctx context.Context, method string, params feishuCallParams) (any, error) {
	h.bots.mu.Lock()
	live := h.extraBots.live[params.Bot]
	if live == nil || live.set.Owner == nil || !live.set.Enabled || live.ctx.Err() != nil || live.delivery.Err() != nil ||
		params.Grant != live.set.grant() {
		h.bots.mu.Unlock()
		return nil, h.extraBotDenied(ctx)
	}
	owner, delivery, api := live.set.Owner, live.delivery, live.api
	chat := firstNonEmpty(params.ChatID, owner.ChatID)
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(delivery, cancel)
	defer stop()
	defer cancel()
	currentLocked := func() bool {
		return h.extraBots.live[params.Bot] == live && live.delivery == delivery && delivery.Err() == nil &&
			live.set.Enabled && live.set.grant() == params.Grant
	}
	var read []botcard.Item
	var lookupErr error
	verifyMessage := func(id string) bool {
		if id == "" {
			return true
		}
		if known := live.msgChat.m[id]; known != "" {
			return known == chat
		}
		h.bots.mu.Unlock()
		items, err := api.Message(callCtx, id)
		h.bots.mu.Lock()
		if !currentLocked() {
			return false
		}
		if err != nil {
			lookupErr = err
			return false
		}
		if callCtx.Err() != nil || !slices.ContainsFunc(items, func(item botcard.Item) bool {
			return item.MessageID == id && item.ChatID == chat && !item.Deleted
		}) {
			return false
		}
		live.msgChat.put(id, chat)
		if method == assistantwire.FeishuMessages && id == params.MessageID {
			read = items
		}
		return true
	}
	allowed := live.allows(method, params, chat) && verifyMessage(params.ReplyTo) && verifyMessage(params.MessageID)
	h.bots.mu.Unlock()
	if delivery.Err() != nil {
		return nil, h.extraBotDenied(ctx)
	}
	if lookupErr != nil && !botcard.MessageGone(lookupErr) {
		h.logf("bots[%s]: message lookup: %s", params.Bot, live.scrub(lookupErr.Error()))
		return nil, &rpc.Error{Code: assistantwire.CodeTryAgain, Message: i18n.T(h.botLang(ctx), "hub-bots.extra_request_failed")}
	}
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, h.extraBotDenied(ctx)
	}
	remember := func(message, card, cot string) {
		h.bots.mu.Lock()
		defer h.bots.mu.Unlock()
		if !currentLocked() {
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
	var err error
	var resource any
	result := map[string]any{}
	switch method {
	case assistantwire.FeishuPost, assistantwire.FeishuText:
		var id string
		id, err = live.post(callCtx, method, chat, params)
		if err == nil {
			remember(id, "", "")
		}
		result["message_id"] = id
	case assistantwire.FeishuUpdateCard:
		err = api.UpdateCard(callCtx, params.MessageID, params.Card)
	case assistantwire.FeishuCardCreate:
		var card string
		card, err = api.CardCreate(callCtx, params.Card)
		if err == nil {
			remember("", card, "")
		}
		result["card_id"] = card
	case assistantwire.FeishuCardUpdate:
		err = api.CardUpdate(callCtx, params.CardID, params.Card, params.Sequence)
	case assistantwire.FeishuCardStream:
		err = api.CardStream(callCtx, params.CardID, params.Element, params.Text, params.Sequence)
	case assistantwire.FeishuCardSettings:
		err = api.CardSettings(callCtx, params.CardID, params.Streaming, params.Sequence)
	case assistantwire.FeishuCotCreate:
		var cot, message string
		cot, message, err = api.CotCreate(callCtx, chat, params.ReplyTo, params.InThread)
		if err == nil {
			remember(message, "", cot)
		}
		result["cot_id"], result["message_id"] = cot, message
	case assistantwire.FeishuCotAppend:
		err = api.CotAppend(callCtx, params.CotID, params.MessageID, params.Events)
	case assistantwire.FeishuCotComplete:
		err = api.CotComplete(callCtx, params.CotID, params.MessageID, params.Reason)
	case assistantwire.FeishuReact:
		result["reaction_id"], err = api.React(callCtx, params.MessageID, params.Emoji)
	case assistantwire.FeishuUnreact:
		err = api.Unreact(callCtx, params.MessageID, params.ReactionID)
	case assistantwire.FeishuMessages:
		if read == nil {
			read, err = api.Message(callCtx, params.MessageID)
		}
		result["items"] = read
	case assistantwire.FeishuUserName:
		result["name"], err = api.UserName(callCtx, params.OpenID)
	case assistantwire.FeishuResource, assistantwire.FeishuSave:
		resource, err = h.feishuResource(callCtx, method, params, api, func() bool {
			h.bots.mu.Lock()
			defer h.bots.mu.Unlock()
			return currentLocked()
		})
	}
	if delivery.Err() != nil {
		return nil, h.extraBotDenied(ctx)
	}
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	if err == nil {
		if resource != nil {
			return resource, nil
		}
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
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return send("f", botcard.TypePost, botcard.PostMarkdown(params.Fallback))
	}
	return id, err
}
