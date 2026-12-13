package scheduledrun

import (
	"context"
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

// unknownReadLimit bounds consecutive session/item read failures before the watcher returns an uncertain terminal
// decision. The caller's state settlement adds its own shorter prompt-evidence grace, while the watch context remains
// the absolute bound for active work.
const unknownReadLimit = 6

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
	midTurn := func(it proto.Item, hasLast bool) bool {
		if !hasLast {
			return false
		}
		if ItemShowsMidTurnWork(it) {
			return true
		}
		if !IsCompactionNotice(it) {
			return false
		}
		items, ok := w.host.MidTurnTail(ctx, machine, sid)
		return ok && TailShowsMidTurnWork(items, TurnDurationKind)
	}
	idle, needsYou := 0, 0
	sessionUnknown, itemUnknown := 0, 0
	needsYouItem := ""
	lastIdleText := ""
	for {
		select {
		case <-ctx.Done():
			return false, ran
		case <-time.After(w.poll):
		}
		c, ok := w.host.Session(ctx, machine, sid)
		if !ok {
			idle, needsYou, lastIdleText = 0, 0, ""
			if sessionUnknown++; sessionUnknown >= unknownReadLimit {
				return true, ran
			}
			continue
		}
		sessionUnknown = 0
		if baseline != nil && !before.errorKnown {
			before.turnError, before.errorKnown = c.TurnError, true
			unknownUntil = time.Now().Add(time.Minute)
		}
		previousError := !ran && c.TurnError != "" && c.TurnError == before.turnError &&
			(unknownUntil.IsZero() || time.Now().Before(unknownUntil))
		if !previousError && w.host.TransientRetryPending(ctx, machine, sid, c) {
			ran, idle, needsYou, lastIdleText = true, 0, 0, ""
			continue
		}
		if c.State == proto.StateNeedsYou {
			ran, idle, lastIdleText = true, 0, ""
			if needsYou == 0 {
				if it, found := w.host.LastItem(ctx, machine, sid); found {
					needsYouItem = it.ID
				}
			}
			// Require two consecutive polls in StateNeedsYou (matching idle >= 2) so a brief transient
			// StatusBlocked blip mid-turn does not terminate the watch and drop the state draft or round.
			// A new tool item after the first poll means the turn moved again; the same newest item is a real wait for
			// the user and still ends promptly on the second poll.
			if needsYou++; needsYou >= 2 {
				if it, found := w.host.LastItem(ctx, machine, sid); found && it.ID != needsYouItem && ItemShowsMidTurnWork(it) {
					needsYou, needsYouItem = 0, it.ID
					continue
				}
				return true, ran
			}
			continue
		}
		needsYou, needsYouItem = 0, ""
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
				if itemUnknown++; itemUnknown >= unknownReadLimit {
					return true, false
				}
				continue
			}
			itemUnknown = 0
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
			if !hasLast {
				// An unreadable newest item is unknown, not proof of an unchanged idle turn.
				idle = 0
				if itemUnknown++; itemUnknown >= unknownReadLimit {
					return true, ran
				}
				continue
			}
			itemUnknown = 0
			if midTurn(it, hasLast) {
				idle = 0
				continue
			}
		}
		if idle++; idle >= 2 {
			return true, true
		}
	}
}
