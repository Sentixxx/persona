package extmgr

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// fakeDropClock is a deterministic clock for the drop-log limiter tests: no real
// sleeps, window expiry is advanced explicitly.
type fakeDropClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeDropClock() *fakeDropClock {
	return &fakeDropClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeDropClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeDropClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestDropLogLimiterFirstDropEmitsImmediately(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, dropLogMaxKeys, clk.now)
	emit, suppressed := l.note(dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: "src"})
	if !emit || suppressed != 0 {
		t.Fatalf("first drop must emit immediately with no suppression, got emit=%v suppressed=%d", emit, suppressed)
	}
}

func TestDropLogLimiterFoldsRepeatsWithinWindow(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, dropLogMaxKeys, clk.now)
	key := dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: "src"}
	if emit, _ := l.note(key); !emit {
		t.Fatal("first drop must emit")
	}
	for i := 0; i < 99; i++ {
		clk.advance(10 * time.Millisecond) // still inside the 1m window
		if emit, sup := l.note(key); emit || sup != 0 {
			t.Fatalf("repeat %d inside window must be folded silently, got emit=%v sup=%d", i+2, emit, sup)
		}
	}
	if got := l.entries[key].suppressed; got != 99 {
		t.Fatalf("expected 99 folded repeats, entry counter=%d", got)
	}
}

func TestDropLogLimiterReplaysSuppressedCountAfterWindow(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, dropLogMaxKeys, clk.now)
	key := dropLogKey{extension: "ext", kind: dropLogAPIBroadcast, target: "evt"}
	if emit, _ := l.note(key); !emit {
		t.Fatal("first drop must emit")
	}
	// 42 repeats inside the first window.
	for i := 0; i < 42; i++ {
		clk.advance(time.Second)
		if emit, _ := l.note(key); emit {
			t.Fatalf("repeat %d inside window must not emit", i+1)
		}
	}
	// Past the cooldown: the next drop prints and carries the folded count.
	clk.advance(20 * time.Second) // total elapsed 62s
	emit, suppressed := l.note(key)
	if !emit {
		t.Fatal("first drop after window expiry must emit")
	}
	if suppressed != 42 {
		t.Fatalf("expected 42 suppressed reported on replay, got %d", suppressed)
	}
	if suffix := l.suppressionSuffix(suppressed); suffix != " (suppressed 42 similar drops in the last 1m)" {
		t.Fatalf("unexpected suffix %q", suffix)
	}
	// The new window starts clean: repeats are folded again with no report.
	for i := 0; i < 5; i++ {
		clk.advance(time.Second)
		if emit, sup := l.note(key); emit || sup != 0 {
			t.Fatalf("new-window repeat must fold silently, got emit=%v sup=%d", emit, sup)
		}
	}
	// A later replay reports only the new window's 5.
	clk.advance(time.Minute)
	if emit, suppressed := l.note(key); !emit || suppressed != 5 {
		t.Fatalf("expected replay with 5 suppressed from the new window, got emit=%v sup=%d", emit, suppressed)
	}
}

func TestDropLogLimiterKeysAreIndependent(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, dropLogMaxKeys, clk.now)
	a := dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: "source-a"}
	b := dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: "source-b"}
	c := dropLogKey{extension: "ext", kind: dropLogAPIBroadcast, target: "source-a"} // same target, other gate
	for _, k := range []dropLogKey{a, b, c} {
		if emit, _ := l.note(k); !emit {
			t.Fatalf("first drop for %+v must emit", k)
		}
	}
	for i := 0; i < 30; i++ {
		if emit, _ := l.note(a); emit {
			t.Fatal("a repeats must fold")
		}
	}
	// b and c still emit their own first-after-window? No: within their window
	// they are also folded on repeat; their counters must be independent.
	if got := l.entries[a].suppressed; got != 30 {
		t.Fatalf("a counter=%d want 30", got)
	}
	if got := l.entries[b].suppressed; got != 0 {
		t.Fatalf("b counter=%d want 0 (never repeated)", got)
	}
	if got := l.entries[c].suppressed; got != 0 {
		t.Fatalf("c counter=%d want 0 (kind separates keys)", got)
	}
	clk.advance(2 * time.Minute)
	if emit, sup := l.note(b); !emit || sup != 0 {
		t.Fatalf("b replay after idle window should emit with 0 suppressed, got emit=%v sup=%d", emit, sup)
	}
	if emit, sup := l.note(c); !emit || sup != 0 {
		t.Fatalf("c replay after idle window should emit with 0 suppressed, got emit=%v sup=%d", emit, sup)
	}
	if emit, sup := l.note(a); !emit || sup != 30 {
		t.Fatalf("a replay should report its 30 folded, got emit=%v sup=%d", emit, sup)
	}
}

func TestDropLogLimiterBoundedByEviction(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, 8, clk.now)
	for i := 0; i < 100; i++ {
		k := dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: fmt.Sprintf("random-%d", i)}
		if emit, _ := l.note(k); !emit {
			t.Fatalf("new key %d must emit", i)
		}
		if got := l.len(); got > 8 {
			t.Fatalf("tracker grew to %d keys above cap 8", got)
		}
	}
	if got := l.len(); got != 8 {
		t.Fatalf("expected exactly cap 8 entries, got %d", got)
	}

	// With advancing clocks the stalest entry is evicted first.
	clk2 := newFakeDropClock()
	l2 := newDropLogLimiter(time.Minute, 3, clk2.now)
	keys := make([]dropLogKey, 4)
	for i := range keys {
		keys[i] = dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: fmt.Sprintf("k%d", i)}
		if emit, _ := l2.note(keys[i]); !emit {
			t.Fatalf("key %d must emit", i)
		}
		clk2.advance(time.Second)
	}
	if l2.len() != 3 {
		t.Fatalf("cap 3: len=%d", l2.len())
	}
	l2.mu.Lock()
	_, oldestEvicted := l2.entries[keys[0]]
	_, newestKept := l2.entries[keys[3]]
	l2.mu.Unlock()
	if oldestEvicted {
		t.Fatal("least-recently-seen key k0 should have been evicted")
	}
	if !newestKept {
		t.Fatal("newest key k3 should be retained")
	}
}

func TestDropLogLimiterConcurrent(t *testing.T) {
	clk := newFakeDropClock()
	l := newDropLogLimiter(time.Minute, 64, clk.now)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				var key dropLogKey
				if i%7 == 0 {
					key = dropLogKey{extension: "ext", kind: dropLogMessagingChanged, target: "hot"}
				} else {
					key = dropLogKey{extension: "ext", kind: dropLogAPIBroadcast, target: fmt.Sprintf("t-%d-%d", g, i%16)}
				}
				_, _ = l.note(key)
			}
		}(g)
	}
	wg.Wait()
	if got := l.len(); got > 64 {
		t.Fatalf("concurrent tracker exceeded cap: %d", got)
	}
}

// dropTestEnv wires a Manager with captured log lines, a fake broadcast hub and
// one registered extension declaring a messaging source and an api event.
type dropTestEnv struct {
	h    *Manager
	th   *testHub
	logs *[]string
	mu   *sync.Mutex
	clk  *fakeDropClock
	ps   *extensions
}

func newDropTestEnv(t *testing.T) *dropTestEnv {
	t.Helper()
	h := newTestManager(t)
	thValue, _ := testHubs.Load(h)
	th, _ := thValue.(*testHub)
	var mu sync.Mutex
	var logs []string
	h.opts.Logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	// New leaves h.extensions nil until Run; build it directly and wire its
	// back-reference to the Manager (as startExtensions does) without starting
	// any extension process or background loop.
	h.extensions = newExtensions(h.cfg.dir, nil, h.logf)
	h.extensions.h = h
	manifest := &extension.Manifest{
		ManifestVersion: 1,
		ID:              "demo-ext",
		Name:            "Demo extension",
		Version:         "1.0.0",
		Contributes: map[string]json.RawMessage{
			"messaging": json.RawMessage(`[{"id":"declared-source","name":"Declared source"}]`),
			"api":       json.RawMessage(`[{"id":"demo-api","prefix":"demo","events":["demo.declared"]}]`),
		},
	}
	if err := h.extensions.reg.AddHubJSON(manifest, nil, true); err != nil {
		t.Fatal(err)
	}
	clk := newFakeDropClock()
	h.extensions.dropLogs = dropLogLimiter{window: time.Minute, maxKeys: dropLogMaxKeys, now: clk.now}
	return &dropTestEnv{h: h, th: th, logs: &logs, mu: &mu, clk: clk, ps: h.extensions}
}

func (e *dropTestEnv) dropLines(needle string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, l := range *e.logs {
		if strings.Contains(l, needle) {
			out = append(out, l)
		}
	}
	return out
}

func (e *dropTestEnv) broadcastCount() int {
	e.th.mu.Lock()
	defer e.th.mu.Unlock()
	return len(e.th.broadcasts)
}

// stopMessagingTimer prevents the coalesce timer of a deliberately admitted
// event from firing after the test.
func (e *dropTestEnv) stopMessagingTimer() {
	c := &e.ps.messaging
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.pending = nil
	c.timer = nil
}

func TestMessagingChangedDropIsFoldedAndReplaysCount(t *testing.T) {
	env := newDropTestEnv(t)
	for i := 0; i < 200; i++ {
		env.ps.messagingChanged("demo-ext", json.RawMessage(`{"source":"missing-source"}`))
	}
	lines := env.dropLines("messaging.changed for a source it does not have")
	if len(lines) != 1 {
		t.Fatalf("within one window 200 identical drops must print 1 line, got %d: %v", len(lines), lines)
	}
	if strings.Contains(lines[0], "suppressed") {
		t.Fatalf("first line must not carry a suppression note: %q", lines[0])
	}
	// The rejected event must never enter the coalesce queue.
	env.ps.messaging.mu.Lock()
	queued := len(env.ps.messaging.pending)
	env.ps.messaging.mu.Unlock()
	if queued != 0 {
		t.Fatalf("rejected messaging.changed entered the coalesce queue (%d keys)", queued)
	}

	env.clk.advance(2 * time.Minute)
	env.ps.messagingChanged("demo-ext", json.RawMessage(`{"source":"missing-source"}`))
	lines = env.dropLines("messaging.changed for a source it does not have")
	if len(lines) != 2 {
		t.Fatalf("after window expiry expect a second printed line, got %d: %v", len(lines), lines)
	}
	wantSuffix := "(suppressed 199 similar drops in the last 1m)"
	if !strings.Contains(lines[1], wantSuffix) {
		t.Fatalf("replay line must carry %q, got %q", wantSuffix, lines[1])
	}
	env.stopMessagingTimer()
}

func TestMessagingChangedDropDifferentSourcesIndependent(t *testing.T) {
	env := newDropTestEnv(t)
	for _, src := range []string{"missing-a", "missing-b"} {
		for i := 0; i < 100; i++ {
			env.ps.messagingChanged("demo-ext", json.RawMessage(fmt.Sprintf(`{"source":%q}`, src)))
		}
	}
	lines := env.dropLines("messaging.changed for a source it does not have")
	if len(lines) != 2 {
		t.Fatalf("two distinct targets must each print their first line: got %d: %v", len(lines), lines)
	}
	for _, src := range []string{"missing-a", "missing-b"} {
		found := false
		for _, l := range lines {
			if strings.Contains(l, fmt.Sprintf(`(%q)`, src)) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected a first drop line naming source %q in %v", src, lines)
		}
	}
	env.stopMessagingTimer()
}

func TestAPIBroadcastUndeclaredIsFoldedAndNeverForwarded(t *testing.T) {
	env := newDropTestEnv(t)
	for i := 0; i < 50; i++ {
		env.ps.apiBroadcast("demo-ext", json.RawMessage(`{"type":"demo.undeclared","seq":`+fmt.Sprint(i)+`}`))
	}
	if n := env.broadcastCount(); n != 0 {
		t.Fatalf("undeclared api.broadcast events must never be forwarded, got %d broadcasts", n)
	}
	lines := env.dropLines("api.broadcast of a type it did not declare")
	if len(lines) != 1 {
		t.Fatalf("50 identical undeclared drops must print 1 line, got %d: %v", len(lines), lines)
	}
	env.clk.advance(2 * time.Minute)
	env.ps.apiBroadcast("demo-ext", json.RawMessage(`{"type":"demo.undeclared"}`))
	if n := env.broadcastCount(); n != 0 {
		t.Fatalf("post-window undeclared event must still be rejected, got %d broadcasts", n)
	}
	lines = env.dropLines("api.broadcast of a type it did not declare")
	if len(lines) != 2 {
		t.Fatalf("expect replay line after window, got %d: %v", len(lines), lines)
	}
	wantSuffix := "(suppressed 49 similar drops in the last 1m)"
	if !strings.Contains(lines[1], wantSuffix) {
		t.Fatalf("replay line must carry %q, got %q", wantSuffix, lines[1])
	}
}

func TestAPIBroadcastDeclaredTypeIsStillForwarded(t *testing.T) {
	env := newDropTestEnv(t)
	env.ps.apiBroadcast("demo-ext", json.RawMessage(`{"type":"demo.declared","hello":"world"}`))
	if n := env.broadcastCount(); n != 1 {
		t.Fatalf("declared api.broadcast must be forwarded exactly once, got %d", n)
	}
	env.th.mu.Lock()
	msg := env.th.broadcasts[0]
	env.th.mu.Unlock()
	if msg["type"] != "demo.declared" {
		t.Fatalf("forwarded message type=%v want demo.declared", msg["type"])
	}
	if lines := env.dropLines("did not declare"); len(lines) != 0 {
		t.Fatalf("declared event must not log a drop: %v", lines)
	}
}

func TestDropLogLimiterZeroValueUsable(t *testing.T) {
	var l dropLogLimiter
	emit, _ := l.note(dropLogKey{extension: "e", kind: dropLogMessagingChanged, target: "s"})
	if !emit {
		t.Fatal("zero-value limiter must emit the first drop")
	}
	if l.effectiveWindow() != time.Minute {
		t.Fatalf("zero-value window default=%v want 1m", l.effectiveWindow())
	}
}
