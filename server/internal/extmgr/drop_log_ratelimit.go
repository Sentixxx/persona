package extmgr

import (
	"fmt"
	"sync"
	"time"
)

// The two contribution-mismatch gates (messaging.changed naming a source the
// extension's active manifest does not have, api.broadcast naming an event type
// none of its api contributions declares) are protocol enforcement: the event is
// rejected and never forwarded. A mismatched but repeatedly emitting extension
// used to write one identical drop line per event, which could flood the service
// journal. dropLogLimiter folds those repeats per (extension, gate, target).

// dropLogCooldown is the window in which identical drop lines are folded into
// a counter. The first drop of a key is always logged immediately; the first
// drop after a window elapses reports how many repeats were suppressed.
const dropLogCooldown = time.Minute

// dropLogMaxKeys bounds the tracker. An extension that invents a different
// target on every event must not grow the map without limit; when full, the
// least-recently-seen key is evicted.
const dropLogMaxKeys = 4096

// dropLogKind names the rejection gate a folded line belongs to.
type dropLogKind string

const (
	dropLogMessagingChanged dropLogKind = "messaging.changed"
	dropLogAPIBroadcast     dropLogKind = "api.broadcast"
)

// dropLogKey is the aggregation identity: the extension id, the gate, and the
// undeclared target (a messaging source id or an api event type).
type dropLogKey struct {
	extension string
	kind      dropLogKind
	target    string
}

// dropLogEntry is one key's folding state.
type dropLogEntry struct {
	windowStart time.Time
	lastSeen    time.Time
	// suppressed is the number of identical drops folded in the window that
	// started at windowStart; it is reported by the first drop after the window
	// elapses and then reset for the new window.
	suppressed int
}

// dropLogLimiter folds repeated identical contribution-mismatch drop logs.
//
// The zero value is ready to use with the default cooldown, cap and clock;
// tests inject a clock through newDropLogLimiter (or by setting the unexported
// fields directly, being in the same package) so window expiry is deterministic
// with no real sleeps. Every method is safe for concurrent use.
type dropLogLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	maxKeys int
	now     func() time.Time
	entries map[dropLogKey]*dropLogEntry
}

// newDropLogLimiter builds a limiter with the given cooldown, entry cap and
// clock. Non-positive window/cap fall back to the defaults; a nil clock uses
// time.Now.
func newDropLogLimiter(window time.Duration, maxKeys int, now func() time.Time) *dropLogLimiter {
	if window <= 0 {
		window = dropLogCooldown
	}
	if maxKeys <= 0 {
		maxKeys = dropLogMaxKeys
	}
	if now == nil {
		now = time.Now
	}
	return &dropLogLimiter{window: window, maxKeys: maxKeys, now: now, entries: make(map[dropLogKey]*dropLogEntry)}
}

// effectiveWindow returns the configured cooldown with the zero-value default.
func (l *dropLogLimiter) effectiveWindow() time.Duration {
	if l.window > 0 {
		return l.window
	}
	return dropLogCooldown
}

// clockNow returns the injected clock or time.Now for a zero-value limiter.
func (l *dropLogLimiter) clockNow() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// note records one rejected drop for key. It returns emit=true when the caller
// must print the line now. When emit is true and suppressed is positive, the
// printed line should append the aggregation note for the window that just
// closed. Drops folded inside the current window return emit=false.
func (l *dropLogLimiter) note(key dropLogKey) (emit bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[dropLogKey]*dropLogEntry)
	}
	now := l.clockNow()
	e := l.entries[key]
	if e == nil {
		l.entries[key] = &dropLogEntry{windowStart: now, lastSeen: now}
		l.evictIfFullLocked()
		return true, 0
	}
	if now.Sub(e.windowStart) < l.effectiveWindow() {
		e.suppressed++
		e.lastSeen = now
		return false, 0
	}
	// The cooldown elapsed: this drop is printed and carries the previous
	// window's folded count; start a fresh window with this event as its first.
	suppressed = e.suppressed
	e.windowStart = now
	e.lastSeen = now
	e.suppressed = 0
	return true, suppressed
}

// evictIfFullLocked removes the least-recently-seen entry when the map is at
// capacity. Caller holds l.mu.
func (l *dropLogLimiter) evictIfFullLocked() {
	maxKeys := l.maxKeys
	if maxKeys <= 0 {
		maxKeys = dropLogMaxKeys
	}
	if len(l.entries) <= maxKeys {
		return
	}
	var victim dropLogKey
	oldest := time.Time{}
	haveOldest := false
	for k, e := range l.entries {
		if !haveOldest || e.lastSeen.Before(oldest) {
			oldest = e.lastSeen
			victim = k
			haveOldest = true
		}
	}
	delete(l.entries, victim)
}

// len reports the number of tracked keys (tests and diagnostics).
func (l *dropLogLimiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// suppressionSuffix renders the note appended to a replay line when n similar
// drops were folded in the window that just closed. It returns "" for n <= 0.
func (l *dropLogLimiter) suppressionSuffix(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" (suppressed %d similar drops in the last %s)", n, formatDropWindow(l.effectiveWindow()))
}

// formatDropWindow renders a cooldown the way the log note shows it: a whole
// minute as "1m", anything else via time.Duration.String.
func formatDropWindow(d time.Duration) string {
	if d == time.Minute {
		return "1m"
	}
	return d.String()
}

// logDrop records one contribution-mismatch rejection and prints the gate's
// original drop line when the limiter says to emit. The format string and its
// arguments are exactly the gate's original log call; only a suppression note is
// appended to a replay line. The rejection/return semantics at the call site
// are untouched by this aggregation.
func (ps *extensions) logDrop(key dropLogKey, format string, args ...any) {
	emit, suppressed := ps.dropLogs.note(key)
	if !emit {
		return
	}
	line := fmt.Sprintf(format, args...)
	if suffix := ps.dropLogs.suppressionSuffix(suppressed); suffix != "" {
		line += suffix
	}
	ps.logf("%s", line)
}
