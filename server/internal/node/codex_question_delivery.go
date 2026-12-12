package node

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// deliverCodexQuestion runs with the session's typing lock. Only a preflight
// refusal can be retried. After submitting, wait for this reply in the rollout.
func (n *Node) deliverCodexQuestion(ctx context.Context, session string, card *codexCard, r proto.Resolution) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	a, live := n.agent(session)
	if !live {
		return refusal(proto.CodexAnswerGone, "The Agent has ended.", nil)
	}
	s, err := n.codexScreen(ctx, card.pane)
	if err != nil {
		return err
	}
	joined := n.codexJoined(session)
	busy := a.AgentStatus == proto.StatusWorking
	if joined {
		busy, _ = n.compactBusy(session)
	}
	// Terminal hosts can report blocked for the async question itself, even
	// with an empty composer. A modal with the keyboard is a separate blocker.
	if busy || s.Working || s.View == screen.CodexApproval || s.View == screen.CodexQuestion {
		return refusal(proto.CodexAnswerBusy, "The Agent is busy.", nil)
	}
	if !joined {
		if err := n.codexReady(ctx, card.pane, true); err != nil {
			return err
		}
	}
	tail := n.cx.tail(session, n.codexPath(session))
	if tail == nil {
		return refusal(proto.CodexAnswerGone, "The question's conversation record is no longer available.", nil)
	}
	tail.mu.Lock()
	read := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	working := tail.asks.TurnWorking()
	if read && open && !working {
		tail.asks.ExpectReply(msg)
	}
	tail.mu.Unlock()
	if !read {
		return refusal(proto.CodexAnswerBusy, "The conversation record is temporarily unavailable.", nil)
	}
	if !open {
		return refusal(proto.CodexAnswerGone, "The question is no longer open.", nil)
	}
	if working {
		return refusal(proto.CodexAnswerBusy, "The Agent's turn is still running.", nil)
	}
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	row, known := n.nativeQuestionRow(ctx, session)
	if !known || row.PaneID != card.pane || !n.nativeQuestionVisible(row, n.ownPersonaOf) {
		return refusal(proto.CodexAnswerGone, "This session is no longer available.", nil)
	}
	if joined {
		err = n.sendCodex(ctx, session, msg, nil)
	} else {
		err = n.codexType(ctx, card.pane, msg, func(draft string) bool {
			return strings.HasSuffix(strings.Join(strings.Fields(draft), ""), "</send_user_message_question_reply>") || codexPasted(draft, msg)
		})
	}
	if err != nil {
		return err
	}

	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		open := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !open {
			return refusal(proto.CodexAnswerGone, "The question closed before Codex confirmed the answer.", nil)
		}
		if _, live := n.agent(session); !live {
			return refusal(proto.CodexAnswerGone, "The Agent ended before confirming the answer.", nil)
		}
		select {
		case <-ctx.Done():
			return refusal(proto.AnswerUnconfirmed, "Codex did not confirm delivery. Check the conversation before answering again.", nil)
		case <-tick.C:
		}
	}
}

func codexAnswerWaiting(message, reason string) error {
	return refusal(proto.CodexAnswerBusy, message, map[string]any{"reason": reason})
}

func hasCodexQuestion(open []transcript.CodexAsk, card *codexCard) bool {
	return slices.ContainsFunc(open, func(ask transcript.CodexAsk) bool {
		return ask.CallID == card.ask.CallID && (ask.At.IsZero() || ask.At.Equal(card.ask.At))
	})
}
