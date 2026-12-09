package supervisionshadow_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionshadow"
	"github.com/nwverse/persona/server/internal/db"
)

type faultHost struct {
	*platformtest.FakeBase
	fault   string
	entered chan struct{}
	release <-chan struct{}
}

func (h *faultHost) trip() {
	select {
	case h.entered <- struct{}{}:
	default:
	}
}
func (h *faultHost) Store() platform.Store {
	if h.fault == "store" {
		h.trip()
		panic("store panic")
	}
	if h.fault == "blocked" {
		h.trip()
		<-h.release
	}
	return h.FakeBase.Store()
}
func (h *faultHost) RunCtx() context.Context {
	if h.fault == "context" {
		h.trip()
		panic("context panic")
	}
	return h.FakeBase.RunCtx()
}
func (h *faultHost) Logf(format string, args ...any) {
	if h.fault == "logger" {
		h.trip()
		panic("logger panic")
	}
	h.FakeBase.Logf(format, args...)
}

type panickingSnapshot struct {
	*platformtest.MemStore
	entered chan struct{}
}

func (s *panickingSnapshot) SupervisorShadowSnapshot(context.Context, string) (db.SupervisorShadowSnapshot, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	panic("snapshot panic")
}

func observerForTest(t *testing.T) *supervisionshadow.Observer {
	t.Helper()
	o := supervisionshadow.NewObserver(time.Now)
	t.Cleanup(func() {
		o.Stop()
		select {
		case <-o.Done():
		case <-time.After(5 * time.Second):
			t.Error("observer worker did not exit")
		}
	})
	return o
}

func awaitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("did not reach %s", what)
	}
}

// The result must arrive while the callback is still blocked, independently of
// the worker's timeout. A synchronous Store/clock/bookkeeping wait fails here.
func routedValue(t *testing.T, o *supervisionshadow.Observer, h supervisionshadow.Host, id string) {
	t.Helper()
	result := make(chan string, 1)
	go func() { result <- o.Stored(t.Context(), h, id, "original/recipient", "explicit") }()
	select {
	case value := <-result:
		if value != "original/recipient" {
			t.Fatalf("shadow changed route: %q", value)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("routing waited for shadow work")
	}
}

func TestShadowPanicIsolationAndWorkerSurvival(t *testing.T) {
	for _, fault := range []string{"store", "snapshot", "logger", "context"} {
		t.Run(fault, func(t *testing.T) {
			o := observerForTest(t)
			h := &faultHost{FakeBase: platformtest.NewBase(t), fault: fault, entered: make(chan struct{}, 1)}
			if fault == "snapshot" {
				h.SetStore(&panickingSnapshot{MemStore: &platformtest.MemStore{}, entered: h.entered})
			} else {
				h.SetStore(&snapshotStore{MemStore: &platformtest.MemStore{}, snapshot: fixture()})
			}
			routedValue(t, o, h, "panic-"+fault)
			awaitSignal(t, h.entered, fault)
			// Reaching this next snapshot proves that recovery completed and that the
			// single worker survived, including a logger panic after comparison.
			alive := make(chan struct{}, 1)
			healthy := platformtest.NewBase(t)
			healthy.SetStore(&snapshotStore{MemStore: &platformtest.MemStore{}, snapshot: fixture(), started: alive})
			routedValue(t, o, healthy, "after-"+fault)
			awaitSignal(t, alive, "next healthy job")
			if o.Metrics().Errors == 0 {
				t.Fatal("panic was not counted")
			}
		})
	}
}

func TestShadowBlockedWorkerAndFullQueueDoNotBlockRouting(t *testing.T) {
	o := observerForTest(t)
	release := make(chan struct{})
	defer close(release)
	h := &faultHost{FakeBase: platformtest.NewBase(t), fault: "blocked", entered: make(chan struct{}, 1), release: release}
	h.SetStore(&snapshotStore{MemStore: &platformtest.MemStore{}, snapshot: fixture()})
	routedValue(t, o, h, "blocked")
	awaitSignal(t, h.entered, "blocked Store")
	// The Store callback has not returned: fill and overflow the queue while it
	// remains blocked. Every routing result must still be immediate and unchanged.
	for i := range 256 {
		routedValue(t, o, h, fmt.Sprint("queued-", i))
	}
	if o.Metrics().Suppressed == 0 {
		t.Fatal("full queue drops were not counted")
	}
}

func TestObserverStopExitsAndCancelsWorkers(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprint(active), func(t *testing.T) {
			// Joining each worker directly is stronger than comparing process-wide
			// goroutine counts, which include unrelated test/runtime goroutines.
			for i := range 24 {
				o := supervisionshadow.NewObserver(time.Now)
				if active {
					h := platformtest.NewBase(t)
					started := make(chan struct{}, 1)
					h.SetStore(&snapshotStore{MemStore: &platformtest.MemStore{}, snapshot: fixture(), started: started, release: make(chan struct{})})
					o.Schedule(t.Context(), h, fmt.Sprint(i), "stored", "")
					awaitSignal(t, started, "cancellable snapshot")
				}
				o.Stop()
				o.Stop()
				awaitSignal(t, o.Done(), "worker shutdown")
				before := o.Metrics().Suppressed
				routedValue(t, o, nil, "after-stop")
				if o.Metrics().Suppressed != before+1 {
					t.Fatal("stopped admission was not counted")
				}
			}
		})
	}
	var zero supervisionshadow.Observer
	routedValue(t, &zero, nil, "not-ready")
	awaitSignal(t, zero.Done(), "inactive observer")
	if zero.Metrics().Suppressed != 1 {
		t.Fatal("not-ready admission was not counted")
	}
}

func TestObserverConcurrentStopAndAdmission(t *testing.T) {
	o := observerForTest(t)
	h := platformtest.NewBase(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if value := o.Stored(t.Context(), h, "racing", "original", ""); value != "original" {
					t.Error("changed routing")
				}
			}
		}()
	}
	o.Stop()
	wg.Wait()
	awaitSignal(t, o.Done(), "concurrent stop")
}
