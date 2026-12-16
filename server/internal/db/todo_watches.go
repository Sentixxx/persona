package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Task-scoped watches (docs/assistant/task-watches.md): one external object bound to one to-do. The store keeps the
// binding, its provider cursor and at most one pending event; the version column is a compare-and-swap guard, so two
// sweeps that observed the same change cannot both record (and route) it.

// Task watch statuses.
const (
	TodoWatchActive = "active"
	TodoWatchEnded  = "ended"
)

// ErrTodoWatchNotFound means no watch with that id is bound to that to-do.
var ErrTodoWatchNotFound = errors.New("task watch not found")

// TodoWatchRow is one task watch as stored. Target, Condition and Cursor are the provider's JSON; Pending is the
// undelivered (or delivered, kept for the record) last event, nil when none.
type TodoWatchRow struct {
	ID          string
	TodoID      string
	Kind        string
	TargetKey   string
	Target      json.RawMessage
	Condition   json.RawMessage
	Cursor      json.RawMessage
	Pending     json.RawMessage
	Status      string
	EndedReason string
	Version     int64
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CheckedAt   *time.Time
	LastError   string
	FiredAt     *time.Time
	Fires       int
}

// TodoWatchAdvance is one compare-and-swap write of a watch's observation: it applies only while the stored version is
// Version and the watch is active. Fired counts a new event.
type TodoWatchAdvance struct {
	ID        string
	Version   int64
	Cursor    json.RawMessage
	Pending   json.RawMessage
	CheckedAt time.Time
	LastError string
	Fired     bool
}

const todoWatchColumns = `id,todo_id,kind,target_key,target,condition,cursor,pending,status,ended_reason,version,created_by,
 created_at,updated_at,checked_at,last_error,fired_at,fires`

func scanTodoWatch(row pgx.Row) (TodoWatchRow, error) {
	var w TodoWatchRow
	var target, condition, cursor, pending []byte
	err := row.Scan(&w.ID, &w.TodoID, &w.Kind, &w.TargetKey, &target, &condition, &cursor, &pending, &w.Status,
		&w.EndedReason, &w.Version, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt, &w.CheckedAt, &w.LastError, &w.FiredAt, &w.Fires)
	if err != nil {
		return TodoWatchRow{}, err
	}
	w.Target, w.Condition, w.Cursor = json.RawMessage(target), json.RawMessage(condition), json.RawMessage(cursor)
	if len(pending) > 0 {
		w.Pending = json.RawMessage(pending)
	}
	return w, nil
}

func jsonOrEmpty(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte(`{}`)
	}
	return raw
}

func jsonOrNull(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return []byte(raw)
}

// BindTodoWatch binds w's target to its to-do, or returns the watch already bound to the same (to-do, kind, target
// key). An active binding keeps its cursor and only takes the new condition; an ended one is restarted from a fresh
// baseline (cursor and pending cleared, created_at moved to w.CreatedAt). created reports a new or restarted binding.
// ErrTodoNotFound when the to-do does not exist.
func (d *DB) BindTodoWatch(ctx context.Context, w TodoWatchRow) (out TodoWatchRow, created bool, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := LockTodoTx(ctx, tx, w.TodoID); err != nil {
			return err
		}
		existing, err := scanTodoWatch(tx.QueryRow(ctx, `SELECT `+todoWatchColumns+` FROM todo_watches
 WHERE todo_id=$1 AND kind=$2 AND target_key=$3 FOR UPDATE`, w.TodoID, w.Kind, w.TargetKey))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			out, err = scanTodoWatch(tx.QueryRow(ctx, `INSERT INTO todo_watches(id,todo_id,kind,target_key,target,condition,
 cursor,status,created_by,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,'{}','active',$7,$8,$8) RETURNING `+todoWatchColumns,
				w.ID, w.TodoID, w.Kind, w.TargetKey, jsonOrEmpty(w.Target), jsonOrEmpty(w.Condition), w.CreatedBy, w.CreatedAt))
			created = err == nil
			return err
		case err != nil:
			return err
		case existing.Status == TodoWatchActive:
			out, err = scanTodoWatch(tx.QueryRow(ctx, `UPDATE todo_watches SET condition=$2,target=$3,updated_at=$4,
 version=version+1 WHERE id=$1 RETURNING `+todoWatchColumns, existing.ID, jsonOrEmpty(w.Condition), jsonOrEmpty(w.Target), w.CreatedAt))
			return err
		default:
			out, err = scanTodoWatch(tx.QueryRow(ctx, `UPDATE todo_watches SET condition=$2,target=$3,cursor='{}',pending=NULL,
 status='active',ended_reason='',created_by=$4,created_at=$5,updated_at=$5,checked_at=NULL,last_error='',
 version=version+1 WHERE id=$1 RETURNING `+todoWatchColumns, existing.ID, jsonOrEmpty(w.Condition), jsonOrEmpty(w.Target),
				w.CreatedBy, w.CreatedAt))
			created = err == nil
			return err
		}
	})
	return out, created, err
}

// TodoWatches lists the watches bound to a to-do, active ones first, oldest first.
func (d *DB) TodoWatches(ctx context.Context, todoID string) ([]TodoWatchRow, error) {
	return d.queryTodoWatches(ctx, `SELECT `+todoWatchColumns+` FROM todo_watches WHERE todo_id=$1
 ORDER BY status='active' DESC, created_at, id`, todoID)
}

// TodoWatch reads one watch of a to-do. ErrTodoWatchNotFound when there is none.
func (d *DB) TodoWatch(ctx context.Context, todoID, id string) (TodoWatchRow, error) {
	w, err := scanTodoWatch(d.pool.QueryRow(ctx, `SELECT `+todoWatchColumns+` FROM todo_watches WHERE todo_id=$1 AND id=$2`, todoID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoWatchRow{}, ErrTodoWatchNotFound
	}
	return w, err
}

// ActiveTodoWatches lists every active watch, least recently checked first (never checked first), at most limit.
func (d *DB) ActiveTodoWatches(ctx context.Context, limit int) ([]TodoWatchRow, error) {
	if limit <= 0 {
		limit = 500
	}
	return d.queryTodoWatches(ctx, `SELECT `+todoWatchColumns+` FROM todo_watches WHERE status='active'
 ORDER BY checked_at NULLS FIRST, id LIMIT $1`, limit)
}

func (d *DB) queryTodoWatches(ctx context.Context, sql string, args ...any) ([]TodoWatchRow, error) {
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoWatchRow
	for rows.Next() {
		w, err := scanTodoWatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// AdvanceTodoWatch records one observation when the stored version still is a.Version and the watch is active. ok is
// false when another writer got there first (or the watch ended): the caller drops its observation.
func (d *DB) AdvanceTodoWatch(ctx context.Context, a TodoWatchAdvance) (ok bool, err error) {
	tag, err := d.pool.Exec(ctx, `UPDATE todo_watches SET cursor=$3,pending=$4,checked_at=$5,last_error=$6,
 fires=fires+CASE WHEN $7 THEN 1 ELSE 0 END,fired_at=CASE WHEN $7 THEN $5 ELSE fired_at END,
 updated_at=GREATEST(updated_at,$5),version=version+1 WHERE id=$1 AND version=$2 AND status='active'`,
		a.ID, a.Version, jsonOrEmpty(a.Cursor), jsonOrNull(a.Pending), a.CheckedAt, a.LastError, a.Fired)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// EndTodoWatch ends an active watch of a to-do (unbound, or its to-do closed). ok is false when it was not active.
// A version of 0 ends it whatever its version.
func (d *DB) EndTodoWatch(ctx context.Context, todoID, id string, version int64, reason string, at time.Time) (ok bool, err error) {
	tag, err := d.pool.Exec(ctx, `UPDATE todo_watches SET status='ended',ended_reason=$4,updated_at=$5,version=version+1
 WHERE todo_id=$1 AND id=$2 AND status='active' AND ($3=0 OR version=$3)`, todoID, id, version, reason, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
