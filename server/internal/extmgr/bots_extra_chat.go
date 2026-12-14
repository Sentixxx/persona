package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Manager) knownBotLocked(sender string) bool {
	if sender == "" || sender == h.bots.info.OpenID {
		return true
	}
	for _, live := range h.extraBots.live {
		if sender == live.info.OpenID {
			return true
		}
	}
	return false
}

func (h *Manager) extraBotHandler(live *extraBotRuntime) botcard.Handler {
	return func(_ context.Context, payload []byte) (any, error) {
		env, err := botcard.ParseEnvelope(payload)
		if err != nil || env.Header.EventType != botcard.EventMessage ||
			env.Header.AppID != "" && env.Header.AppID != live.api.AppID() {
			return nil, nil
		}
		var event botcard.MessageEvent
		if err := json.Unmarshal(env.Event, &event); err != nil {
			return nil, err
		}
		msg, sender := event.Message, event.Sender.SenderID.OpenID
		if event.Sender.SenderType != "user" || msg.ChatID == "" || msg.MessageID == "" {
			return nil, nil
		}
		h.bots.mu.Lock()
		defer h.bots.mu.Unlock()
		set := live.set
		if h.extraBots.live[set.ID] != live || live.ctx.Err() != nil || h.knownBotLocked(sender) || live.seen.m[msg.MessageID] != "" {
			return nil, nil
		}
		if msg.ChatType != "p2p" && (msg.ChatType != "group" || set.Owner == nil ||
			sender != set.Owner.OpenID || !mentionsBot(msg.Mentions, live.info.OpenID)) {
			return nil, nil
		}
		live.seen.put(msg.MessageID, msg.ChatID)
		prev, done := live.line, make(chan struct{})
		live.line = done
		delivery := live.delivery
		since := time.Now()
		go func() {
			defer close(done)
			if prev != nil {
				timer := time.NewTimer(botTurnWait())
				defer timer.Stop()
				select {
				case <-prev:
				case <-delivery.Done():
					return
				case <-timer.C:
					h.logf("bots[%s]: waiting for the previous message", set.ID)
					select {
					case <-prev:
					case <-delivery.Done():
						return
					}
				}
			}
			h.extraBotMessage(delivery, live, event, env.Event, since)
		}()
		return nil, nil
	}
}

func (h *Manager) extraBotMessage(delivery context.Context, live *extraBotRuntime, event botcard.MessageEvent, raw json.RawMessage, since time.Time) {
	msg, sender := event.Message, event.Sender.SenderID.OpenID
	h.bots.mu.Lock()
	set := live.set
	if h.extraBots.live[set.ID] != live || delivery.Err() != nil || h.knownBotLocked(sender) {
		h.bots.mu.Unlock()
		return
	}
	if set.Owner == nil || set.Owner.OpenID != sender {
		if msg.ChatType != "p2p" {
			h.bots.mu.Unlock()
			return
		}
		var note string
		paired := false
		if set.Owner == nil {
			content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
			note, paired = h.extraPairLocked(live, sender, msg.ChatID, strings.TrimSpace(content.Text))
		} else if extraTell(&live.told, sender, h.bots.clock(), 10*time.Minute) {
			note = i18n.T(h.userLang(), "hub-bots_chat.owner_only")
		}
		h.bots.mu.Unlock()
		if note != "" {
			live.note(msg.ChatID, "", note)
		}
		if paired {
			h.extraOwnerName(live, sender)
		}
		return
	}
	if msg.ChatType == "p2p" && set.Owner.ChatID != msg.ChatID {
		owner := *set.Owner
		owner.ChatID = msg.ChatID
		set.Owner = &owner
		_ = h.replaceExtraBotLocked(set)
	}
	live.msgChat.put(msg.MessageID, msg.ChatID)
	h.bots.mu.Unlock()
	in := assistantwire.FeishuMessage{Bot: set.ID, Grant: set.grant(), Project: set.Project, Event: raw}
	if err := h.toAssistantSinceContext(delivery, assistantwire.MethodFeishuMessage, in, since); err != nil {
		if delivery.Err() != nil {
			return
		}
		h.logf("bots[%s]: could not hand message %s to the assistant", set.ID, msg.MessageID)
		live.note(msg.ChatID, msg.MessageID, i18n.T(h.userLang(), "hub-bots_chat.not_sent",
			i18n.Args{"error": clip(oneLine(err.Error()), 200)}))
		return
	}
	h.logf("bots[%s]: message %s (%s) handed to the assistant after %s", set.ID, msg.MessageID, msg.ChatType, time.Since(since).Round(time.Millisecond))
}

func (live *extraBotRuntime) note(chat, parent, text string) {
	ctx, cancel := context.WithTimeout(live.ctx, 15*time.Second)
	defer cancel()
	if parent != "" {
		_, _ = live.api.Reply(ctx, parent, botcard.TypeText, botcard.TextContent(text), feishuReplyUUIDIn(parent, "n", text, false), false)
		return
	}
	_, _ = live.api.Send(ctx, "chat_id", chat, botcard.TypeText, botcard.TextContent(text), feishuSendUUID())
}

func extraTell(told *map[string]time.Time, key string, now time.Time, window time.Duration) bool {
	if *told == nil {
		*told = map[string]time.Time{}
	}
	if at, ok := (*told)[key]; ok && now.Sub(at) < window {
		return false
	}
	(*told)[key] = now
	if len(*told)%64 == 0 {
		for sender, at := range *told {
			if now.Sub(at) >= window {
				delete(*told, sender)
			}
		}
	}
	return true
}

func (h *Manager) extraPairLocked(live *extraBotRuntime, sender, chat, text string) (string, bool) {
	set, now, lang := live.set, h.bots.clock(), h.userLang()
	key := sender + "|" + text
	if !extraTell(&live.pairTold, key, now, botPairTellFor) {
		return "", false
	}
	pair := set.Pairing
	if pair == nil || !now.Before(pair.Expires) || !regexpDigits.MatchString(text) {
		return i18n.T(lang, "hub-bots_chat.pair_hint"), false
	}
	var note string
	if text == pair.Code {
		set.Owner = &BotOwner{OpenID: sender, ChatID: chat, At: now.UTC()}
		set.Pairing = nil
		note = i18n.T(lang, "hub-bots_chat.paired")
	} else {
		next := *pair
		next.Fails++
		set.Pairing = &next
		note = i18n.T(lang, "hub-bots_chat.pair_wrong", i18n.Args{"n": botPairTries - next.Fails})
		if next.Fails >= botPairTries {
			set.Pairing = nil
			note = i18n.T(lang, "hub-bots_chat.pair_expired")
		}
	}
	if err := h.replaceExtraBotLocked(set); err != nil {
		delete(live.pairTold, key)
		return i18n.T(lang, "hub-bots_chat.pair_save_failed"), false
	}
	return note, set.Owner != nil
}

func (h *Manager) extraOwnerName(live *extraBotRuntime, sender string) {
	ctx, cancel := context.WithTimeout(live.ctx, 15*time.Second)
	defer cancel()
	name, err := live.api.UserName(ctx, sender)
	if err != nil || name == "" {
		name = h.ownerName()
	}
	h.bots.mu.Lock()
	defer h.bots.mu.Unlock()
	set := live.set
	if h.extraBots.live[set.ID] == live && set.Owner != nil && set.Owner.OpenID == sender {
		owner := *set.Owner
		owner.Name = name
		set.Owner = &owner
		_ = h.replaceExtraBotLocked(set)
	}
}
