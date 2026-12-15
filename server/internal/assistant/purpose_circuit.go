package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Background API purpose error-rate circuit breaker & configured fallback routing.
//
// Each (purpose, provider, model) tuple maintains a thread-safe sliding-window ring buffer of the last
// purposeCircuitWindow calls (default 20). Caller cancellations, refusals and unconfigured errors are
// excluded so these outcomes never trip a healthy model. Once at least purposeCircuitMinSamples (default 10) calls have
// been observed and the failure rate strictly exceeds 20% (failures*5 > calls), the circuit opens for
// purposeCircuitCooldown (default 15m):
//   - Traffic automatically routes to the first explicitly configured healthy direct-API fallback provider/model
//     (never silently spawning unconfigured CLI model.run or burning local CLI quota).
//   - A deduplicated, rate-limited operational alert is recorded and logged (at most once per alertCooldown).
//   - After cooldown, a single generation-tagged half-open probe is admitted on the primary (and likewise on a
//     previously tripped fallback); success closes the circuit and restores traffic, while failure re-opens the
//     circuit for another cooldown window.

const (
	purposeFallbacksKey         = "assistant.purpose_fallbacks"
	purposeCircuitWindow        = 20
	purposeCircuitMinSamples    = 10
	purposeCircuitFailNum       = 1
	purposeCircuitFailDen       = 5 // strictly > 20% (failures * 5 > count)
	purposeCircuitCooldown      = 15 * time.Minute
	purposeCircuitAlertCooldown = 30 * time.Minute
	purposeCircuitProbeTimeout  = 5 * time.Minute
	purposeCircuitAlertCap      = 64
	purposeHealthMaxEntries     = 256
	maxPurposeFallbackKeys      = 64
	maxPurposeFallbacks         = 8
)

const (
	purposeRoutePrimary = iota
	purposeRouteFallback
	purposeRouteProbe
)

type purposeHealthKey struct {
	Purpose  string
	Provider string
	Model    string
}

type purposeHealthEntry struct {
	ring             []bool // true = failed, false = succeeded
	head             int
	count            int
	failures         int
	totalCalls       int64
	totalFailures    int64
	state            assistantwire.PurposeCircuitState
	openedAt         time.Time
	openUntil        time.Time
	recoveredAt      time.Time
	lastUsedAt       time.Time
	probing          bool
	probeStartedAt   time.Time
	probeSeq         uint64
	tripCount        int
	fallbackRoutes   int64
	activeFallback   string
	fallbackLogged   bool
	lastFailure      string
	lastFailedAt     time.Time
	lastAlertAt      time.Time
	suppressedAlerts int
}

type purposeHealthBook struct {
	mu            sync.Mutex
	entries       map[purposeHealthKey]*purposeHealthEntry
	alerts        []assistantwire.PurposeHealthAlert
	now           func() time.Time
	windowSize    int
	minSamples    int
	maxEntries    int
	cooldown      time.Duration
	alertCooldown time.Duration
	probeTimeout  time.Duration
	onAlert       func(assistantwire.PurposeHealthAlert)
}

func (b *purposeHealthBook) clock() time.Time {
	if b.now != nil {
		return b.now().UTC()
	}
	return time.Now().UTC()
}

func (b *purposeHealthBook) window() int {
	if b.windowSize > 0 {
		return b.windowSize
	}
	return purposeCircuitWindow
}

func (b *purposeHealthBook) minCount() int {
	if b.minSamples > 0 {
		return b.minSamples
	}
	return purposeCircuitMinSamples
}

func (b *purposeHealthBook) entryCap() int {
	if b.maxEntries > 0 {
		return b.maxEntries
	}
	return purposeHealthMaxEntries
}

func (b *purposeHealthBook) openDuration() time.Duration {
	if b.cooldown > 0 {
		return b.cooldown
	}
	return purposeCircuitCooldown
}

func (b *purposeHealthBook) alertInterval() time.Duration {
	if b.alertCooldown > 0 {
		return b.alertCooldown
	}
	return purposeCircuitAlertCooldown
}

func (b *purposeHealthBook) maxProbeDuration() time.Duration {
	if b.probeTimeout > 0 {
		return b.probeTimeout
	}
	return purposeCircuitProbeTimeout
}

func (b *purposeHealthBook) evictOldestLocked() {
	if len(b.entries) == 0 {
		return
	}
	pick := func(closedOnly bool) (purposeHealthKey, bool) {
		var victim purposeHealthKey
		var victimAt time.Time
		found := false
		for k, e := range b.entries {
			if closedOnly && e.state != assistantwire.PurposeCircuitClosed {
				continue
			}
			if !found || e.lastUsedAt.Before(victimAt) || (e.lastUsedAt.Equal(victimAt) && purposeHealthKeyLess(k, victim)) {
				victim, victimAt, found = k, e.lastUsedAt, true
			}
		}
		return victim, found
	}
	if victim, ok := pick(true); ok {
		delete(b.entries, victim)
		return
	}
	if victim, ok := pick(false); ok {
		delete(b.entries, victim)
	}
}

func purposeHealthKeyLess(a, b purposeHealthKey) bool {
	if a.Purpose != b.Purpose {
		return a.Purpose < b.Purpose
	}
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	return a.Model < b.Model
}

func (b *purposeHealthBook) entryLocked(key purposeHealthKey, now time.Time) *purposeHealthEntry {
	if b.entries == nil {
		b.entries = map[purposeHealthKey]*purposeHealthEntry{}
	}
	e := b.entries[key]
	if e == nil {
		for len(b.entries) >= b.entryCap() {
			b.evictOldestLocked()
		}
		e = &purposeHealthEntry{
			ring:       make([]bool, b.window()),
			state:      assistantwire.PurposeCircuitClosed,
			lastUsedAt: now,
		}
		b.entries[key] = e
	} else {
		e.lastUsedAt = now
	}
	return e
}

func (e *purposeHealthEntry) push(failed bool) {
	if len(e.ring) == 0 {
		return
	}
	if e.count < len(e.ring) {
		e.ring[e.head] = failed
		e.head = (e.head + 1) % len(e.ring)
		e.count++
		if failed {
			e.failures++
		}
		return
	}
	if e.ring[e.head] {
		e.failures--
	}
	e.ring[e.head] = failed
	if failed {
		e.failures++
	}
	e.head = (e.head + 1) % len(e.ring)
}

func (e *purposeHealthEntry) rate() float64 {
	if e.count == 0 {
		return 0
	}
	return float64(e.failures) / float64(e.count)
}

func (e *purposeHealthEntry) resetRecovered(now time.Time) {
	clear(e.ring)
	if len(e.ring) > 0 {
		e.ring[0] = false
		e.head = 1 % len(e.ring)
		e.count = 1
	} else {
		e.head = 0
		e.count = 0
	}
	e.failures = 0
	e.state = assistantwire.PurposeCircuitClosed
	e.openUntil = time.Time{}
	e.probing = false
	e.probeStartedAt = time.Time{}
	e.activeFallback = ""
	e.fallbackLogged = false
	e.recoveredAt = now
	e.lastAlertAt = time.Time{}
	e.suppressedAlerts = 0
}

func (e *purposeHealthEntry) snapshot(key purposeHealthKey) assistantwire.PurposeModelHealth {
	state := e.state
	if state == "" {
		state = assistantwire.PurposeCircuitClosed
	}
	return assistantwire.PurposeModelHealth{
		Purpose:        key.Purpose,
		Provider:       key.Provider,
		Model:          key.Model,
		State:          state,
		WindowCalls:    e.count,
		WindowFailures: e.failures,
		FailureRate:    e.rate(),
		TotalCalls:     e.totalCalls,
		TotalFailures:  e.totalFailures,
		TripCount:      e.tripCount,
		FallbackRoutes: e.fallbackRoutes,
		ActiveFallback: e.activeFallback,
		LastFailure:    e.lastFailure,
		OpenedAt:       e.openedAt,
		OpenUntil:      e.openUntil,
		RecoveredAt:    e.recoveredAt,
	}
}

func (b *purposeHealthBook) emitAlertLocked(key purposeHealthKey, e *purposeHealthEntry, now time.Time) (*assistantwire.PurposeHealthAlert, func(assistantwire.PurposeHealthAlert)) {
	if !e.lastAlertAt.IsZero() && now.Sub(e.lastAlertAt) < b.alertInterval() {
		e.suppressedAlerts++
		return nil, nil
	}
	alert := assistantwire.PurposeHealthAlert{
		Purpose:        key.Purpose,
		Provider:       key.Provider,
		Model:          key.Model,
		State:          e.state,
		WindowCalls:    e.count,
		WindowFailures: e.failures,
		FailureRate:    e.rate(),
		Fallback:       e.activeFallback,
		LastFailure:    e.lastFailure,
		At:             now,
		Suppressed:     e.suppressedAlerts,
	}
	e.lastAlertAt = now
	e.suppressedAlerts = 0
	b.alerts = append(b.alerts, alert)
	if len(b.alerts) > purposeCircuitAlertCap {
		b.alerts = b.alerts[len(b.alerts)-purposeCircuitAlertCap:]
	}
	return &alert, b.onAlert
}

// acquire decides whether a call for key should go to the primary, route to a configured fallback, or run as the
// single generation-tagged half-open recovery probe.
func (b *purposeHealthBook) acquire(key purposeHealthKey) (int, uint64) {
	if key.Purpose == "" || key.Provider == "" {
		return purposeRoutePrimary, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || e.state == assistantwire.PurposeCircuitClosed {
		return purposeRoutePrimary, 0
	}
	now := b.clock()
	e.lastUsedAt = now
	switch e.state {
	case assistantwire.PurposeCircuitOpen:
		if !now.Before(e.openUntil) {
			e.state = assistantwire.PurposeCircuitHalfOpen
			e.probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return purposeRouteProbe, e.probeSeq
		}
		return purposeRouteFallback, 0
	case assistantwire.PurposeCircuitHalfOpen:
		if !e.probing || (!e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) >= b.maxProbeDuration()) {
			e.probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return purposeRouteProbe, e.probeSeq
		}
		return purposeRouteFallback, 0
	default:
		return purposeRoutePrimary, 0
	}
}

// acquireFallback checks whether fallback key is usable right now: Closed runs normally; an Open/HalfOpen fallback
// whose cooldown has expired admits a single half-open recovery probe so tripped fallbacks can recover automatically.
func (b *purposeHealthBook) acquireFallback(key purposeHealthKey) (usable bool, isProbe bool, probeToken uint64) {
	decision, token := b.acquire(key)
	switch decision {
	case purposeRoutePrimary:
		return true, false, 0
	case purposeRouteProbe:
		return true, true, token
	default:
		return false, false, 0
	}
}

// isCoolingDown reports whether key is currently open/half-open and NOT eligible to probe right now.
func (b *purposeHealthBook) isCoolingDown(key purposeHealthKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || e.state == assistantwire.PurposeCircuitClosed {
		return false
	}
	now := b.clock()
	switch e.state {
	case assistantwire.PurposeCircuitOpen:
		return now.Before(e.openUntil)
	case assistantwire.PurposeCircuitHalfOpen:
		return e.probing && !e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) < b.maxProbeDuration()
	default:
		return false
	}
}

// releaseProbe clears an in-flight half-open probe that did not execute against the upstream (e.g. local pause,
// caller cancellation, or panic) iff its generation token still matches the active probe.
func (b *purposeHealthBook) releaseProbe(key purposeHealthKey, probeToken uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[key]; e != nil && e.probing && (probeToken == 0 || e.probeSeq == probeToken) {
		e.probing = false
		e.probeStartedAt = time.Time{}
		if e.state == assistantwire.PurposeCircuitHalfOpen {
			e.state = assistantwire.PurposeCircuitOpen
		}
	}
}

// deferProbeUntil releases the active half-open probe and advances openUntil (e.g. when the primary is locally held
// by ai.Held or its ViaMachine is offline), preventing an infinite local probe loop that bypasses healthy fallbacks.
func (b *purposeHealthBook) deferProbeUntil(key purposeHealthKey, probeToken uint64, until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || !e.probing || (probeToken != 0 && e.probeSeq != probeToken) {
		return
	}
	now := b.clock()
	e.probing = false
	e.probeStartedAt = time.Time{}
	e.state = assistantwire.PurposeCircuitOpen
	e.lastUsedAt = now
	nextUntil := until.UTC()
	if nextUntil.IsZero() || !nextUntil.After(now) {
		nextUntil = now.Add(b.openDuration())
	}
	if nextUntil.After(e.openUntil) {
		e.openUntil = nextUntil
	}
}

// clearActiveFallback clears any recorded active fallback label when a tripped primary falls back to degraded passthrough.
func (b *purposeHealthBook) clearActiveFallback(primary purposeHealthKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[primary]; e != nil && e.activeFallback != "" {
		e.activeFallback = ""
		e.fallbackLogged = false
	}
}

func purposeCircuitExcluded(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, ai.ErrRefused) || ai.IsNotConfigured(err)
}

// record observes one finished call for key. Cancellations, refusals and not-configured errors are excluded from the
// error-rate window (and cleanly release any matching half-open probe).
func (b *purposeHealthBook) record(key purposeHealthKey, err error, isProbe bool, probeToken uint64, degradedPassthrough bool, logf func(string, ...any)) {
	if key.Purpose == "" || key.Provider == "" {
		return
	}
	if purposeCircuitExcluded(err) {
		if isProbe {
			b.releaseProbe(key, probeToken)
		}
		return
	}

	var (
		alert     *assistantwire.PurposeHealthAlert
		hook      func(assistantwire.PurposeHealthAlert)
		recovered bool
	)

	b.mu.Lock()
	now := b.clock()
	e := b.entryLocked(key, now)
	errReason := ""
	if err != nil {
		errReason = textfmt.Clip(textfmt.OneLine(ai.LogReason(err)), 200)
	}

	switch {
	case isProbe:
		if !e.probing || (probeToken != 0 && e.probeSeq != probeToken) {
			b.mu.Unlock()
			return
		}
		e.probing = false
		e.probeStartedAt = time.Time{}
		e.totalCalls++
		if err == nil {
			e.resetRecovered(now)
			recovered = true
		} else {
			e.push(true)
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			e.state = assistantwire.PurposeCircuitOpen
			e.openUntil = now.Add(b.openDuration())
			e.tripCount++
			alert, hook = b.emitAlertLocked(key, e, now)
		}
	case degradedPassthrough:
		e.totalCalls++
		if err != nil {
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			alert, hook = b.emitAlertLocked(key, e, now)
		} else if e.state == assistantwire.PurposeCircuitOpen && !now.Before(e.openUntil) {
			e.resetRecovered(now)
			recovered = true
		}
	default:
		failed := err != nil
		e.totalCalls++
		if !failed && e.state == assistantwire.PurposeCircuitOpen && !now.Before(e.openUntil) {
			// Defensive recovery for direct countedClient callers (e.g. candidate chains) so an expired open circuit
			// never stays permanently stuck in open once calls succeed again.
			e.resetRecovered(now)
			recovered = true
			break
		}
		e.push(failed)
		if failed {
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			if e.state == assistantwire.PurposeCircuitClosed &&
				e.count >= b.minCount() &&
				e.failures*purposeCircuitFailDen > e.count*purposeCircuitFailNum {
				e.state = assistantwire.PurposeCircuitOpen
				e.openedAt = now
				e.openUntil = now.Add(b.openDuration())
				e.tripCount++
				e.fallbackLogged = false
				alert, hook = b.emitAlertLocked(key, e, now)
			}
		}
	}
	b.mu.Unlock()

	if recovered && logf != nil {
		logf("purpose_health recovered purpose=%q provider=%q model=%q", key.Purpose, key.Provider, key.Model)
	}
	if alert != nil {
		if logf != nil {
			logf("purpose_health alert purpose=%q provider=%q model=%q state=%s failures=%d/%d rate=%.1f%% fallback=%q suppressed=%d error=%q",
				alert.Purpose, alert.Provider, alert.Model, alert.State, alert.WindowFailures, alert.WindowCalls,
				alert.FailureRate*100, alert.Fallback, alert.Suppressed, alert.LastFailure)
		}
		if hook != nil {
			hook(*alert)
		}
	}
}

// noteFallbackRouted records that a tripped primary routed a call to a healthy configured fallback.
func (b *purposeHealthBook) noteFallbackRouted(primary purposeHealthKey, fallbackLabel string, logf func(string, ...any)) {
	var shouldLog bool
	b.mu.Lock()
	if e := b.entries[primary]; e != nil {
		e.lastUsedAt = b.clock()
		e.fallbackRoutes++
		if e.activeFallback != fallbackLabel {
			e.activeFallback = fallbackLabel
			e.fallbackLogged = false
		}
		if !e.fallbackLogged {
			e.fallbackLogged = true
			shouldLog = true
		}
		if n := len(b.alerts); n > 0 {
			last := &b.alerts[n-1]
			if last.Purpose == primary.Purpose && last.Provider == primary.Provider && last.Model == primary.Model && last.Fallback == "" {
				last.Fallback = fallbackLabel
			}
		}
	}
	b.mu.Unlock()
	if shouldLog && logf != nil {
		logf("purpose_health fallback purpose=%q primary=%q model=%q fallback=%q", primary.Purpose, primary.Provider, primary.Model, fallbackLabel)
	}
}

// isTripped reports whether key's circuit is currently open or half-open.
func (b *purposeHealthBook) isTripped(key purposeHealthKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	return e != nil && (e.state == assistantwire.PurposeCircuitOpen || e.state == assistantwire.PurposeCircuitHalfOpen)
}

func (b *purposeHealthBook) snapshots(purposeFilter string) []assistantwire.PurposeModelHealth {
	b.mu.Lock()
	out := make([]assistantwire.PurposeModelHealth, 0, len(b.entries))
	for k, e := range b.entries {
		if purposeFilter != "" && k.Purpose != purposeFilter && modelCategoryID(k.Purpose) != purposeFilter {
			continue
		}
		out = append(out, e.snapshot(k))
	}
	b.mu.Unlock()
	slices.SortFunc(out, func(a, b assistantwire.PurposeModelHealth) int {
		return cmp.Or(strings.Compare(a.Purpose, b.Purpose), strings.Compare(a.Provider, b.Provider), strings.Compare(a.Model, b.Model))
	})
	return out
}

func (b *purposeHealthBook) recentAlerts(purposeFilter string) []assistantwire.PurposeHealthAlert {
	b.mu.Lock()
	out := make([]assistantwire.PurposeHealthAlert, 0, len(b.alerts))
	for i := len(b.alerts) - 1; i >= 0; i-- {
		a := b.alerts[i]
		if purposeFilter != "" && a.Purpose != purposeFilter && modelCategoryID(a.Purpose) != purposeFilter {
			continue
		}
		out = append(out, a)
	}
	b.mu.Unlock()
	return out
}

// purposeSnapshot returns the active tripped circuit for purpose (or any child purpose under its category running on
// the same provider/model), or an exact matching snapshot when non-empty.
func (b *purposeHealthBook) purposeSnapshot(purpose, provider, model string) *assistantwire.PurposeModelHealth {
	b.mu.Lock()
	defer b.mu.Unlock()
	exact := purposeHealthKey{Purpose: purpose, Provider: provider, Model: model}
	if e := b.entries[exact]; e != nil && e.state != assistantwire.PurposeCircuitClosed {
		snap := e.snapshot(exact)
		return &snap
	}
	var worst *assistantwire.PurposeModelHealth
	for k, e := range b.entries {
		if e.state == assistantwire.PurposeCircuitClosed {
			continue
		}
		if k.Purpose != purpose && modelCategoryID(k.Purpose) != purpose {
			continue
		}
		if provider != "" && k.Provider != provider {
			continue
		}
		if model != "" && k.Model != model {
			continue
		}
		snap := e.snapshot(k)
		if worst == nil || snap.FailureRate > worst.FailureRate || (snap.FailureRate == worst.FailureRate && snap.Purpose < worst.Purpose) {
			copySnap := snap
			worst = &copySnap
		}
	}
	if worst != nil {
		return worst
	}
	if e := b.entries[exact]; e != nil && e.totalCalls > 0 {
		snap := e.snapshot(exact)
		return &snap
	}
	return nil
}

// ---- configured fallback resolution ----

// purposeFallbacks reads the stored assistant.purpose_fallbacks setting (map of purpose/category/"*" → fallback bindings).
func (s *Service) purposeFallbacks(ctx context.Context) map[string][]assistantwire.PurposeFallbackBinding {
	out := map[string][]assistantwire.PurposeFallbackBinding{}
	if st := s.store(); st != nil {
		var saved map[string][]assistantwire.PurposeFallbackBinding
		if _, err := memoSetting(ctx, st, purposeFallbacksKey, &saved); err != nil {
			s.logf("purpose_health: read %s: %v", purposeFallbacksKey, err)
			return out
		}
		for k, list := range saved {
			if len(list) > 0 {
				out[k] = slices.Clone(list)
			}
		}
	}
	return out
}

func toModelBindings(list []assistantwire.PurposeFallbackBinding) []ModelBinding {
	out := make([]ModelBinding, len(list))
	for i, item := range list {
		out[i] = ModelBinding{Provider: item.Provider, Model: item.Model, Effort: item.Effort}
	}
	return out
}

func (s *Service) viaMachineUnavailable(ctx context.Context, viaMachine string) bool {
	if viaMachine == "" {
		return false
	}
	d, ok := s.device(ctx, viaMachine)
	return !ok || !d.Online
}

// resolvePurposeClient resolves purpose id's API client, applying sliding-window error-rate circuit breaking and
// configured healthy direct-API fallback routing.
func (s *Service) resolvePurposeClient(ctx context.Context, id, operation string) (*ai.Client, ai.Config, error) {
	if client, c, ok := s.purposeAPIPoolClient(ctx, id, operation); ok {
		return client, c, nil // API purposes bound to an API pool run on it first (purpose_pools.go)
	}
	b, err := s.resolveModel(ctx, id)
	if err != nil {
		return nil, ai.Config{}, err
	}
	c, err := s.apiConfig(ctx, b)
	if err != nil {
		return nil, ai.Config{}, err
	}
	primaryModel := cmp.Or(c.Model, b.Model)
	primaryKey := purposeHealthKey{Purpose: id, Provider: b.Provider, Model: primaryModel}
	if !c.Configured() {
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, false), c, nil
	}
	decision, probeToken := s.purposeHealth.acquire(primaryKey)
	if decision == purposeRouteProbe {
		if pause := ai.Held(c); pause != nil {
			s.purposeHealth.deferProbeUntil(primaryKey, probeToken, pause.Until)
			decision, probeToken = purposeRouteFallback, 0
		} else if s.viaMachineUnavailable(ctx, c.ViaMachine) {
			s.purposeHealth.deferProbeUntil(primaryKey, probeToken, time.Time{})
			decision, probeToken = purposeRouteFallback, 0
		}
	}
	switch decision {
	case purposeRouteProbe:
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, true, probeToken, false), c, nil
	case purposeRouteFallback:
		if fbProvider, fbCfg, fbProbe, fbToken, ok := s.resolveHealthyPurposeFallback(ctx, id, b, c); ok {
			fbModel := cmp.Or(fbCfg.Model, "")
			fbLabel := fbProvider
			if fbModel != "" {
				fbLabel += "/" + fbModel
			}
			s.purposeHealth.noteFallbackRouted(primaryKey, fbLabel, s.logf)
			fbKey := purposeHealthKey{Purpose: id, Provider: fbProvider, Model: fbModel}
			return s.countedClientWithHealth(id, operation, fbProvider, fbCfg, fbKey, fbProbe, fbToken, false), fbCfg, nil
		}
		// No healthy configured fallback: clear stale active fallback label and pass through without spawning CLI model.run.
		s.purposeHealth.clearActiveFallback(primaryKey)
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, true), c, nil
	default:
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, false), c, nil
	}
}

// resolveHealthyPurposeFallback picks the first explicitly configured, direct-API, healthy (or half-open probe-eligible)
// fallback binding for purpose. Policy invariant: never silently falls back to CLI model.run (RunLauncher != "") or
// unconfigured providers.
func (s *Service) resolveHealthyPurposeFallback(ctx context.Context, purpose string, primary ModelBinding, primaryCfg ai.Config) (string, ai.Config, bool, uint64, bool) {
	var candidates []ModelBinding
	fallbacks := s.purposeFallbacks(ctx)
	candidates = append(candidates, toModelBindings(fallbacks[purpose])...)
	if cat := modelCategoryID(purpose); cat != "" && cat != purpose {
		candidates = append(candidates, toModelBindings(fallbacks[cat])...)
	}
	candidates = append(candidates, toModelBindings(fallbacks["*"])...)

	if isExtensionPurpose(purpose) {
		if setting := s.candidateSettingOf(ctx, purpose); setting != nil && setting.Mode == candidatesCustom {
			candidates = append(candidates, setting.Custom...)
		}
	}

	settings := s.settings(ctx)
	for _, name := range limitFallbacksOf(settings) {
		candidates = append(candidates, ModelBinding{Provider: launcherProvider(name)})
	}
	if primaryName, ok := strings.CutPrefix(primary.Provider, "launcher."); ok && primaryName != "" {
		if rec, exists := s.hello(ctx).Models.LauncherRecovery[settings.MachineID]; exists {
			for _, name := range rec.Fallbacks[primaryName] {
				if name = strings.TrimSpace(name); name != "" {
					candidates = append(candidates, ModelBinding{Provider: launcherProvider(name)})
				}
			}
		}
	}

	if len(candidates) == 0 {
		return "", ai.Config{}, false, 0, false
	}

	hidden := s.hiddenLaunchers(ctx)
	primaryModel := cmp.Or(primaryCfg.Model, primary.Model)
	seen := map[purposeHealthKey]bool{}

	for _, cand := range candidates {
		cand.Provider = strings.TrimSpace(cand.Provider)
		cand.Model = strings.TrimSpace(cand.Model)
		if cand.Provider == "" {
			continue
		}
		launcherName, isLauncher := strings.CutPrefix(cand.Provider, "launcher.")
		if isLauncher && (proto.IsExternalLauncher(launcherName) || slices.Contains(hidden, launcherName)) {
			continue
		}
		cfg, err := s.apiConfig(ctx, cand)
		if err != nil {
			continue
		}
		// Never silently fall back to CLI model.run or burn local CLI quota.
		if cfg.RunLauncher != "" || !cfg.Configured() {
			continue
		}
		model := cmp.Or(cfg.Model, cand.Model)
		if cand.Provider == primary.Provider && model == primaryModel {
			continue
		}
		key := purposeHealthKey{Purpose: purpose, Provider: cand.Provider, Model: model}
		if seen[key] {
			continue
		}
		seen[key] = true
		if s.viaMachineUnavailable(ctx, cfg.ViaMachine) {
			continue
		}
		if isLauncher && launcherName != "" {
			machine := cmp.Or(cfg.ViaMachine, settings.MachineID)
			if machine != "" {
				if h, found := s.launcherHealth(ctx, machine, launcherName); found && h.unusable() {
					continue
				}
			}
		}
		if ai.Held(cfg) != nil {
			continue
		}
		usable, isProbe, probeToken := s.purposeHealth.acquireFallback(key)
		if !usable {
			continue
		}
		return cand.Provider, cfg, isProbe, probeToken, true
	}
	return "", ai.Config{}, false, 0, false
}

// ---- HTTP diagnostic & configuration routes ----

func (s *Service) purposeHealthRoutes() {
	s.handle("GET /api/v1/model-config/health", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		purposeFilter := strings.TrimSpace(r.URL.Query().Get("purpose"))
		fallbacks := s.purposeFallbacks(r.Context())
		if purposeFilter != "" {
			filtered := map[string][]assistantwire.PurposeFallbackBinding{}
			if list := fallbacks[purposeFilter]; len(list) > 0 {
				filtered[purposeFilter] = list
			}
			if cat := modelCategoryID(purposeFilter); cat != purposeFilter {
				if list := fallbacks[cat]; len(list) > 0 {
					filtered[cat] = list
				}
			}
			if list := fallbacks["*"]; len(list) > 0 {
				filtered["*"] = list
			}
			fallbacks = filtered
		}
		apierr.WriteJSON(w, assistantwire.PurposeHealthResponse{
			Records:   s.purposeHealth.snapshots(purposeFilter),
			Alerts:    s.purposeHealth.recentAlerts(purposeFilter),
			Fallbacks: fallbacks,
		})
	})

	s.handle("PUT /api/v1/model-config/purpose-fallbacks", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		var req assistantwire.PurposeFallbacksRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		normalized, err := s.validatePurposeFallbacks(r.Context(), req.Fallbacks)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		st := s.store()
		if st == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-models.err_no_database"))
			return
		}
		if err := st.PutSetting(r.Context(), purposeFallbacksKey, normalized); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.PurposeFallbacksResponse{Fallbacks: normalized})
	})
}

func (s *Service) validatePurposeFallbacks(ctx context.Context, raw map[string][]assistantwire.PurposeFallbackBinding) (map[string][]assistantwire.PurposeFallbackBinding, error) {
	if len(raw) > maxPurposeFallbackKeys {
		return nil, i18n.Err("assistant-models.err_candidates_count", i18n.Args{"most": maxPurposeFallbackKeys})
	}
	hidden := s.hiddenLaunchers(ctx)
	allowedEfforts := effortLevelsForKind("api")
	out := map[string][]assistantwire.PurposeFallbackBinding{}
	for key, list := range raw {
		if key == "" || strings.TrimSpace(key) != key {
			return nil, i18n.Err("assistant-models.err_purpose_not_found")
		}
		if key != "*" {
			p, err := s.modelPurposeDef(ctx, key)
			if err != nil {
				return nil, err
			}
			if p.Kind != "api" {
				return nil, i18n.Err("assistant-models.err_not_api")
			}
		}
		if len(list) == 0 {
			continue
		}
		if len(list) > maxPurposeFallbacks {
			return nil, i18n.Err("assistant-models.err_candidates_count", i18n.Args{"most": maxPurposeFallbacks})
		}
		clean := make([]assistantwire.PurposeFallbackBinding, 0, len(list))
		for _, item := range list {
			entry := assistantwire.PurposeFallbackBinding{
				Provider: strings.TrimSpace(item.Provider),
				Model:    strings.TrimSpace(item.Model),
				Effort:   strings.TrimSpace(item.Effort),
			}
			if entry.Provider == "" {
				return nil, i18n.Err("assistant-models.err_provider_missing")
			}
			if name, ok := strings.CutPrefix(entry.Provider, "launcher."); ok && slices.Contains(hidden, name) {
				return nil, i18n.Err("assistant-models.err_candidates_not_callable", i18n.Args{"provider": entry.Provider})
			}
			b := ModelBinding{Provider: entry.Provider, Model: entry.Model, Effort: entry.Effort}
			if err := checkExternalPurpose(b); err != nil {
				return nil, err
			}
			if b.Model != "" {
				if err := checkModelID(b.Model); err != nil {
					return nil, err
				}
			}
			if entry.Effort != "" {
				if proto.IsOrchestratorModelID(entry.Model) || !slices.Contains(allowedEfforts, entry.Effort) {
					return nil, i18n.Err("assistant-models.err_effort_unsupported")
				}
			}
			cfg, err := s.apiConfig(ctx, b)
			if err != nil {
				return nil, err
			}
			if cfg.RunLauncher != "" || !cfg.Configured() {
				return nil, i18n.Err("assistant-models.err_candidates_not_callable", i18n.Args{"provider": entry.Provider})
			}
			if slices.Contains(clean, entry) {
				continue
			}
			clean = append(clean, entry)
		}
		if len(clean) > 0 {
			out[key] = clean
		}
	}
	return out, nil
}
