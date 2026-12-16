// Package taskwatchtest is an in-memory taskwatch.Store for tests, with db.DB's task watch semantics: one binding per
// (task, kind, target key) and a version compare-and-swap on every advance.
//
//persona:layer testkit
package taskwatchtest

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// MemStore mirrors db.DB's task watch semantics (unique target per task, version compare-and-swap).
type MemStore struct {
	Mu    sync.Mutex
	Rows  map[string]*db.TodoWatchRow
	Todos map[string]bool
	// BeforeAdvance runs before each advance: a concurrent writer in tests.
	BeforeAdvance func(a db.TodoWatchAdvance)
}

// NewMemStore is an empty store. With todos, only those tasks exist (binding another is db.ErrTodoNotFound); with
// none, every task does.
func NewMemStore(todos ...string) *MemStore {
	m := &MemStore{Rows: map[string]*db.TodoWatchRow{}}
	if len(todos) > 0 {
		m.Todos = map[string]bool{}
	}
	for _, t := range todos {
		m.Todos[t] = true
	}
	return m
}

// BindTodoWatch is db.DB.BindTodoWatch.
func (m *MemStore) BindTodoWatch(_ context.Context, w db.TodoWatchRow) (db.TodoWatchRow, bool, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Todos != nil && !m.Todos[w.TodoID] {
		return db.TodoWatchRow{}, false, db.ErrTodoNotFound
	}
	for _, r := range m.Rows {
		if r.TodoID == w.TodoID && r.Kind == w.Kind && r.TargetKey == w.TargetKey {
			r.Condition, r.Target, r.Version = w.Condition, w.Target, r.Version+1
			if r.Status == db.TodoWatchEnded {
				r.Status, r.Cursor, r.Pending, r.CreatedAt, r.CheckedAt = db.TodoWatchActive, nil, nil, w.CreatedAt, nil
				return *r, true, nil
			}
			return *r, false, nil
		}
	}
	w.Status, w.Version, w.UpdatedAt = db.TodoWatchActive, 1, w.CreatedAt
	m.Rows[w.ID] = &w
	return w, true, nil
}

// TodoWatches is db.DB.TodoWatches.
func (m *MemStore) TodoWatches(_ context.Context, todoID string) ([]db.TodoWatchRow, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	var out []db.TodoWatchRow
	for _, r := range m.Rows {
		if r.TodoID == todoID {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// TodoWatch is db.DB.TodoWatch.
func (m *MemStore) TodoWatch(_ context.Context, todoID, id string) (db.TodoWatchRow, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if r, ok := m.Rows[id]; ok && r.TodoID == todoID {
		return *r, nil
	}
	return db.TodoWatchRow{}, db.ErrTodoWatchNotFound
}

// ActiveTodoWatches is db.DB.ActiveTodoWatches.
func (m *MemStore) ActiveTodoWatches(_ context.Context, limit int) ([]db.TodoWatchRow, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	var out []db.TodoWatchRow
	for _, r := range m.Rows {
		if r.Status == db.TodoWatchActive {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b db.TodoWatchRow) int {
		switch {
		case a.CheckedAt == nil && b.CheckedAt != nil:
			return -1
		case a.CheckedAt != nil && b.CheckedAt == nil:
			return 1
		case a.CheckedAt != nil && !a.CheckedAt.Equal(*b.CheckedAt):
			return a.CheckedAt.Compare(*b.CheckedAt)
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return out[:min(limit, len(out))], nil
}

// AdvanceTodoWatch is db.DB.AdvanceTodoWatch.
func (m *MemStore) AdvanceTodoWatch(_ context.Context, a db.TodoWatchAdvance) (bool, error) {
	if m.BeforeAdvance != nil {
		m.BeforeAdvance(a)
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	r, ok := m.Rows[a.ID]
	if !ok || r.Version != a.Version || r.Status != db.TodoWatchActive {
		return false, nil
	}
	at := a.CheckedAt
	r.Cursor, r.CheckedAt, r.LastError, r.Version = a.Cursor, &at, a.LastError, r.Version+1
	r.Pending = nil
	if len(a.Pending) > 0 {
		r.Pending = append(json.RawMessage(nil), a.Pending...)
	}
	if a.Fired {
		r.Fires++
		r.FiredAt = &at
	}
	return true, nil
}

// EndTodoWatch is db.DB.EndTodoWatch.
func (m *MemStore) EndTodoWatch(_ context.Context, todoID, id string, version int64, reason string, at time.Time) (bool, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	r, ok := m.Rows[id]
	if !ok || r.TodoID != todoID || r.Status != db.TodoWatchActive || version != 0 && r.Version != version {
		return false, nil
	}
	r.Status, r.EndedReason, r.UpdatedAt, r.Version = db.TodoWatchEnded, reason, at, r.Version+1
	return true, nil
}
