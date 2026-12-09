package supervisionshadow

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionwire"
)

// Host supplies storage, logging and shutdown, never a routing or activation port.
// Every host method runs on the worker, never on the routing caller's goroutine.
type Host interface {
	Store() platform.Store
	Logf(string, ...any)
	RunCtx() context.Context
}

type sampleKey struct {
	host Host
	todo string
}
type observation struct {
	host               Host
	id, stored, source string
}
type admission struct {
	jobs   chan observation
	ctx    context.Context
	cancel context.CancelFunc
}

type counters struct {
	compared, different, defaults, overrides, other, errors, suppressed atomic.Uint64
}

// Observer owns bounded shadow work and telemetry, never authoritative state.
// The zero Observer is inactive: admission drops and counts without starting work.
// NewObserver starts its worker before returning; the owner must call Stop.
type Observer struct {
	active  atomic.Pointer[admission]
	done    chan struct{}
	counts  counters
	mu      sync.Mutex // worker/book only; scheduling never acquires it
	now     func() time.Time
	seen    map[sampleKey]bool
	next    map[sampleKey]time.Time
	lastLog time.Time
}

// NewObserver creates and starts isolated measurement state. Startup is performed
// by the component owner, not lazily by a routing read. Stop cancels queued work.
func NewObserver(now func() time.Time) *Observer {
	ctx, cancel := context.WithCancel(context.Background())
	q := &admission{jobs: make(chan observation, 128), ctx: ctx, cancel: cancel}
	o := &Observer{now: now, done: make(chan struct{})}
	ready := make(chan struct{})
	go func() {
		defer close(o.done)
		o.active.Store(q)
		close(ready)
		o.run(q)
	}()
	<-ready
	return o
}

var observer = NewObserver(time.Now)
var inactiveDone = func() <-chan struct{} { done := make(chan struct{}); close(done); return done }()

// Stored returns EXACTLY the supplied legacy value. Only an atomic admission
// load and a nonblocking channel send occur on the caller's path. No host method,
// clock, mutex, sync.Once or context callback can delay/fail a routing read.
func Stored(ctx context.Context, host Host, id, stored, source string) string {
	return observer.Stored(ctx, host, id, stored, source)
}

// Stored provides isolated observers with the same panic-contained routing seam.
func (o *Observer) Stored(ctx context.Context, host Host, id, stored, source string) (value string) {
	value = stored
	defer o.recoverPanic()
	o.Schedule(ctx, host, id, stored, source)
	return
}

// Schedule attempts admission only. Inactive/stopped observers and full queues
// drop and count. The channel is never closed, including during Stop, so racing
// readers cannot send on a closed queue; the boundary also contains any panic.
func (o *Observer) Schedule(_ context.Context, host Host, id, stored, source string) {
	defer o.recoverPanic()
	q := o.active.Load()
	if q == nil || id == "" {
		o.counts.suppressed.Add(1)
		return
	}
	select {
	case q.jobs <- observation{host: host, id: id, stored: stored, source: source}:
	default:
		o.counts.suppressed.Add(1)
	}
}

// Stop closes admission and cancels the worker, without waiting on a host call.
// Use Done to join it. Snapshot implementations must honor cancellation; Go
// cannot forcibly interrupt a host method that blocks without accepting context.
func (o *Observer) Stop() {
	if o != nil {
		if q := o.active.Swap(nil); q != nil {
			q.cancel()
		}
	}
}

// Done closes when this observer's worker exits. An inactive zero is already done.
func (o *Observer) Done() <-chan struct{} {
	if o == nil || o.done == nil {
		return inactiveDone
	}
	return o.done
}

// Stop ends the process observer during component/application shutdown.
func Stop() { observer.Stop() }

// Metrics exposes process-local sampled comparison counters for diagnostics.
func Metrics() supervisionwire.MetricsRecord { return observer.Metrics() }

// Metrics reads atomic diagnostic counters; no routing or bookkeeping lock is needed.
func (o *Observer) Metrics() supervisionwire.MetricsRecord {
	return supervisionwire.MetricsRecord{
		Compared: o.counts.compared.Load(), Different: o.counts.different.Load(), Defaults: o.counts.defaults.Load(), Overrides: o.counts.overrides.Load(), Other: o.counts.other.Load(), Errors: o.counts.errors.Load(), Suppressed: o.counts.suppressed.Load(),
	}
}

func (o *Observer) recoverPanic() {
	if recover() != nil && o != nil {
		o.counts.errors.Add(1)
	}
}
func (o *Observer) clock() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

func (o *Observer) run(q *admission) {
	for {
		select {
		case <-q.ctx.Done():
			return
		case job := <-q.jobs:
			if q.ctx.Err() != nil {
				return
			}
			o.execute(q.ctx, job)
		}
	}
}

// execute isolates the entire job, including host access, clock and logging. A
// failed host cannot escape onto the route or terminate this worker/process.
func (o *Observer) execute(parent context.Context, job observation) {
	defer o.recoverPanic()
	if job.host == nil || !reflect.TypeOf(job.host).Comparable() {
		o.counts.errors.Add(1)
		return
	}
	key := sampleKey{job.host, job.id}
	now := o.clock()
	if !o.admitSample(key, now) {
		o.counts.suppressed.Add(1)
		return
	}
	ctx, cancel := context.WithTimeout(parent, 250*time.Millisecond)
	defer cancel()
	if hostCtx := job.host.RunCtx(); hostCtx != nil {
		stop := context.AfterFunc(hostCtx, cancel)
		defer stop()
	}
	store, ok := job.host.Store().(SnapshotStore)
	if !ok {
		return
	}
	o.Compare(ctx, job.host, store, job.id, job.stored, job.source)
}

func (o *Observer) admitSample(key sampleKey, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.next == nil {
		o.next = map[sampleKey]time.Time{}
	}
	if now.Before(o.next[key]) {
		return false
	}
	if len(o.next) >= 4096 {
		o.next = map[sampleKey]time.Time{}
	}
	o.next[key] = now.Add(5 * time.Second)
	return true
}

// Compare is the synchronous, panic-contained measurement primitive for the
// worker and deterministic tests. No result from it can replace a recipient.
func (o *Observer) Compare(ctx context.Context, host Host, store SnapshotStore, id, stored, source string) {
	defer o.recoverPanic()
	snapshot, err := store.SupervisorShadowSnapshot(ctx, id)
	if err != nil {
		o.failed(host, id)
		return
	}
	entry, _, err := measure(snapshot, id, stored, source)
	if err != nil {
		o.failed(host, id)
		return
	}
	o.counts.compared.Add(1)
	if !entry.Different {
		return
	}
	o.counts.different.Add(1)
	switch entry.Class {
	case "a_dispatch_default":
		o.counts.defaults.Add(1)
	case "b_explicit_override":
		o.counts.overrides.Add(1)
	default:
		o.counts.other.Add(1)
	}
	now := o.clock() // an injected clock must not poison a held bookkeeping lock
	if !o.admitLog(sampleKey{host, id}, now) {
		o.counts.suppressed.Add(1)
		return
	}
	host.Logf("todo supervisor shadow: todo=%q stored=%q legacy_effective=%q tree=%q class=%s tree_status=%s", id, entry.Stored, entry.LegacyEffective, entry.Tree, entry.Class, entry.TreeStatus)
}

func (o *Observer) admitLog(key sampleKey, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen == nil {
		o.seen = map[sampleKey]bool{}
	}
	if o.seen[key] || len(o.seen) >= 10000 || !o.lastLog.IsZero() && now.Sub(o.lastLog) < time.Second {
		return false
	}
	o.seen[key], o.lastLog = true, now
	return true
}

func (o *Observer) failed(host Host, id string) {
	count := o.counts.errors.Add(1)
	if count&(count-1) == 0 {
		host.Logf("todo supervisor shadow: comparison unavailable todo=%q errors=%d", id, count)
	}
}
