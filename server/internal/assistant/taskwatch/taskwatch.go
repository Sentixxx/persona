// Package taskwatch binds one external object (a chat thread, a merge request, an object an extension provider
// defines) to exactly one task, observes only that object's incremental changes and routes each change straight to
// that task: it wakes the task's park when the park waits on the watch, or tells the task's supervisor otherwise. No
// group-wide Inbox read and no triage is involved (docs/assistant/task-watches.md).
//
// Providers are pluggable (Registry): the built-in ones read a chat topic through the chat connector (LarkThread) and
// a merge request through a code host (MRStatus); external programs plug in through the command provider protocol
// (CommandConfig) without a core change. The package owns the rules and the sweep; the assistant Service lends it the
// store, the task facts and the two routes through Host.
//
//persona:layer application
package taskwatch

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/taskwatch/taskwatchwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Built-in watch kinds.
const (
	// KindLarkThread watches one topic (thread) of a chat for new replies.
	KindLarkThread = "lark_thread"
	// KindMRStatus watches one merge/pull request's state, CI and approval.
	KindMRStatus = "mr_status"
	// KindGitHubPR is an alias of KindMRStatus kept for callers that name the host.
	KindGitHubPR = "github_pr"
	// KindExtension watches an object a command provider defines.
	KindExtension = "extension_watch"
)

// The data types are the contract package's (taskwatchwire).
type (
	Spec            = taskwatchwire.Spec
	Condition       = taskwatchwire.Condition
	Change          = taskwatchwire.Change
	Event           = taskwatchwire.Event
	Watch           = taskwatchwire.Watch
	Observation     = taskwatchwire.Observation
	MRSnapshot      = taskwatchwire.MRSnapshot
	CommandConfig   = taskwatchwire.CommandConfig
	CommandRequest  = taskwatchwire.CommandRequest
	CommandResponse = taskwatchwire.CommandResponse
	CommandEvent    = taskwatchwire.CommandEvent
	ToolArgs        = taskwatchwire.ToolArgs
)

// Provider observes one kind of external object. Normalize validates a target and condition and returns the canonical
// target and its key (one binding per task, kind and key). Observe compares the object now with w.Cursor; an empty
// cursor is the baseline read, which records the state and reports no event.
type Provider interface {
	Kind() string
	Normalize(target json.RawMessage, cond Condition) (json.RawMessage, string, error)
	Observe(ctx context.Context, w Watch, now time.Time) (Observation, error)
}

// Registry holds the providers by kind.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	aliases   map[string]string
}

// NewRegistry is a registry with these providers and the built-in alias github_pr -> mr_status.
func NewRegistry(providers ...Provider) *Registry {
	r := &Registry{providers: map[string]Provider{}, aliases: map[string]string{KindGitHubPR: KindMRStatus}}
	for _, p := range providers {
		if err := r.Register(p); err != nil {
			panic(err)
		}
	}
	return r
}

// Register adds p; a second provider for one kind is an error.
func (r *Registry) Register(p Provider) error {
	if p == nil || p.Kind() == "" {
		return errors.New("taskwatch: a provider needs a kind")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[p.Kind()]; ok {
		return fmt.Errorf("taskwatch: kind %s is already registered", p.Kind())
	}
	r.providers[p.Kind()] = p
	return nil
}

// Resolve is the provider for kind (after aliases) and the canonical kind.
func (r *Registry) Resolve(kind string) (Provider, string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	kind = strings.TrimSpace(kind)
	if a, ok := r.aliases[kind]; ok {
		kind = a
	}
	p, ok := r.providers[kind]
	return p, kind, ok
}

// Kinds are the registered kinds, sorted.
func (r *Registry) Kinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.providers))
	for k := range r.providers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Store is the persistence the engine needs (db.DB implements it).
type Store interface {
	BindTodoWatch(ctx context.Context, w db.TodoWatchRow) (db.TodoWatchRow, bool, error)
	TodoWatches(ctx context.Context, todoID string) ([]db.TodoWatchRow, error)
	TodoWatch(ctx context.Context, todoID, id string) (db.TodoWatchRow, error)
	ActiveTodoWatches(ctx context.Context, limit int) ([]db.TodoWatchRow, error)
	AdvanceTodoWatch(ctx context.Context, a db.TodoWatchAdvance) (bool, error)
	EndTodoWatch(ctx context.Context, todoID, id string, version int64, reason string, at time.Time) (bool, error)
}

// Host is what the engine takes from the assistant.
type Host interface {
	// TaskOpen reports whether the task exists and is open; a closed or deleted task's watches end.
	TaskOpen(ctx context.Context, todoID string) bool
	// WakePark ends the task's park when that park waits on watch w, recording e. handled is false when the task is
	// not parked on w; a park that already recorded e.Key is handled without a second wake.
	WakePark(ctx context.Context, w Watch, e Event) (handled bool, err error)
	// Notify routes e to the task's supervisor (the task is not parked on w). The same e.Key is told once.
	Notify(ctx context.Context, w Watch, e Event) error
	Logf(format string, args ...any)
}

// Engine binds, lists, ends and sweeps watches (NewEngine). Reads are at most once a minute per watch and eight per
// pass unless WithInterval / WithPerPass say otherwise.
type Engine struct {
	store    Store
	registry *Registry
	host     Host
	clock    func() time.Time
	ids      func() string
	interval time.Duration
	perPass  int
}

// NewEngine is an engine over store with these providers, routing through host. A nil store makes every call
// ErrUnavailable and every sweep a no-op.
func NewEngine(store Store, registry *Registry, host Host) Engine {
	return Engine{store: store, registry: registry, host: host}
}

// WithClock is e with now as its clock.
func (e Engine) WithClock(now func() time.Time) Engine { e.clock = now; return e }

// WithIDs is e with newID making watch ids.
func (e Engine) WithIDs(newID func() string) Engine { e.ids = newID; return e }

// WithInterval is e reading a watch at most once per d.
func (e Engine) WithInterval(d time.Duration) Engine { e.interval = d; return e }

// WithPerPass is e reading at most n watches per sweep.
func (e Engine) WithPerPass(n int) Engine { e.perPass = n; return e }

// WithRegistry is e with another provider registry.
func (e Engine) WithRegistry(r *Registry) Engine { e.registry = r; return e }

// Registry is e's provider registry.
func (e Engine) Registry() *Registry { return e.registry }

// Errors the tool shows.
var (
	ErrUnavailable = errors.New("task watches are unavailable (no store)")
	ErrUnknownKind = errors.New("unknown watch kind")
)

func (e Engine) now() time.Time {
	if e.clock != nil {
		return e.clock().UTC()
	}
	return time.Now().UTC()
}

func (e Engine) newID() string {
	if e.ids != nil {
		return e.ids()
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "tw_" + hex.EncodeToString(b)
}

// Bind validates spec with its provider and binds it to todoID. created is false when the same target was already
// bound (its condition is updated, its cursor kept).
func (e Engine) Bind(ctx context.Context, todoID, by string, spec Spec) (Watch, bool, error) {
	if e.store == nil || e.registry == nil {
		return Watch{}, false, ErrUnavailable
	}
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return Watch{}, false, errors.New("todo_id is required")
	}
	p, kind, ok := e.registry.Resolve(spec.Kind)
	if !ok {
		return Watch{}, false, fmt.Errorf("%w %q (known: %s)", ErrUnknownKind, spec.Kind, strings.Join(e.registry.Kinds(), ", "))
	}
	cond := spec.Condition
	cond.On = cleanList(cond.On)
	cond.ExcludeSenders = cleanList(cond.ExcludeSenders)
	target, key, err := p.Normalize(spec.Target, cond)
	if err != nil {
		return Watch{}, false, err
	}
	rawCond, err := json.Marshal(cond)
	if err != nil {
		return Watch{}, false, err
	}
	row, created, err := e.store.BindTodoWatch(ctx, db.TodoWatchRow{ID: e.newID(), TodoID: todoID, Kind: kind,
		TargetKey: key, Target: target, Condition: rawCond, CreatedBy: by, CreatedAt: e.now()})
	if err != nil {
		return Watch{}, false, err
	}
	w, err := FromRow(row)
	return w, created, err
}

// List is the task's watches.
func (e Engine) List(ctx context.Context, todoID string) ([]Watch, error) {
	if e.store == nil {
		return nil, ErrUnavailable
	}
	rows, err := e.store.TodoWatches(ctx, todoID)
	if err != nil {
		return nil, err
	}
	out := make([]Watch, 0, len(rows))
	for _, r := range rows {
		w, err := FromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// Get is one active or ended watch of the task.
func (e Engine) Get(ctx context.Context, todoID, id string) (Watch, error) {
	if e.store == nil {
		return Watch{}, ErrUnavailable
	}
	row, err := e.store.TodoWatch(ctx, todoID, id)
	if err != nil {
		return Watch{}, err
	}
	return FromRow(row)
}

// Unbind ends the task's watch id. ok is false when it was not active.
func (e Engine) Unbind(ctx context.Context, todoID, id, reason string) (bool, error) {
	if e.store == nil {
		return false, ErrUnavailable
	}
	return e.store.EndTodoWatch(ctx, todoID, id, 0, cmp.Or(reason, "unbound"), e.now())
}

// Sweep observes the active watches whose interval passed, least recently checked first, at most PerPass reads, and
// routes each new event. An undelivered event is routed again before its watch is read again, so a failed route is
// retried and never skipped; the store's version guard keeps a change from being recorded twice.
func (e Engine) Sweep(ctx context.Context) {
	if e.store == nil || e.registry == nil || e.host == nil {
		return
	}
	interval := cmp.Or(e.interval, time.Minute)
	perPass := cmp.Or(e.perPass, 8)
	rows, err := e.store.ActiveTodoWatches(ctx, 500)
	if err != nil {
		e.host.Logf("task watches: list: %v", err)
		return
	}
	now := e.now()
	reads := 0
	for _, row := range rows {
		if ctx.Err() != nil || reads >= perPass {
			return
		}
		w, err := FromRow(row)
		if err != nil {
			e.host.Logf("task watch %s: %v", row.ID, err)
			continue
		}
		if !e.host.TaskOpen(ctx, string(w.TodoID)) {
			if _, err := e.store.EndTodoWatch(ctx, string(w.TodoID), string(w.ID), w.Version, "task closed", now); err != nil {
				e.host.Logf("task watch %s: end: %v", w.ID, err)
			}
			continue
		}
		if w.Pending != nil && !w.Pending.Delivered {
			e.deliver(ctx, w)
			continue
		}
		if !w.CheckedAt.IsZero() && now.Sub(w.CheckedAt) < interval {
			continue
		}
		reads++
		e.observe(ctx, w, now)
	}
}

func (e Engine) observe(ctx context.Context, w Watch, now time.Time) {
	p, _, ok := e.registry.Resolve(w.Kind)
	if !ok {
		e.advance(ctx, w, w.Cursor, w.Pending, now, "no provider is registered for kind "+w.Kind, false)
		return
	}
	obs, err := p.Observe(ctx, w, now)
	if err != nil {
		e.host.Logf("task %s: watch %s (%s): %v", w.TodoID, w.ID, w.Kind, err)
		e.advance(ctx, w, w.Cursor, w.Pending, now, clip(err.Error(), 300), false)
		return
	}
	pending := w.Pending
	if obs.Event != nil {
		ev := *obs.Event
		ev.At, ev.Delivered = now, false
		pending = &ev
	}
	cursor := obs.Cursor
	if len(cursor) == 0 {
		cursor = w.Cursor
	}
	next, ok := e.advance(ctx, w, cursor, pending, now, "", obs.Event != nil)
	if ok && obs.Event != nil {
		e.deliver(ctx, next)
	}
}

func (e Engine) advance(ctx context.Context, w Watch, cursor json.RawMessage, pending *Event, now time.Time, lastErr string, fired bool) (Watch, bool) {
	var raw json.RawMessage
	if pending != nil {
		b, err := json.Marshal(pending)
		if err != nil {
			e.host.Logf("task watch %s: %v", w.ID, err)
			return w, false
		}
		raw = b
	}
	ok, err := e.store.AdvanceTodoWatch(ctx, db.TodoWatchAdvance{ID: string(w.ID), Version: w.Version, Cursor: cursor,
		Pending: raw, CheckedAt: now, LastError: lastErr, Fired: fired})
	if err != nil {
		e.host.Logf("task watch %s: save: %v", w.ID, err)
		return w, false
	}
	if !ok {
		return w, false // another writer advanced it first: its observation stands
	}
	w.Version++
	w.Cursor, w.Pending, w.CheckedAt, w.LastError = cursor, pending, now, lastErr
	return w, true
}

// deliver routes w's pending event: the park first, the supervisor otherwise; it is marked delivered only after the
// route took it.
func (e Engine) deliver(ctx context.Context, w Watch) {
	ev := *w.Pending
	handled, err := e.host.WakePark(ctx, w, ev)
	if err == nil && !handled {
		err = e.host.Notify(ctx, w, ev)
	}
	if err != nil {
		e.host.Logf("task %s: watch %s: route %s: %v (retried next pass)", w.TodoID, w.ID, ev.Key, err)
		return
	}
	ev.Delivered = true
	at := w.CheckedAt
	if at.IsZero() {
		at = e.now()
	}
	e.advance(ctx, w, w.Cursor, &ev, at, w.LastError, false)
}

// FromRow is a stored row as a Watch.
func FromRow(r db.TodoWatchRow) (Watch, error) {
	w := Watch{ID: taskwatchwire.WatchID(r.ID), TodoID: wireids.TodoID(r.TodoID), Kind: r.Kind, TargetKey: r.TargetKey, Target: r.Target, Cursor: r.Cursor,
		Status: r.Status, Ended: r.EndedReason, Version: r.Version, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.UTC(),
		LastError: r.LastError, Fires: r.Fires}
	if len(r.Condition) > 0 {
		if err := json.Unmarshal(r.Condition, &w.Condition); err != nil {
			return Watch{}, fmt.Errorf("condition: %w", err)
		}
	}
	if len(r.Pending) > 0 {
		var ev Event
		if err := json.Unmarshal(r.Pending, &ev); err != nil {
			return Watch{}, fmt.Errorf("pending: %w", err)
		}
		w.Pending = &ev
	}
	if string(w.Cursor) == "{}" {
		w.Cursor = nil
	}
	if r.CheckedAt != nil {
		w.CheckedAt = r.CheckedAt.UTC()
	}
	if r.FiredAt != nil {
		w.FiredAt = r.FiredAt.UTC()
	}
	return w, nil
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func clip(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// opaqueID: a source identifier (chat, thread, message, sender): ASCII letters, digits, '_' and '-', at most 200.
func opaqueID(id string) bool {
	return id != "" && len(id) <= 200 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) < 0
}
