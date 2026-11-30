package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

func TestPinsNotSentWhenUnreadable(t *testing.T) {
	h := newTestHub(t)
	st := &failingMutes{settingsStore: settingsStore{vals: map[string][]byte{}}, fail: true}
	h.store = st
	if err := st.PutSetting(context.Background(), "pins", Pins{Spaces: []string{"m/app"}, Sessions: []string{"m/s1"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.pinsEvent(); ok {
		t.Fatal("unreadable pins would be sent")
	}
	st.fail = false
	p, ok := h.pinsEvent()
	if !ok || p.Pins == nil || !slices.Equal(p.Pins.Spaces, []string{"m/app"}) || !slices.Equal(p.Pins.Sessions, []string{"m/s1"}) {
		t.Fatalf("pins once readable: %+v %v", p.Pins, ok)
	}
	st.fail = true // kept in memory once read
	if p, ok := h.pinsEvent(); !ok || !slices.Equal(p.Pins.Sessions, []string{"m/s1"}) {
		t.Fatalf("pins read before: %+v %v", p.Pins, ok)
	}
}

type pinsManager struct {
	c     *bus.Client
	hello *assistantwire.Pins
	pins  chan string
}

func connectPinsManager(t *testing.T, h *Hub, srv *httptest.Server, id string, during func()) *pinsManager {
	t.Helper()
	m := &pinsManager{pins: make(chan string, 16)}
	m.c = &bus.Client{
		Hub:         srv.URL,
		Token:       busToken(t, h, id, id),
		HelloMethod: busHello,
		HelloParams: func() any { return map[string]any{"id": id} },
		OnHello: func(res json.RawMessage) error {
			var reply busHelloReply
			if err := json.Unmarshal(res, &reply); err != nil {
				return err
			}
			m.hello = reply.Pins
			if during != nil {
				during()
			}
			return nil
		},
		OnRequest: echoService,
		OnEvent: func(event string, params json.RawMessage) {
			if event == assistantwire.EventPins {
				m.pins <- string(params)
			}
		},
		Backoff:    20 * time.Millisecond,
		MaxBackoff: 300 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = m.c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	if err := m.c.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *pinsManager) next(d time.Duration) (string, bool) {
	select {
	case s := <-m.pins:
		return s, true
	case <-time.After(d):
		return "", false
	}
}

func (m *pinsManager) say(t *testing.T) {
	t.Helper()
	if err := m.c.Peer().Notify("test.event", map[string]any{}); err != nil {
		t.Fatal(err)
	}
}

func putPins(t *testing.T, h *Hub, store settingsPutter, sessions ...string) {
	t.Helper()
	p := Pins{Spaces: []string{}, Sessions: nonNilStrings(sessions)}
	if err := store.PutSetting(context.Background(), "pins", p); err != nil {
		t.Error(err)
		return
	}
	h.pinsMu.Lock()
	h.pins = &p
	h.pinsMu.Unlock()
	h.pinsChanged()
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func TestPinsGoAgainAfterTheHandshake(t *testing.T) {
	h, srv, store := newBusHub(t)
	t.Cleanup(func() { _, _ = store.TakeSetting(context.Background(), "pins", &Pins{}) })
	putPins(t, h, store)

	m := connectPinsManager(t, h, srv, "assistant", func() { putPins(t, h, store, "m/s1") })
	if m.hello == nil || len(m.hello.Sessions) != 0 {
		t.Fatalf("the hello's pins: %+v", m.hello)
	}
	if s, ok := m.next(10 * time.Second); !ok || !strings.Contains(s, "m/s1") {
		t.Fatalf("the change's fleet.pins: %q %v", s, ok)
	}
	m.say(t)
	if s, ok := m.next(10 * time.Second); !ok || !strings.Contains(s, "m/s1") {
		t.Fatalf("the pins after its first word: %q %v", s, ok)
	}
	m.say(t)
	if s, ok := m.next(300 * time.Millisecond); ok {
		t.Fatalf("the pins again after a second word: %q", s)
	}

	// Non-default manager receives only its own machines' pins (none here).
	d := connectPinsManager(t, h, srv, "desk", nil)
	if d.hello == nil || len(d.hello.Sessions) != 0 || d.hello.Sessions == nil {
		t.Fatalf("a non-default manager's hello pins: %+v", d.hello)
	}
	d.say(t)
	if s, ok := d.next(10 * time.Second); !ok || strings.Contains(s, "m/s1") {
		t.Fatalf("a non-default manager after its first word: %q %v", s, ok)
	}
}

type flakyPins struct {
	Store
	fail atomic.Bool
}

func (s *flakyPins) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == "pins" && s.fail.Load() {
		return false, errors.New("database hiccup")
	}
	return s.Store.Setting(ctx, key, out)
}

func TestPinsRetriedWhenUnreadableAtTheHandshake(t *testing.T) {
	h, srv, store := newBusHub(t)
	t.Cleanup(func() { _, _ = store.TakeSetting(context.Background(), "pins", &Pins{}) })
	if err := store.PutSetting(context.Background(), "pins", Pins{Spaces: []string{}, Sessions: []string{"m/s1"}}); err != nil {
		t.Fatal(err)
	}
	every, tries := mutesRetryEvery, mutesRetries
	mutesRetryEvery, mutesRetries = 50*time.Millisecond, 1200
	t.Cleanup(func() { mutesRetryEvery, mutesRetries = every, tries })
	h.bus.idents = store
	flaky := &flakyPins{Store: store}
	flaky.fail.Store(true)
	h.store = flaky

	m := connectPinsManager(t, h, srv, "assistant", nil)
	if m.hello != nil {
		t.Fatalf("unreadable pins in the hello: %+v", m.hello)
	}
	m.say(t)
	if s, ok := m.next(300 * time.Millisecond); ok {
		t.Fatalf("unreadable pins sent: %q", s)
	}
	flaky.fail.Store(false)
	if s, ok := m.next(10 * time.Second); !ok || !strings.Contains(s, "m/s1") {
		t.Fatalf("the pins once readable: %q %v", s, ok)
	}
}
