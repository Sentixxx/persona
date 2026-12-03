//go:build unix

package forgecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memoryStore struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
	fail   bool
}

func (s *memoryStore) Setting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *memoryStore) UpdateSetting(_ context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := edit(s.values[key])
	if s.fail {
		return nil, errors.New("simulated store failure")
	}
	if err == nil && next != nil {
		s.values[key] = next
	}
	return next, err
}

type testHost struct {
	store   *memoryStore
	send    func(machine, session, receipt, text string) error
	blocked bool
	manager string
	path    string
	logf    func(string, ...any)
}

func (h *testHost) ConfigPath() string                       { return h.path }
func (h *testHost) ManagerID() string                        { return h.manager }
func (h *testHost) Store() assistantwire.LocalConnectorStore { return h.store }
func (*testHost) Language() string                           { return "en" }
func (h *testHost) InboxBlocked(string) bool                 { return h.blocked }
func (*testHost) OwnerConfirmed(context.Context) bool        { return false }
func (h *testHost) Logf(format string, args ...any) {
	if h.logf != nil {
		h.logf(format, args...)
	}
}
func (h *testHost) SendToSession(_ context.Context, machine wireids.MachineID, session wireids.SessionID, receipt, text string) error {
	return h.send(string(machine), string(session), receipt, text)
}

func fixture(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("testdata/forge")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func newPollTest(t *testing.T) (provider, *testHost, string) {
	t.Helper()
	p := exampleProvider(t)
	p.log, p.comment = nil, nil
	dir := t.TempDir()
	p.list = []string{fixture(t), "events", dir}
	host := &testHost{store: &memoryStore{values: make(map[string]json.RawMessage)}}
	return p, host, dir
}

func loadSource(p provider, host *testHost) *source {
	return newSource(p, host.store, host).(*source)
}

func writeEvents(t *testing.T, dir string, events ...event) {
	t.Helper()
	rows := make([]map[string]any, 0, len(events))
	for _, e := range events {
		rows = append(rows, map[string]any{
			"id": e.ID, "repo": map[string]string{"full_name": e.Repo}, "author": map[string]string{"login": e.Author},
			"updated_at": e.UpdatedAt, "url": e.URL, "kind": e.Kind, "thread": e.Thread,
		})
	}
	raw, err := json.Marshal(map[string]any{"items": rows})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "events.json"), string(raw))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func testEvent(id, author, thread string, at time.Time) event {
	return event{ID: id, Repo: "team/project", Author: author, UpdatedAt: at,
		URL: "https://example.com/team/project/pulls/1", Kind: "review", Thread: thread}
}

func TestPollingColdStartFilterAndRestart(t *testing.T) {
	p, host, dir := newPollTest(t)
	now := time.Now().UTC()
	at := now.Add(-time.Hour)
	old := testEvent("1", "reviewer", "team/project#1", at)
	base := testEvent("2", "reviewer", "team/project#2", at)
	writeEvents(t, dir, base, old)
	s := loadSource(p, host)
	if changed, err := s.poll(t.Context(), now); changed || err != nil {
		t.Fatalf("cold poll = %v, %v", changed, err)
	}
	state, err := s.state(t.Context())
	if err != nil || !state.Initialized || state.Watermark != base.cursor() || len(state.Inbox) != 0 || !state.Seen[base.receipt(p.id)] {
		t.Fatalf("cold state = %+v, %v", state, err)
	}

	newest := testEvent("3", "reviewer", "team/project#3", at)
	self := testEvent("4", "OWNER", "team/project#4", at.Add(time.Second))
	bot := testEvent("5", "robot[BOT]", "team/project#5", at.Add(time.Second))
	namedBot := testEvent("6", "ci-service", "team/project#6", at.Add(time.Second))
	writeEvents(t, dir, namedBot, base, newest, bot, newest, self)
	if changed, err := s.poll(t.Context(), now.Add(time.Minute)); !changed || err != nil {
		t.Fatalf("warm poll = %v, %v", changed, err)
	}
	rows, err := s.Collect(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Last != newest.receipt(p.id) || rows[0].Tier != connectorwire.TierFYI {
		t.Fatalf("first collection = %+v, %v", rows, err)
	}
	restarted := loadSource(p, host)
	if changed, err := restarted.poll(t.Context(), now.Add(2*time.Minute)); changed || err != nil {
		t.Fatalf("restart poll = %v, %v", changed, err)
	}

	// The same id at a newer timestamp is a distinct event.
	updated := newest
	updated.UpdatedAt = at.Add(2 * time.Second)
	writeEvents(t, dir, newest, updated, updated)
	if changed, err := restarted.poll(t.Context(), now.Add(3*time.Minute)); !changed || err != nil {
		t.Fatalf("updated poll = %v, %v", changed, err)
	}
	rows, err = restarted.Collect(t.Context())
	if err != nil || len(rows) != 2 || rows[0].Last != newest.receipt(p.id) || rows[1].Last != updated.receipt(p.id) {
		t.Fatalf("restart collection = %+v, %v", rows, err)
	}
}

func TestPollAcceptsUnseenLowerIDAtWatermark(t *testing.T) {
	p, host, dir := newPollTest(t)
	now := time.Now().UTC()
	base := testEvent("z", "reviewer", "team/project#1", now)
	late := testEvent("a", "reviewer", "team/project#2", now)
	writeEvents(t, dir, base)
	if _, err := loadSource(p, host).poll(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	writeEvents(t, dir, late, base)
	for _, wantChanged := range []bool{true, false} {
		s := loadSource(p, host)
		if changed, err := s.poll(t.Context(), now); changed != wantChanged || err != nil {
			t.Fatalf("poll = %v, %v; want change %v", changed, err, wantChanged)
		}
		state, err := s.state(t.Context())
		if err != nil || len(state.Inbox) != 1 || state.Inbox[0].Receipt != late.receipt(p.id) || state.Watermark != base.cursor() {
			t.Fatalf("watermark or late receipt lost: %+v, %v", state, err)
		}
	}
}

func TestPollCommitsAndDrainsFullQueuePrefix(t *testing.T) {
	p, host, dir := newPollTest(t)
	p.mode = modeAgent
	now := time.Now().UTC()
	writeEvents(t, dir)
	s := loadSource(p, host)
	if _, err := s.poll(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	events := make([]event, queueLimit+1)
	for i := range events {
		events[i] = testEvent(fmt.Sprintf("%04d", i), "reviewer", "team/project#1", now.Add(time.Duration(i)*time.Second))
	}
	writeEvents(t, dir, events...)
	if _, err := s.poll(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	state, err := s.state(t.Context())
	if err != nil || len(state.Pending) != queueLimit || state.Watermark != events[queueLimit-1].cursor() {
		t.Fatalf("first poll: queued=%d watermark=%+v err=%v", len(state.Pending), state.Watermark, err)
	}
	var sent []string
	host.send = func(_, _, receipt, _ string) error {
		sent = append(sent, receipt)
		if len(sent) > 1 {
			return errors.New("subscribed session unavailable")
		}
		return nil
	}
	if _, err := s.sendPending(t.Context()); err == nil || len(sent) != 2 || sent[0] != state.Pending[0].DeliveryReceipt {
		t.Fatalf("drain: receipts=%v err=%v", sent, err)
	}
	if _, err := s.poll(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	state, err = s.state(t.Context())
	last := events[queueLimit]
	if err != nil || len(state.Pending) != queueLimit || state.Watermark != last.cursor() ||
		state.Pending[0].Receipt != events[1].receipt(p.id) || state.Pending[queueLimit-1].Receipt != last.receipt(p.id) {
		t.Fatalf("second poll: queued=%d watermark=%+v err=%v", len(state.Pending), state.Watermark, err)
	}
}

func TestAuthExpiredNoticeIsDeduplicatedUntilRecovery(t *testing.T) {
	p, host, dir := newPollTest(t)
	now := time.Now().UTC()
	expired := filepath.Join(dir, "expired")
	writeFile(t, expired, "")
	s := loadSource(p, host)
	if changed, err := s.poll(t.Context(), now); !changed || err != nil {
		t.Fatalf("first expiry = %v, %v", changed, err)
	}
	restarted := loadSource(p, host)
	if changed, err := restarted.poll(t.Context(), now.Add(time.Minute)); changed || err != nil {
		t.Fatalf("repeated expiry = %v, %v", changed, err)
	}
	rows, err := restarted.Collect(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Kind != authKind || !strings.Contains(rows[0].Title, "Sample Forge") ||
		strings.Contains(rows[0].Preview, "login expired") {
		t.Fatalf("auth notice = %+v, %v", rows, err)
	}
	if err := os.Remove(expired); err != nil {
		t.Fatal(err)
	}
	writeEvents(t, dir, testEvent("1", "someone", "team/project#1", now))
	if changed, err := restarted.poll(t.Context(), now.Add(2*time.Minute)); changed || err != nil {
		t.Fatalf("first successful poll = %v, %v", changed, err)
	}
	writeFile(t, expired, "")
	if changed, err := restarted.poll(t.Context(), now.Add(3*time.Minute)); !changed || err != nil {
		t.Fatalf("second episode = %v, %v", changed, err)
	}
	rows, err = restarted.Collect(t.Context())
	if err != nil || len(rows) != 2 || rows[0].Thread != rows[1].Thread || rows[0].Last == rows[1].Last {
		t.Fatalf("notice episodes = %+v, %v", rows, err)
	}
}

func TestAgentDeliveryRetriesWithSameReceiptAndFallsBackToAdvice(t *testing.T) {
	p, host, dir := newPollTest(t)
	p.mode = modeAgent
	now := time.Now().UTC()
	writeEvents(t, dir)
	s := loadSource(p, host)
	if _, err := s.poll(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	routed := testEvent("1", "reviewer", "team/project#1", now)
	fallback := testEvent("2", "reviewer", "team/project#2", now)
	writeEvents(t, dir, routed, fallback)
	host.store.fail = true
	if dirty, err := s.poll(t.Context(), now); dirty || err == nil {
		t.Fatalf("failed commit = %v, %v", dirty, err)
	}
	host.store.fail = false
	if dirty, err := s.poll(t.Context(), now); !dirty || err != nil {
		t.Fatalf("retry = %v, %v", dirty, err)
	}
	inbox, err := s.Collect(t.Context())
	if err != nil || len(inbox) != 1 || inbox[0].Last != fallback.receipt(p.id) ||
		inbox[0].Tier != connectorwire.TierAction || !strings.Contains(inbox[0].Context, "read-only") {
		t.Fatalf("fallback = %+v, %v", inbox, err)
	}
	var receipts []string
	host.send = func(machine, session, receipt, text string) error {
		if machine != "machine" || session != "session" || !strings.Contains(text, routed.Thread) {
			t.Errorf("delivery = %s/%s, %s", machine, session, text)
		}
		receipts = append(receipts, receipt)
		if len(receipts) == 1 {
			return errors.New("response lost")
		}
		return nil
	}
	if _, err := s.sendPending(t.Context()); err == nil {
		t.Fatal("delivery failure was swallowed")
	}
	restarted := loadSource(p, host)
	for range 2 {
		if _, err := restarted.sendPending(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	wantReceipt := deliveryReceipt(host.ManagerID(), routed.receipt(p.id), p.subscriptions[routed.Thread])
	if !slices.Equal(receipts, []string{wantReceipt, wantReceipt}) {
		t.Fatalf("send receipts = %v", receipts)
	}
}

func TestForgeDeliveryReceiptScopesQueuedEvents(t *testing.T) {
	now := time.Now().UTC()
	p, host, dir := newPollTest(t)
	p.mode = modeAgent
	e := testEvent("1", "reviewer", "team/project#1", now)
	writeEvents(t, dir, e)
	base := p.subscriptions[e.Thread]
	var receipts []string
	for _, tc := range []struct {
		manager, provider string
		target            sessionRef
	}{
		{"manager-a", "source", base},
		{"manager-a", "source", base},
		{"manager-b", "source", base},
		{"manager-a", "different", base},
		{"manager-a", "source", sessionRef{"another-machine", base.session}},
		{"manager-a", "source", sessionRef{base.machine, "another-session"}},
	} {
		host.manager, p.id, p.subscriptions[e.Thread] = tc.manager, tc.provider, tc.target
		s := loadSource(p, host)
		if err := s.edit(t.Context(), func(state *pollState) error {
			*state = pollState{Initialized: true}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.poll(t.Context(), now); err != nil {
			t.Fatal(err)
		}
		host.send = func(_, _, receipt, _ string) error {
			receipts = append(receipts, receipt)
			return nil
		}
		if _, err := s.sendPending(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(receipts) != 6 || receipts[0] != receipts[1] {
		t.Fatalf("expected stable receipt for identical deliveries, got %v", receipts)
	}
	unique := make(map[string]bool)
	for _, receipt := range receipts {
		unique[receipt] = true
	}
	if len(unique) != 5 {
		t.Fatalf("manager, provider, machine or session shared receipts: %v", receipts)
	}
}

func TestLegacyCommentArgumentDisablesOnlyThatOperation(t *testing.T) {
	var root struct {
		Providers []map[string]json.RawMessage `json:"providers"`
	}
	if err := json.Unmarshal([]byte(exampleConfig), &root); err != nil {
		t.Fatal(err)
	}
	readOnly := make(map[string]json.RawMessage)
	for key, value := range root.Providers[0] {
		readOnly[key] = value
	}
	readOnly["id"] = json.RawMessage(`"readonly"`)
	delete(readOnly, "post_comment")
	root.Providers = append(root.Providers, readOnly)
	root.Providers[0]["post_comment"] = json.RawMessage(`["forge","comment","--thread","{thread}","--body","{body}"]`)
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	_, host, dir := newPollTest(t)
	host.path = filepath.Join(dir, "providers.json")
	writeFile(t, host.path, string(raw))
	var log string
	host.logf = func(format string, args ...any) { log = fmt.Sprintf(format, args...) }
	providers, err := Provider(host)
	if err != nil || len(providers) != 2 {
		t.Fatalf("legacy comment stopped providers from loading: %v, %v", providers, err)
	}
	for _, p := range providers {
		caps := p.Manifest().Capabilities
		if slices.Contains(caps, connectorwire.CapActions) || !slices.Contains(caps, connectorwire.CapTools) {
			t.Fatalf("unexpected capabilities for %s: %v", p.ID(), caps)
		}
	}
	if !strings.Contains(log, "post_comment disabled") || !strings.Contains(log, "$.providers[0].post_comment[5]") {
		t.Fatalf("missing diagnostic for disabled operation: %q", log)
	}
}

func TestForgeLegacyPendingDeliveryRetainsItsReceipt(t *testing.T) {
	p, host, _ := newPollTest(t)
	p.mode = modeAgent
	now := time.Now().UTC()
	e := testEvent("1", "reviewer", "team/project#1", now)
	target := p.subscriptions[e.Thread]
	s := loadSource(p, host)
	if err := s.edit(t.Context(), func(state *pollState) error {
		state.Pending = []pendingEvent{{
			Receipt: e.receipt(p.id), Event: e, Received: now, Machine: target.machine, Session: target.session,
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	host.send = func(_, _, receipt, _ string) error {
		if receipt != "forge-"+e.receipt(p.id) {
			t.Errorf("upgrading changed the existing receipt to %q", receipt)
		}
		return assistantwire.ErrSessionDeliveryUnconfirmed
	}
	if _, err := s.sendPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := s.state(t.Context())
	if err != nil || len(state.Pending) != 0 || len(state.Uncertain) != 1 {
		t.Fatalf("legacy receipt was not set aside: %+v, %v", state, err)
	}
}

func TestForgeLegacyReceiptCollisionPersistsScopedReplacement(t *testing.T) {
	p, host, _ := newPollTest(t)
	p.mode, host.manager = modeAgent, "second-manager"
	now := time.Now().UTC()
	e := testEvent("1", "reviewer", "team/project#1", now)
	target := p.subscriptions[e.Thread]
	key := e.receipt(p.id)
	s := loadSource(p, host)
	if err := s.edit(t.Context(), func(state *pollState) error {
		state.Pending = []pendingEvent{{
			Receipt: key, Event: e, Received: now, Machine: target.machine, Session: target.session,
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var receipts []string
	scoped := deliveryReceipt(host.manager, key, target)
	host.send = func(machine, session, receipt, _ string) error {
		receipts = append(receipts, receipt)
		if machine != target.machine.String() || session != target.session.String() {
			t.Fatalf("delivery changed its destination to %s/%s", machine, session)
		}
		switch len(receipts) {
		case 1:
			return assistantwire.ErrSessionDeliveryReceiptConflict
		case 2:
			state, err := s.state(t.Context())
			if err != nil || len(state.Pending) != 1 || state.Pending[0].DeliveryReceipt != scoped {
				t.Fatalf("replacement was not persisted before sending: %+v, %v", state, err)
			}
			return errors.New("reply lost")
		default:
			return nil
		}
	}
	if _, err := s.sendPending(t.Context()); err == nil {
		t.Fatal("failed delivery was not left pending")
	}
	s = loadSource(p, host)
	if _, err := s.sendPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"forge-" + key, scoped, scoped}; !slices.Equal(receipts, want) {
		t.Fatalf("receipts = %q, want %q", receipts, want)
	}
	state, err := s.state(t.Context())
	if err != nil || len(state.Pending)+len(state.Uncertain)+len(state.Inbox) != 0 {
		t.Fatalf("settled delivery left an event behind: %+v, %v", state, err)
	}
}

func TestRefusedForgeDeliveryFallsBackAfterSubscriptionChange(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy receipt: %t", legacy), func(t *testing.T) {
			p, host, _ := newPollTest(t)
			p.mode = modeAgent
			now := time.Now().UTC()
			e := testEvent("1", "reviewer", "team/project#1", now)
			target := p.subscriptions[e.Thread]
			item := pendingEvent{
				Receipt: e.receipt(p.id), Event: e, Received: now, Machine: target.machine, Session: target.session,
			}
			if !legacy {
				item.DeliveryReceipt = deliveryReceipt(host.manager, item.Receipt, target)
			}
			s := loadSource(p, host)
			if err := s.edit(t.Context(), func(state *pollState) error {
				state.Pending = []pendingEvent{item}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			host.send = func(_, _, _, _ string) error { return assistantwire.ErrSessionDeliveryRefused }
			if changed, err := s.sendPending(t.Context()); changed || err == nil {
				t.Fatalf("offline drain = %v, %v", changed, err)
			}
			state, err := s.state(t.Context())
			if err != nil || len(state.Pending) != 1 || !state.Pending[0].Refused || state.Pending[0].Attempted {
				t.Fatalf("definite refusal was not recorded: %+v, %v", state, err)
			}
			p.subscriptions[e.Thread] = sessionRef{target.machine, "other-session"}
			s = loadSource(p, host)
			host.send = func(_, _, _, _ string) error {
				t.Fatal("refused event was sent after the subscription changed")
				return nil
			}
			if changed, err := s.sendPending(t.Context()); !changed || err != nil {
				t.Fatalf("fallback drain = %v, %v", changed, err)
			}
			state, err = s.state(t.Context())
			if err != nil || len(state.Pending) != 0 || len(state.Uncertain) != 0 ||
				len(state.Inbox) != 1 || state.Inbox[0].Receipt != item.Receipt || !state.Inbox[0].Advise {
				t.Fatalf("fallback state = %+v, %v", state, err)
			}
		})
	}
}

func TestForgePreDispatchRefusalsPreserveDeliveryEvidence(t *testing.T) {
	preDispatch := assistantwire.ErrSessionDeliveryNotDispatched
	refused := assistantwire.ErrSessionDeliveryRefused
	unknown := errors.New("hub reply lost")
	for _, tc := range []struct {
		name      string
		attempts  []error
		legacy    bool
		wantInbox bool
	}{
		{name: "repeated pre-dispatch refusals", attempts: []error{preDispatch, preDispatch}, wantInbox: true},
		{name: "ledger refusal followed by pre-dispatch refusal", attempts: []error{refused, preDispatch}, legacy: true, wantInbox: true},
		{name: "ambiguous retry after a pre-dispatch refusal", attempts: []error{preDispatch, unknown}},
		{name: "pre-dispatch refusal after an ambiguous attempt", attempts: []error{unknown, preDispatch}},
		{name: "pre-upgrade receipt without attempt history", attempts: []error{preDispatch}, legacy: true},
		{name: "ledger resolves an ambiguous attempt", attempts: []error{unknown, refused, preDispatch}, wantInbox: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, host, _ := newPollTest(t)
			p.mode = modeAgent
			now := time.Now().UTC()
			e := testEvent("1", "reviewer", "team/project#1", now)
			target := p.subscriptions[e.Thread]
			item := pendingEvent{Receipt: e.receipt(p.id), Event: e, Received: now, Machine: target.machine, Session: target.session}
			if !tc.legacy {
				item.DeliveryReceipt = deliveryReceipt(host.manager, item.Receipt, target)
			}
			s := loadSource(p, host)
			if err := s.edit(t.Context(), func(state *pollState) error {
				state.Pending = []pendingEvent{item}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, outcome := range tc.attempts {
				host.send = func(_, _, _, _ string) error { return outcome }
				if changed, err := loadSource(p, host).sendPending(t.Context()); changed || err == nil {
					t.Fatalf("retry drain = %v, %v", changed, err)
				}
			}
			p.subscriptions[e.Thread] = sessionRef{target.machine, "other-session"}
			s = loadSource(p, host)
			host.send = func(_, _, _, _ string) error {
				t.Fatal("queued event was sent to the new subscription")
				return nil
			}
			if changed, err := s.sendPending(t.Context()); changed != tc.wantInbox || err != nil {
				t.Fatalf("subscription change drain = %v, %v, want inbox = %v", changed, err, tc.wantInbox)
			}
			state, err := s.state(t.Context())
			if err != nil || len(state.Pending) != 0 || len(state.Inbox)+len(state.Uncertain) != 1 {
				t.Fatalf("state = %+v, %v", state, err)
			}
			if tc.wantInbox {
				if len(state.Inbox) != 1 || state.Inbox[0].Receipt != item.Receipt || !state.Inbox[0].Advise {
					t.Fatalf("Inbox fallback = %+v", state.Inbox)
				}
			} else if len(state.Uncertain) != 1 || state.Uncertain[0].Receipt != item.Receipt {
				t.Fatalf("uncertain delivery = %+v", state.Uncertain)
			}
		})
	}
}

func TestUnconfirmedForgeDeliveryDoesNotBlockLaterEvents(t *testing.T) {
	for _, subscriptionChanges := range []bool{false, true} {
		t.Run(fmt.Sprintf("subscription changes: %t", subscriptionChanges), func(t *testing.T) {
			p, host, dir := newPollTest(t)
			p.mode = modeAgent
			now := time.Now().UTC()
			writeEvents(t, dir)
			s := loadSource(p, host)
			if _, err := s.poll(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			first := testEvent("1", "reviewer", "team/project#1", now)
			second := testEvent("2", "reviewer", first.Thread, now)
			writeEvents(t, dir, first, second)
			if _, err := s.poll(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			var received []string
			host.send = func(_, _, receipt, _ string) error {
				received = append(received, receipt)
				if len(received) == 1 {
					if subscriptionChanges {
						return errors.New("hub reply lost")
					}
					return assistantwire.ErrSessionDeliveryUnconfirmed
				}
				return nil
			}
			_, err := s.sendPending(t.Context())
			if (err != nil) != subscriptionChanges {
				t.Fatalf("first drain: %v", err)
			}
			if subscriptionChanges {
				delete(p.subscriptions, first.Thread)
			}
			s = loadSource(p, host)
			if _, err := s.sendPending(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, err := s.state(t.Context())
			if err != nil || len(state.Pending) != 0 || len(state.Uncertain) != 1 ||
				state.Uncertain[0].Event.ID != first.ID {
				t.Fatalf("state after restart: %+v err=%v", state, err)
			}
			if subscriptionChanges {
				if len(received) != 1 || len(state.Inbox) != 1 || state.Inbox[0].Event.ID != second.ID {
					t.Fatalf("attempted delivery was replayed or moved to Inbox: sent=%v, inbox=%+v", received, state.Inbox)
				}
			} else if len(received) != 2 || received[0] == received[1] || len(state.Inbox) != 0 {
				t.Fatalf("later delivery stalled or receipt replayed: sent=%v, inbox=%+v", received, state.Inbox)
			}
		})
	}
}
