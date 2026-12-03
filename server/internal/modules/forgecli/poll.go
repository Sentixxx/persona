package forgecli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	pollEvery  = time.Minute
	inboxKeep  = 7 * 24 * time.Hour
	inboxLimit = 2000
	queueLimit = 2000
)

type cursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func (c cursor) compare(other cursor) int {
	if n := c.At.Compare(other.At); n != 0 {
		return n
	}
	return strings.Compare(c.ID, other.ID)
}

func (e event) cursor() cursor { return cursor{At: e.UpdatedAt, ID: e.ID} }

func (e event) receipt(provider string) string {
	hash := sha256.Sum256([]byte(provider + "\x00" + e.ID + "\x00" + e.UpdatedAt.Format(time.RFC3339Nano)))
	return hex.EncodeToString(hash[:])
}

func deliveryReceipt(manager, eventReceipt string, target sessionRef) string {
	fields, _ := json.Marshal([]string{manager, eventReceipt, target.machine.String(), target.session.String()})
	hash := sha256.Sum256(fields)
	return assistantwire.ForgeScopedReceiptPrefix + hex.EncodeToString(hash[:])
}

type inboxEntry struct {
	Receipt  string    `json:"receipt"`
	Received time.Time `json:"received"`
	Event    *event    `json:"event,omitempty"` // absent for an expired login
	Advise   bool      `json:"advise,omitempty"`
}

type pendingEvent struct {
	Receipt         string            `json:"receipt"`
	DeliveryReceipt string            `json:"delivery_receipt,omitempty"`
	Attempted       bool              `json:"attempted,omitempty"`
	Refused         bool              `json:"refused,omitempty"` // known not to have arrived, including for legacy receipts
	Received        time.Time         `json:"received"`
	Event           event             `json:"event"`
	Machine         wireids.MachineID `json:"machine"`
	Session         wireids.SessionID `json:"session"`
}

func (p pendingEvent) sendReceipt() string {
	if p.DeliveryReceipt == "" {
		return assistantwire.ForgeLegacyReceiptPrefix + p.Receipt // preserve the hub's deduplication for previously queued sends
	}
	return p.DeliveryReceipt
}

func (p pendingEvent) mayHaveDelivered() bool {
	return !p.Refused && (p.Attempted || p.DeliveryReceipt == "")
}

type pollState struct {
	Initialized bool   `json:"initialized"`
	Watermark   cursor `json:"watermark"`
	// Events below the watermark are already excluded by it. The keys of
	// events at its timestamp are kept explicitly in this same transaction.
	Seen        map[string]bool `json:"seen,omitempty"`
	AuthExpired bool            `json:"auth_expired,omitempty"`
	AuthEpisode int64           `json:"auth_episode,omitempty"`
	Inbox       []inboxEntry    `json:"inbox,omitempty"`
	Pending     []pendingEvent  `json:"pending,omitempty"`
	Uncertain   []pendingEvent  `json:"uncertain,omitempty"`
}

func (s *source) edit(ctx context.Context, apply func(*pollState) error) error {
	_, err := s.store.UpdateSetting(ctx, s.stateKey(), func(raw json.RawMessage) (json.RawMessage, error) {
		var state pollState
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
		}
		if err := apply(&state); err != nil {
			return nil, err
		}
		return json.Marshal(state)
	})
	return err
}

func (s *source) state(ctx context.Context) (pollState, error) {
	var state pollState
	_, err := s.store.Setting(ctx, s.stateKey(), &state)
	return state, err
}

func (s *source) stateKey() string { return s.ID() + ".poll_state" }

func (s *source) poll(ctx context.Context, now time.Time) (bool, error) {
	output, err := s.runner.run(ctx, s.cfg.list)
	if err != nil {
		if errors.As(err, new(authExpiredError)) {
			return s.noteAuthExpired(ctx, now)
		}
		return false, err
	}
	events, err := readEvents(output, s.cfg.mapping)
	if err != nil {
		return false, err
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.cursor().compare(b.cursor()) })
	manager := s.host.ManagerID()
	var changed bool
	err = s.edit(ctx, func(state *pollState) error {
		changed = s.cfg.advance(state, events, now, manager)
		return nil
	})
	return changed && err == nil, err
}

func (p provider) advance(state *pollState, events []event, now time.Time, manager string) bool {
	cold := !state.Initialized
	state.Initialized, state.AuthExpired = true, false
	changed := false
	for _, e := range events {
		key := e.receipt(p.id)
		previous := state.Watermark
		order := e.UpdatedAt.Compare(previous.At)
		if order < 0 || order == 0 && (state.Seen[key] || e.ID == previous.ID) {
			continue
		}
		if !cold && !p.filtered(e) {
			session, subscribed := p.subscriptions[e.Thread]
			dest := route(p.mode, subscribed)
			if dest == deliverSession {
				if len(state.Pending) >= queueLimit {
					break // commit the admitted prefix and reconsider this event after draining
				}
				state.Pending = append(state.Pending, pendingEvent{
					Receipt: key, DeliveryReceipt: deliveryReceipt(manager, key, session),
					Received: now, Event: e, Machine: session.machine, Session: session.session,
				})
			} else {
				state.Inbox = append(state.Inbox, inboxEntry{Receipt: key, Received: now, Event: &e, Advise: dest == deliverAdvice})
				changed = true
			}
		}
		if order > 0 || state.Seen == nil {
			state.Seen = make(map[string]bool)
		}
		if e.cursor().compare(previous) > 0 {
			state.Watermark = e.cursor()
		}
		state.Seen[key] = true
	}
	state.pruneInbox(now)
	state.Uncertain = slices.DeleteFunc(state.Uncertain, func(item pendingEvent) bool {
		return now.Sub(item.Received) >= inboxKeep
	})
	return changed
}

func (state *pollState) pruneInbox(now time.Time) {
	state.Inbox = slices.DeleteFunc(state.Inbox, func(entry inboxEntry) bool {
		return now.Sub(entry.Received) >= inboxKeep
	})
	if len(state.Inbox) > inboxLimit {
		state.Inbox = state.Inbox[len(state.Inbox)-inboxLimit:]
	}
}

func (s *source) noteAuthExpired(ctx context.Context, now time.Time) (bool, error) {
	var changed bool
	err := s.edit(ctx, func(state *pollState) error {
		if state.AuthExpired {
			return nil
		}
		state.AuthExpired = true
		state.AuthEpisode++
		state.Inbox = append(state.Inbox, inboxEntry{
			Receipt: "auth-" + strconv.FormatInt(state.AuthEpisode, 10), Received: now,
		})
		state.pruneInbox(now)
		changed = true
		return nil
	})
	return changed && err == nil, err
}

func (s *source) sendPending(ctx context.Context) (bool, error) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	state, err := s.state(ctx)
	if err != nil {
		return false, err
	}
	var changed bool
	var sendErr error
	unavailable := make(map[sessionRef]bool)
	for _, item := range state.Pending {
		if ctx.Err() != nil {
			return changed, ctx.Err()
		}
		session, subscribed := s.cfg.subscriptions[item.Event.Thread]
		sameTarget := subscribed && session.machine == item.Machine && session.session == item.Session
		dest := route(s.cfg.mode, sameTarget)
		var uncertain bool
		if dest == deliverSession {
			if unavailable[session] {
				continue
			}
			var claimed, priorUncertainty bool
			item, claimed, priorUncertainty, err = s.beginDelivery(ctx, item)
			if err != nil {
				return changed, err
			}
			if !claimed {
				continue
			}
			err := s.deliver(ctx, session, item)
			if errors.Is(err, assistantwire.ErrSessionDeliveryReceiptConflict) && item.DeliveryReceipt == "" {
				// Persist the replacement before sending so a crash retries the same scoped receipt.
				item, claimed, err = s.migrateDelivery(ctx, session, item)
				if err != nil {
					return changed, err
				}
				if !claimed {
					continue
				}
				priorUncertainty = false // the legacy receipt was recorded for another destination
				err = s.deliver(ctx, session, item)
			}
			uncertain = errors.Is(err, assistantwire.ErrSessionDeliveryUnconfirmed)
			if err != nil && !uncertain {
				if errors.Is(err, assistantwire.ErrSessionDeliveryRefused) ||
					(!priorUncertainty && errors.Is(err, assistantwire.ErrSessionDeliveryNotDispatched)) {
					if err := s.noteDeliveryRefused(ctx, item); err != nil {
						return changed, err
					}
				}
				// Keep this receipt pending, but allow other sessions to get their events.
				unavailable[session] = true
				sendErr = errors.New("delivery to a subscribed session is pending")
				continue
			}
		}
		var settled bool
		err := s.edit(ctx, func(state *pollState) error {
			i := state.pendingIndex(item.Receipt)
			if i < 0 || state.Pending[i].DeliveryReceipt != item.DeliveryReceipt {
				return nil
			}
			settled = true
			current := state.Pending[i]
			if dest != deliverSession && current.mayHaveDelivered() {
				// An earlier attempt may have arrived even if the subscription changed.
				uncertain = true
			}
			state.Pending = slices.Delete(state.Pending, i, i+1)
			if uncertain {
				state.Uncertain = append(state.Uncertain, current)
				if len(state.Uncertain) > queueLimit {
					state.Uncertain = state.Uncertain[len(state.Uncertain)-queueLimit:]
				}
			} else if dest != deliverSession {
				state.Inbox = append(state.Inbox, inboxEntry{
					Receipt: item.Receipt, Received: item.Received, Event: &item.Event, Advise: dest == deliverAdvice,
				})
				state.pruneInbox(time.Now())
			}
			return nil
		})
		if err != nil {
			return changed, err
		}
		if !settled {
			continue
		}
		if uncertain {
			s.host.Logf("forge CLI %s: setting aside unconfirmed delivery %s", s.cfg.id, item.sendReceipt())
		}
		changed = changed || !uncertain && dest != deliverSession
	}
	return changed, sendErr
}

func (s *source) deliver(ctx context.Context, session sessionRef, item pendingEvent) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.host.SendToSession(ctx, session.machine, session.session, item.sendReceipt(), s.sessionMessage(item.Event))
}

func (s *source) beginDelivery(ctx context.Context, item pendingEvent) (currentItem pendingEvent, found, priorUncertainty bool, err error) {
	currentItem, found, err = s.editDelivery(ctx, item, func(current *pendingEvent) {
		priorUncertainty = current.mayHaveDelivered()
		current.Attempted = true
		current.Refused = false
	})
	return currentItem, found, priorUncertainty, err
}

func (s *source) migrateDelivery(ctx context.Context, session sessionRef, item pendingEvent) (pendingEvent, bool, error) {
	receipt := deliveryReceipt(s.host.ManagerID(), item.Receipt, session)
	return s.editDelivery(ctx, item, func(current *pendingEvent) {
		current.DeliveryReceipt = receipt
	})
}

func (s *source) noteDeliveryRefused(ctx context.Context, item pendingEvent) error {
	// A watcher can stop with a definite refusal in hand. Record it even if its send context was canceled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _, err := s.editDelivery(ctx, item, func(current *pendingEvent) {
		current.Attempted = false
		current.Refused = true
	})
	return err
}

func (s *source) editDelivery(ctx context.Context, item pendingEvent, apply func(*pendingEvent)) (pendingEvent, bool, error) {
	var found bool
	err := s.edit(ctx, func(state *pollState) error {
		i := state.pendingIndex(item.Receipt)
		if i >= 0 && state.Pending[i].DeliveryReceipt == item.DeliveryReceipt {
			apply(&state.Pending[i])
			item = state.Pending[i]
			found = true
		}
		return nil
	})
	return item, found, err
}

func (s *pollState) pendingIndex(receipt string) int {
	return slices.IndexFunc(s.Pending, func(p pendingEvent) bool { return p.Receipt == receipt })
}
