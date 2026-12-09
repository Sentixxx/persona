package supervisionshadow

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

type admissionStore struct{ *platformtest.MemStore }

func (admissionStore) SupervisorShadowSnapshot(context.Context, string) (db.SupervisorShadowSnapshot, error) {
	return db.SupervisorShadowSnapshot{}, nil
}

func TestAdmissionNeverWaitsForBookkeeping(t *testing.T) {
	o := NewObserver(time.Now)
	t.Cleanup(func() { o.Stop(); <-o.Done() })
	host := platformtest.NewBase(t)
	host.SetStore(&admissionStore{MemStore: &platformtest.MemStore{}})
	o.mu.Lock()
	done := make(chan string, 1)
	go func() { done <- o.Stored(context.Background(), host, "task", "original", "") }()
	select {
	case got := <-done:
		if got != "original" {
			t.Error("changed route")
		}
	case <-time.After(200 * time.Millisecond):
		o.mu.Unlock()
		t.Fatal("admission acquired the bookkeeping mutex")
	}
	o.mu.Unlock()
}

func TestAdmissionBoundaryContainsPanic(t *testing.T) {
	// Production never closes the queue; this injects a scheduling fault to pin
	// the admission boundary independently from the worker's recovery boundary.
	var o Observer
	closed := make(chan observation)
	close(closed)
	o.active.Store(&admission{jobs: closed})
	if got := o.Stored(context.Background(), nil, "task", "original", ""); got != "original" {
		t.Fatal("panic changed routing")
	}
	if o.Metrics().Errors != 1 {
		t.Fatal("scheduling panic was not counted")
	}
	var absent *Observer
	if got := absent.Stored(context.Background(), nil, "task", "original", ""); got != "original" {
		t.Fatal("inactive panic changed routing")
	}
}
