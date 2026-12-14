package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type poolSearchStore struct {
	searchStore
	roles *pooltest.Roles
}

func (s poolSearchStore) SearchReset(ctx context.Context) (int64, error) {
	if err := s.roles.Record(ctx, "SearchReset"); err != nil {
		return 0, err
	}
	return s.searchStore.SearchReset(ctx)
}

func (s poolSearchStore) SearchCursors(ctx context.Context) ([]db.SearchCursorRow, error) {
	if err := s.roles.Record(ctx, "SearchCursors"); err != nil {
		return nil, err
	}
	return s.searchStore.SearchCursors(ctx)
}

func (s poolSearchStore) PutSearchItems(ctx context.Context, machine, session, history string, after int, rows []db.SearchItemRow, reset bool) error {
	if err := s.roles.Record(ctx, "PutSearchItems"); err != nil {
		return err
	}
	return s.searchStore.PutSearchItems(ctx, machine, session, history, after, rows, reset)
}

func (s poolSearchStore) SearchAssistantItems(ctx context.Context, machines, sessions, words []string, per int) ([]db.SearchHitRow, error) {
	if err := s.roles.Record(ctx, "SearchAssistantItems"); err != nil {
		return nil, err
	}
	return s.searchStore.SearchAssistantItems(ctx, machines, sessions, words, per)
}

func backgroundSearchService(t *testing.T, st Store, index searchStore) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Rev: 1, Status: proto.StatusIdle, UpdatedAt: time.Now()})
	s := newServiceOn(t, f, st)
	s.search.store = index
	s.search.fetch = (&chatFeed{items: map[string][]proto.Item{"chat": {msg(1, "user", "hello background pool")}}}).fetch
	return s
}

func TestSearchLoopUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	t.Run("role-checked store", func(t *testing.T) {
		store := newMemSearch()
		roles := pooltest.NewRoles()
		s := backgroundSearchService(t, nil, poolSearchStore{store, roles})
		pooltest.StartLoop(t, s.searchLoop)
		waitFor(t, "background index write", func() bool {
			rows, err := store.SearchCursors(t.Context())
			return err == nil && len(rows) == 1
		})
		roles.Require(t, db.PoolBackground, "SearchReset", "SearchCursors", "PutSearchItems")
		roles.AllowForeground()
		if ans := s.searchChats(db.WithRole(t.Context(), db.PoolForeground), "hello", searchLimit); len(ans.Results) != 1 {
			t.Fatalf("foreground search results = %+v", ans.Results)
		}
		roles.Require(t, db.PoolForeground, "SearchAssistantItems")
	})

	t.Run("postgres pool", func(t *testing.T) {
		database := pooltest.OpenManager(t)
		s := backgroundSearchService(t, database, database)
		pooltest.HoldForeground(t, database)
		pooltest.StartLoop(t, s.searchLoop)
		waitFor(t, "committed background index entry", func() bool {
			hits, err := database.SearchAssistantItems(db.Background(t.Context()), []string{"server"}, []string{"chat"}, []string{"hello"}, 5)
			return err == nil && len(hits) == 1
		})
	})
}

type poolSuperviseStore struct {
	*fleetMem
	roles *pooltest.Roles
}

func (s poolSuperviseStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if err := s.roles.Record(ctx, "Setting:"+key); err != nil {
		return false, err
	}
	return s.fleetMem.Setting(ctx, key, out)
}

func (s poolSuperviseStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := s.roles.Record(ctx, "PutSetting:"+key); err != nil {
		return err
	}
	return s.fleetMem.PutSetting(ctx, key, v)
}

func TestSuperviseLoopUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	st := &poolSuperviseStore{fleetMem: newFleetMem(), roles: pooltest.NewRoles()}
	st.roles.AllowForeground()
	s := newServiceOn(t, newFakeHub(), st)
	st.roles.HoldForeground()
	pooltest.StartLoop(t, s.superviseLoop)
	waitFor(t, "supervision ledger write", func() bool { return st.roles.Saw("PutSetting:" + taskTurnsKey) })
	st.roles.Require(t, db.PoolBackground, "Setting:"+taskTurnsKey, "PutSetting:"+taskTurnsKey)
}
