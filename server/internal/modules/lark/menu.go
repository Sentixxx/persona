package lark

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The bot's menu (docs/extensions/bots.md "The menu"): entries set up in the developer console, each with an event key
// that names one of the bot's commands. A press is answered in the owner's private chat as if the owner had sent the
// command there; the hub passed on only the owner's presses.

// botMenuWorkbench are the keys only the workbench answers.
var botMenuWorkbench = map[string]bool{"home": true, "today": true, "inbox": true}

// FeishuMenu answers a press on the bot's menu. It takes its place in the chat's line as a message does
// (FeishuMessage), so a /new pressed and a message sent right after it are answered in that order, and is answered in
// the background once its turn comes: the hub's call does not wait for the command. A press with an event id already
// taken (Feishu delivering it again, the hub's handover made again) is answered once.
func (s core) FeishuMenu(ctx context.Context, p FeishuMenu) error {
	cmd := p.Command()
	if cmd == "" {
		return nil
	}
	turn := s.takeFeishuTurn()
	queued := false
	defer func() {
		if !queued {
			turn.pass()
		}
	}()
	// As a message's: the chat's state as it is now, read before the claim, and what the press is answered with. A
	// read after the claim that failed would drop a press already taken, which neither the hub nor Feishu hands over
	// again.
	st, err := s.feishuStatus(ctx)
	if err != nil {
		return &rpc.Error{Code: CodeTryAgain, Message: "the bot's status: " + err.Error()}
	}
	valid := func(status FeishuStatus) bool {
		return status.Ready && status.Enabled && status.Owner == p.Owner && status.PairedAt.Equal(p.PairedAt)
	}
	if !valid(st) {
		return nil
	}
	first, err := s.claimBotMessage("menu:"+string(p.EventID), nil)
	if err != nil {
		return &rpc.Error{Code: CodeTryAgain, Message: err.Error()}
	}
	if !first {
		return nil
	}
	queued = true
	s.handleInTurn(turn, func() {
		book := s.fbot()
		book.mu.Lock()
		current := book.status
		book.mu.Unlock()
		if current == nil || !valid(*current) {
			return
		}
		// The time a message's answer has (feishuMessage), counted from its turn, not from the wait for it.
		ctx, cancel := context.WithTimeout(s.sendAs(context.Background(), "menu", "", ""), 3*time.Minute)
		defer cancel()
		f := current.Features
		if botMenuWorkbench[p.Key] && !f.Workbench {
			s.botSay(ctx, i18n.T(s.botLang(ctx), "assistant-feishu_cards.menu_needs_workbench"))
			return
		}
		if handled, _ := s.botCommand(ctx, f, "", cmd, "", ""); !handled {
			s.logf("bots: the menu's %s was not answered", cmd)
		}
	})
	return nil
}
