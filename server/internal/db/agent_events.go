package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Agent events (migrations/manager/20261201130000_agent_events.sql, docs/assistant/agent-work.md "Agent event
// delivery"): the full text of an event the manager cut before it reached an Agent, and the machine events waiting for
// a busy Agent's next idle. The manager decides what to cut and when to deliver; the store keeps what it is given, one
// event per target and idempotency key.

// ErrAgentEventNotFound: no event has that id.
var ErrAgentEventNotFound = errors.New("agent event not found")

// AgentEvent is one row of agent_events.
type AgentEvent struct {
	ID               string
	Machine, Session string // the target; both "" for a brief spilled before its session exists
	Source           string
	IdemKey          string
	Body, Tail       string
	CreatedAt        time.Time
	Queued           bool
	DeliveredAt      *time.Time
}

const agentEventColumns = `id, machine_id, session_id, source, idem_key, body, tail, created_at, queued, delivered_at`

func scanAgentEvent(row pgx.Row) (AgentEvent, error) {
	var e AgentEvent
	err := row.Scan(&e.ID, &e.Machine, &e.Session, &e.Source, &e.IdemKey, &e.Body, &e.Tail, &e.CreatedAt, &e.Queued, &e.DeliveredAt)
	return e, err
}

// PutAgentEvent keeps e and answers it as kept, created true. An event with the same target and non-empty IdemKey kept
// before is answered instead, unchanged, created false: a sender's retry is one event, and a duplicate is not queued
// again.
func (d *DB) PutAgentEvent(ctx context.Context, e AgentEvent) (AgentEvent, bool, error) {
	got, err := scanAgentEvent(d.pool.QueryRow(ctx, `INSERT INTO agent_events
		(id, machine_id, session_id, source, idem_key, body, tail, created_at, queued)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (machine_id, session_id, idem_key) WHERE idem_key <> '' DO NOTHING
		RETURNING `+agentEventColumns,
		e.ID, e.Machine, e.Session, e.Source, e.IdemKey, e.Body, e.Tail, e.CreatedAt, e.Queued))
	if err == nil {
		return got, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) || e.IdemKey == "" {
		return AgentEvent{}, false, err
	}
	got, err = scanAgentEvent(d.pool.QueryRow(ctx, `SELECT `+agentEventColumns+` FROM agent_events
		WHERE machine_id = $1 AND session_id = $2 AND idem_key = $3`, e.Machine, e.Session, e.IdemKey))
	return got, false, err
}

// AgentEventByID is the event with id, or ErrAgentEventNotFound.
func (d *DB) AgentEventByID(ctx context.Context, id string) (AgentEvent, error) {
	e, err := scanAgentEvent(d.pool.QueryRow(ctx, `SELECT `+agentEventColumns+` FROM agent_events WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentEvent{}, ErrAgentEventNotFound
	}
	return e, err
}

// WaitingAgentEvents are the queued, undelivered events for one target, oldest first, at most limit.
func (d *DB) WaitingAgentEvents(ctx context.Context, machine, session string, limit int) ([]AgentEvent, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+agentEventColumns+` FROM agent_events
		WHERE machine_id = $1 AND session_id = $2 AND queued AND delivered_at IS NULL
		ORDER BY created_at, id LIMIT $3`, machine, session, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgentEvent, error) { return scanAgentEvent(r) })
}

// AgentEventTarget is a target with events waiting, and when the oldest was kept.
type AgentEventTarget struct {
	Machine, Session string
	Oldest           time.Time
}

// AgentEventTargets are the targets with queued, undelivered events: what a restarted manager delivers.
func (d *DB) AgentEventTargets(ctx context.Context) ([]AgentEventTarget, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id, session_id, min(created_at) FROM agent_events
		WHERE queued AND delivered_at IS NULL GROUP BY machine_id, session_id ORDER BY min(created_at)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgentEventTarget, error) {
		var t AgentEventTarget
		err := r.Scan(&t.Machine, &t.Session, &t.Oldest)
		return t, err
	})
}

// MarkAgentEventsDelivered records that the events ids reached their Agent at at. An event already marked keeps its
// first time.
func (d *DB) MarkAgentEventsDelivered(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := d.pool.Exec(ctx, `UPDATE agent_events SET delivered_at = $2 WHERE id = ANY($1) AND delivered_at IS NULL`, ids, at)
	return err
}

// DropAgentEvents marks the waiting events of a target that ended for good as delivered at at, so nothing retries
// them; their text stays readable until it is pruned. It answers how many it dropped.
func (d *DB) DropAgentEvents(ctx context.Context, machine, session string, at time.Time) (int64, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE agent_events SET delivered_at = $3
		WHERE machine_id = $1 AND session_id = $2 AND queued AND delivered_at IS NULL`, machine, session, at)
	return tag.RowsAffected(), err
}

// PruneAgentEvents deletes the events kept before cutoff, waiting ones included: an event no Agent took in that long
// (its session gone without a trace) is stale.
func (d *DB) PruneAgentEvents(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM agent_events WHERE created_at < $1`, cutoff)
	return tag.RowsAffected(), err
}
