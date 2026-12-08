package assistant

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// archiveFlakyStore fails the archive read while fails is above zero, counting every read, and can record the
// deadline each read was given.
type archiveFlakyStore struct {
	*fleetMem
	fails  atomic.Int32
	reads  atomic.Int32
	mu     sync.Mutex
	budget time.Duration
}

func (s *archiveFlakyStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == agentArchivesKey {
		s.reads.Add(1)
		if deadline, ok := ctx.Deadline(); ok {
			s.mu.Lock()
			s.budget = time.Until(deadline)
			s.mu.Unlock()
		}
		if s.fails.Add(-1) >= 0 {
			return false, errors.New("archive read failed")
		}
	}
	return s.fleetMem.Setting(ctx, key, out)
}

func (s *archiveFlakyStore) lastBudget() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.budget
}

// persistArchived stores rows[0] as archived, as a previous manager left it.
func persistArchived(t *testing.T, ft *fleetTest, row proto.Session) {
	t.Helper()
	key := runtimeListID("mac", row.SessionID)
	persisted := map[string]agentArchive{key: {Session: archiveSnapshot(row), Archived: true, ChangedAt: time.Now().UTC()}}
	if err := ft.st.PutSetting(t.Context(), agentArchivesKey, persisted); err != nil {
		t.Fatal(err)
	}
}

func archivedIn(list []proto.Session, sid string) bool {
	for _, row := range list {
		if row.SessionID == sid {
			return row.Archived
		}
	}
	return false
}

// A failed reload after the archive was published falls back on the snapshot, as a busy gate does: the archived row
// stays archived instead of leaking back as a live row.
func TestAgentArchiveLoadFailureFallsBackOnSnapshot(t *testing.T) {
	ft, rows := archiveTestService(t)
	h := ft.s
	persistArchived(t, ft, rows[0])
	if list, _, err := h.archivedSessions(t.Context(), "mac", rows, h.archiveMark()); err != nil || !archivedIn(list, rows[0].SessionID) {
		t.Fatalf("first load: %v %+v", err, list)
	}
	store := &archiveFlakyStore{fleetMem: ft.st}
	store.fails.Store(1 << 20)
	h.setStore(func() Store { return store })
	h.agentArchives.loaded = false // the next read goes to the database, which fails
	fresh := append([]proto.Session(nil), rows...)
	list, changed, err := h.archivedSessions(t.Context(), "mac", fresh, h.archiveMark())
	if err == nil {
		t.Fatal("a failed load reported success")
	}
	if changed || !archivedIn(list, rows[0].SessionID) || archivedIn(list, rows[1].SessionID) {
		t.Fatalf("failed load did not fall back on the snapshot: changed=%v %+v", changed, list)
	}
	if got := store.reads.Load(); got != 1 {
		t.Fatalf("a published snapshot is not a cold start: %d reads", got)
	}
	a, _, _ := h.applyArchives(t.Context(), "mac", append([]proto.Session(nil), rows...), h.archiveMark(), true)
	shown, part := a.apart()
	if len(part.rows) != 1 || part.rows[0].SessionID != rows[0].SessionID || len(shown) != 1 {
		t.Fatalf("apart from the snapshot: shown=%+v archived=%+v", shown, part.rows)
	}
}

// A cold manager (nothing published yet) retries a short database blip within one read, so the archived row is
// never shown as live on the first lists after a restart.
func TestAgentArchiveColdStartRetriesTransientFailure(t *testing.T) {
	ft, rows := archiveTestService(t)
	h := ft.s
	persistArchived(t, ft, rows[0])
	store := &archiveFlakyStore{fleetMem: ft.st}
	store.fails.Store(agentArchiveColdAttempts - 1)
	h.setStore(func() Store { return store })
	list, _, err := h.archivedSessions(t.Context(), "mac", rows, h.archiveMark())
	if err != nil {
		t.Fatalf("transient failure not retried: %v", err)
	}
	if !archivedIn(list, rows[0].SessionID) {
		t.Fatalf("archived row leaked on cold start: %+v", list)
	}
	if got := store.reads.Load(); got != agentArchiveColdAttempts {
		t.Fatalf("reads: %d", got)
	}
	if b := store.lastBudget(); b <= agentArchiveTimeout || b > agentArchiveColdTimeout {
		t.Fatalf("cold read budget: %v", b)
	}
}

// A persistent failure on a cold start is bounded: a few attempts, then the error, never an endless wait.
func TestAgentArchiveColdStartFailureIsBounded(t *testing.T) {
	ft, rows := archiveTestService(t)
	h := ft.s
	store := &archiveFlakyStore{fleetMem: ft.st}
	store.fails.Store(1 << 20)
	h.setStore(func() Store { return store })
	start := time.Now()
	if _, _, err := h.archivedSessions(t.Context(), "mac", rows, h.archiveMark()); err == nil {
		t.Fatal("persistent failure reported success")
	}
	if got := store.reads.Load(); got != agentArchiveColdAttempts {
		t.Fatalf("reads: %d", got)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("cold retries took %v", time.Since(start))
	}
	// A caller's own shorter deadline still wins.
	h.agentArchives.loaded = false
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := h.archivedSessions(ctx, "mac", rows, h.archiveMark()); err == nil {
		t.Fatal("expected failure")
	}
	if b := store.lastBudget(); b > 20*time.Millisecond {
		t.Fatalf("caller deadline ignored: %v", b)
	}
}

// The startup warm load keeps retrying until the database answers, publishing the snapshot list reads then use.
func TestAgentArchiveWarmLoadRetriesUntilLoaded(t *testing.T) {
	ft, rows := archiveTestService(t)
	h := ft.s
	persistArchived(t, ft, rows[0])
	store := &archiveFlakyStore{fleetMem: ft.st}
	store.fails.Store(4)
	h.setStore(func() Store { return store })
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.warmAgentArchivesEvery(t.Context(), time.Millisecond, 5*time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("warm load did not finish")
	}
	if h.agentArchives.snapshot.Load() == nil {
		t.Fatal("warm load published nothing")
	}
	if got := store.reads.Load(); got != 5 {
		t.Fatalf("reads: %d", got)
	}
	// While the gate is busy, a list read now has the warmed snapshot to fall back on.
	if err := h.agentArchives.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	list, _, err := h.archivedSessions(ctx, "mac", append([]proto.Session(nil), rows...), h.archiveMark())
	cancel()
	h.agentArchives.unlock()
	if err == nil || !archivedIn(list, rows[0].SessionID) {
		t.Fatalf("busy gate after warm load: %v %+v", err, list)
	}
}

// The warm load stops with the manager, and waits for a database that is not there yet without failing startup.
func TestAgentArchiveWarmLoadStopsWithContext(t *testing.T) {
	ft, _ := archiveTestService(t)
	h := ft.s
	h.setStore(func() Store { return nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.warmAgentArchivesEvery(ctx, time.Millisecond, 2*time.Millisecond)
	}()
	time.Sleep(20 * time.Millisecond)
	if h.agentArchives.snapshot.Load() != nil {
		t.Fatal("no store, yet a snapshot")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("warm load ignored cancellation")
	}
}
