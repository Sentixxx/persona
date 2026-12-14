package scheduledrun

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TurnHost supplies the node and in-conversation recovery evidence needed by the turn watcher.
type TurnHost interface {
	LastItem(ctx context.Context, machine, sid string) (proto.Item, bool)
	Session(ctx context.Context, machine, sid string) (proto.Session, bool)
	MidTurnTail(ctx context.Context, machine, sid string) ([]proto.Item, bool)
	TransientRetryPending(ctx context.Context, machine, sid string, c proto.Session) bool
}

type TurnWatcher struct {
	host TurnHost
	poll time.Duration
}

type Baseline struct {
	itemID, turnError     string
	itemKnown, errorKnown bool
}

func NewBaseline(itemID string, itemKnown bool, turnError string, errorKnown bool) *Baseline {
	return &Baseline{itemID: itemID, itemKnown: itemKnown, turnError: turnError, errorKnown: errorKnown}
}

func NewTurnWatcher(host TurnHost, poll time.Duration) TurnWatcher {
	return TurnWatcher{host: host, poll: poll}
}

const TurnDurationKind = "turn_duration"

const UnconfirmedNeedsYouGrace = 30 * time.Second

func ConcreteUserWait(session proto.Session) bool {
	return session.PendingInteractions > 0 || session.AwaitsReply || strings.TrimSpace(session.Asks) != ""
}

type NeedsYouConfirmation struct {
	polls  int
	since  time.Time
	itemID string
}

func (confirmation *NeedsYouConfirmation) Reset() { *confirmation = NeedsYouConfirmation{} }

func (confirmation *NeedsYouConfirmation) Settled(session proto.Session, last proto.Item, read bool, now time.Time) bool {
	concrete := ConcreteUserWait(session)
	changed := last.ID != confirmation.itemID && confirmation.polls > 0
	if !read || (!concrete || changed) && ItemShowsMidTurnWork(last) {
		confirmation.Reset()
		return false
	}
	if confirmation.polls == 0 || changed {
		confirmation.since = now
		confirmation.itemID = last.ID
	}
	confirmation.polls++
	if concrete {
		return confirmation.polls >= 2
	}
	return now.Sub(confirmation.since) >= UnconfirmedNeedsYouGrace
}

// Wait waits until the sent turn is over. ended is false when ctx ends; ran says the turn was observed working.
func (w TurnWatcher) Wait(ctx context.Context, machine, sid string, onReady func()) (ended, ran bool) {
	return w.WaitFrom(ctx, machine, sid, onReady, nil)
}

func (w TurnWatcher) WaitFrom(ctx context.Context, machine, sid string, onReady func(), baseline *Baseline) (ended, ran bool) {
	var before Baseline
	if baseline != nil {
		before = *baseline
	}
	if !before.itemKnown {
		first, ok := w.host.LastItem(ctx, machine, sid)
		before.itemID, before.itemKnown = first.ID, ok
	}
	var unknownUntil time.Time
	if onReady != nil {
		onReady()
	}
	midTurn := func(it proto.Item) bool {
		if ItemShowsMidTurnWork(it) {
			return true
		}
		if !IsCompactionNotice(it) {
			return false
		}
		items, ok := w.host.MidTurnTail(ctx, machine, sid)
		return !ok || TailShowsMidTurnWork(items, TurnDurationKind)
	}
	idle := 0
	var needsYou NeedsYouConfirmation
	lastIdleText := ""
	for {
		select {
		case <-ctx.Done():
			return false, ran
		case <-time.After(w.poll):
		}
		c, ok := w.host.Session(ctx, machine, sid)
		if !ok {
			idle, lastIdleText = 0, ""
			needsYou.Reset()
			continue
		}
		if baseline != nil && !before.errorKnown {
			before.turnError, before.errorKnown = c.TurnError, true
			unknownUntil = time.Now().Add(time.Minute)
		}
		previousError := !ran && c.TurnError != "" && c.TurnError == before.turnError &&
			(unknownUntil.IsZero() || time.Now().Before(unknownUntil))
		if !previousError && w.host.TransientRetryPending(ctx, machine, sid, c) {
			ran, idle, lastIdleText = true, 0, ""
			needsYou.Reset()
			continue
		}
		if c.State == proto.StateNeedsYou {
			ran, idle, lastIdleText = true, 0, ""
			it, found := w.host.LastItem(ctx, machine, sid)
			if needsYou.Settled(c, it, found, time.Now()) {
				return true, ran
			}
			continue
		}
		needsYou.Reset()
		if c.Status == proto.StatusWorking || (c.State == proto.StateWorking && !c.BackgroundWorking) {
			ran, idle, lastIdleText = true, 0, ""
			continue
		}
		if SessionInProgress(c) {
			idle, lastIdleText = 0, ""
			continue
		}
		if !ran {
			it, hasLast := w.host.LastItem(ctx, machine, sid)
			if !hasLast {
				lastIdleText = ""
				continue
			}
			if before.itemKnown && it.ID != before.itemID {
				if (c.TurnError != "" && !previousError) || it.TurnDuration != nil || it.Kind == TurnDurationKind {
					return true, false
				}
				if it.ID != "" && it.Text != "" && ItemShowsTurnEnded(it, TurnDurationKind) {
					if it.Text == lastIdleText {
						return true, false
					}
					lastIdleText = it.Text
					continue
				}
			}
			lastIdleText = ""
			continue
		}
		if !SessionHardStopped(c) {
			it, hasLast := w.host.LastItem(ctx, machine, sid)
			if !hasLast || midTurn(it) {
				idle = 0
				continue
			}
		}
		if idle++; idle >= 2 {
			return true, true
		}
	}
}
