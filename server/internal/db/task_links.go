package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// TaskLinkRole describes why a task is associated with an external reference. Its zero value is invalid.
type TaskLinkRole struct{ name string }

// String returns the stored role name.
func (role TaskLinkRole) String() string { return role.name }

// TaskLinkDelivery is the only role that can participate in delivery acceptance.
func TaskLinkDelivery() TaskLinkRole { return TaskLinkRole{name: "delivery"} }

// TaskLinkReference points to related information.
func TaskLinkReference() TaskLinkRole { return TaskLinkRole{name: "reference"} }

// TaskLinkContext supplies background for a task.
func TaskLinkContext() TaskLinkRole { return TaskLinkRole{name: "context"} }

// ErrInvalidTaskLinkRole means a write or a role filter supplied an unknown role.
var ErrInvalidTaskLinkRole = errors.New("invalid task link role")

func (role TaskLinkRole) validate() error {
	switch role {
	case TaskLinkDelivery(), TaskLinkReference(), TaskLinkContext():
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTaskLinkRole, role.name)
	}
}

// TaskLinkAttributes holds the mutable fields. Nil MetaJSON clears annotations;
// execution identity and lifecycle metadata on session-tree links are preserved.
type TaskLinkAttributes struct {
	SourceExtension string
	SourceKind      string // Empty preserves legacy explicit writes; session-tree links default to binding.
	Confidence      string
	Role            TaskLinkRole
	DeliveryState   string // Set only for TaskLinkDelivery.
	Label           string
	URL             string
	MetaJSON        json.RawMessage
}

// TaskLinkRow is a manager's stored association between a task and an external reference.
type TaskLinkRow struct {
	ID          string
	TaskID      string
	Kind        string
	ExternalRef string
	TaskLinkAttributes
	State      string // Decided by the domain; use RejectLink or ConfirmLink to change it explicitly.
	RejectedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// TaskLinkStore persists generic associations. The existing binding stores own external sources and thread routing.
type TaskLinkStore struct {
	pool    *guardedPool
	queries interface {
		rowQuerier
		QueryRow(context.Context, string, ...any) pgx.Row
	}
}

// TaskLinks uses the manager's existing pool.
func (d *DB) TaskLinks() TaskLinkStore { return TaskLinkStore{pool: d.pool, queries: d.pool} }

// TaskLinksTx uses the caller's transaction for all operations on the returned store.
func TaskLinksTx(tx pgx.Tx) TaskLinkStore { return TaskLinkStore{queries: tx} }

func (s TaskLinkStore) withWriteTx(ctx context.Context, fn func(dbExec) error) error {
	if s.pool != nil {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(tx) })
	}
	exec, ok := s.queries.(dbExec)
	if !ok {
		return fmt.Errorf("task links store cannot execute graph dual-write")
	}
	return fn(exec)
}

// WithTodoAgents commits a task-link command and its compatibility snapshot
// together. The assistant publishes the snapshot while holding its writing lock.
func (s TaskLinkStore) WithTodoAgents(ctx context.Context, taskID string, action func(TaskLinkStore) (TaskLinkRow, error)) (TaskLinkRow, []TodoAgentRow, error) {
	var link TaskLinkRow
	var agents []TodoAgentRow
	err := s.withWriteTx(ctx, func(exec dbExec) error {
		tx, ok := exec.(pgx.Tx)
		if !ok {
			return errors.New("task link snapshot requires a transaction")
		}
		var err error
		link, err = action(TaskLinksTx(tx))
		if err != nil {
			return err
		}
		agents, err = projectedTodoAgentsTx(ctx, tx, []string{taskID})
		return err
	})
	return link, agents, err
}

const taskLinkColumns = `id, task_id, kind, external_ref, source_extension, role, delivery_state,
    label, url, meta_json, created_at, updated_at, state, source_kind, confidence, rejected_at`

// ErrTaskLinkTombstone means an automatic writer tried to restore an owner-rejected association.
var ErrTaskLinkTombstone = errors.New("task link rejected by owner")

// ErrTaskLinkExists preserves create-only semantics for an association that is already active.
var ErrTaskLinkExists = errors.New("task link already exists")

// lockTaskLinkTask serializes decisions even when the link does not exist yet. The unique association constraint
// remains the final guard. Using the owning task also works for stores bound to an existing transaction.
func lockTaskLinkTask(ctx context.Context, exec dbExec, taskID string) error {
	var id string
	return exec.QueryRow(ctx, `SELECT id FROM todos WHERE id = $1 FOR UPDATE`, taskID).Scan(&id)
}

// TaskLinkLifecycle is the storage contract passed to the manager's pure governance policy.
type TaskLinkLifecycle struct {
	State      string
	SourceKind string
	Confidence string
	RejectedAt *time.Time
}

// TaskLinkDecision is the policy result evaluated while the store holds its write transaction.
type TaskLinkDecision struct {
	Lifecycle          TaskLinkLifecycle
	ShouldWrite        bool
	BlockedByTombstone bool
}

// TaskLinkGovernance is installed by the manager. The shared database package owns locking and persistence,
// and never imports a domain package. Implementations must be stateless and perform no I/O.
type TaskLinkGovernance interface {
	Decide(current *TaskLinkLifecycle, source, confidence string, automatic bool, at time.Time) (TaskLinkDecision, error)
	Confirm(current TaskLinkLifecycle, at time.Time) (TaskLinkDecision, error)
	Reject(current TaskLinkLifecycle, at time.Time) (TaskLinkDecision, error)
	AllowsAutomation(state string) (bool, error)
}

// The policy is process-wide and immutable: every manager database and caller-owned transaction uses the same rules.
// Atomic publication also makes a store opened before manager initialization fail closed instead of racing it.
var taskLinkGovernanceOnce sync.Once
var taskLinkGovernance atomic.Pointer[TaskLinkGovernance]

// RegisterTaskLinkGovernance installs the manager policy once, before task-link writes are served.
func RegisterTaskLinkGovernance(policy TaskLinkGovernance) {
	if policy == nil {
		panic("nil task link governance policy")
	}
	taskLinkGovernanceOnce.Do(func() { taskLinkGovernance.Store(&policy) })
}

func taskLinkPolicy() (TaskLinkGovernance, error) {
	policy := taskLinkGovernance.Load()
	if policy == nil {
		return nil, errors.New("task link governance policy is not installed")
	}
	return *policy, nil
}

func taskLinkDecision(current *TaskLinkLifecycle, kind string, attributes TaskLinkAttributes, automatic bool, at time.Time) (TaskLinkDecision, error) {
	sourceKind := attributes.SourceKind
	if sourceKind == "" {
		sourceKind = "manual"
		if kind == sessionTreeTodoLinkKind {
			sourceKind = "binding"
		}
	}
	policy, err := taskLinkPolicy()
	if err != nil {
		return TaskLinkDecision{}, err
	}
	return policy.Decide(current, sourceKind, attributes.Confidence, automatic, at)
}

func taskLinkLifecycle(link TaskLinkRow) TaskLinkLifecycle {
	return TaskLinkLifecycle{State: link.State, SourceKind: link.SourceKind, Confidence: link.Confidence, RejectedAt: link.RejectedAt}
}

func applyTaskLinkDecision(link TaskLinkRow, decision TaskLinkDecision) TaskLinkRow {
	record := decision.Lifecycle
	link.State, link.SourceKind, link.Confidence, link.RejectedAt = record.State, record.SourceKind, record.Confidence, record.RejectedAt
	return link
}

func saveTaskLinkTx(ctx context.Context, exec dbExec, link TaskLinkRow, insert bool) (TaskLinkRow, error) {
	var saved TaskLinkRow
	var err error
	var previous *TaskLinkRow
	if !insert && link.Kind == sessionTreeTodoLinkKind {
		prior, readErr := scanTaskLink(exec.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links WHERE id=$1 AND task_id=$2 FOR UPDATE`, link.ID, link.TaskID))
		if readErr != nil {
			return TaskLinkRow{}, readErr
		}
		previous = &prior
	}
	link, err = normalizeTodoNodeLink(link)
	if err != nil {
		return TaskLinkRow{}, err
	}
	if insert {
		saved, err = scanTaskLink(exec.QueryRow(ctx, `INSERT INTO task_links (`+taskLinkColumns+`)
            VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, '{}'::jsonb), $11, $12, $13, $14, $15, $16)
            RETURNING `+taskLinkColumns, link.ID, link.TaskID, link.Kind, link.ExternalRef, link.SourceExtension,
			link.Role.name, link.DeliveryState, link.Label, link.URL, link.MetaJSON, link.CreatedAt, link.UpdatedAt,
			link.State, link.SourceKind, link.Confidence, link.RejectedAt))
	} else {
		saved, err = scanTaskLink(exec.QueryRow(ctx, `UPDATE task_links SET source_extension = $2, role = $3,
            delivery_state = $4, label = $5, url = $6, meta_json = COALESCE($7, '{}'::jsonb), updated_at = $8,
            state = $10, source_kind = $11, confidence = $12, rejected_at = $13
            WHERE id = $1 AND task_id = $9 RETURNING `+taskLinkColumns,
			link.ID, link.SourceExtension, link.Role.name, link.DeliveryState, link.Label, link.URL, link.MetaJSON,
			link.UpdatedAt, link.TaskID, link.State, link.SourceKind, link.Confidence, link.RejectedAt))
	}
	if err != nil {
		return TaskLinkRow{}, err
	}
	if err := mirrorTodoNodeLinkTx(ctx, exec, saved, previous); err != nil {
		return TaskLinkRow{}, err
	}
	saved, err = captureTodoAgentSnapshotsTx(ctx, exec, saved, previous)
	if err != nil {
		return TaskLinkRow{}, err
	}
	return saved, syncTaskLinkGraphTx(ctx, exec, saved)
}

// CreateLink inserts a governed link. An active duplicate returns ErrTaskLinkExists.
// Explicit sources can revive tombstones; automatic sources return ErrTaskLinkTombstone without modifying them.
func (s TaskLinkStore) CreateLink(ctx context.Context, link TaskLinkRow) (TaskLinkRow, error) {
	return s.createLink(ctx, link, false, true)
}

// UpsertLink records or refreshes an exact association under domain governance, retaining its ID and creation time.
func (s TaskLinkStore) UpsertLink(ctx context.Context, link TaskLinkRow) (TaskLinkRow, error) {
	return s.createLink(ctx, link, false)
}

func (s TaskLinkStore) createLink(ctx context.Context, link TaskLinkRow, automatic bool, createOnly ...bool) (TaskLinkRow, error) {
	if err := link.Role.validate(); err != nil {
		return TaskLinkRow{}, err
	}
	var saved TaskLinkRow
	err := s.withWriteTx(ctx, func(exec dbExec) error {
		if link.Kind == sessionTreeTodoLinkKind {
			// Generic callers can annotate a link, but cannot choose projection
			// identity or workspace provenance through metadata.
			base := link
			base.State, base.RejectedAt = "confirmed", nil
			base.MetaJSON = json.RawMessage(`{"source":"binding"}`)
			var err error
			link.TaskLinkAttributes, err = preserveTodoNodeBindingMetadata(base, link.TaskLinkAttributes)
			if err != nil {
				return err
			}
			machine, session, valid := strings.Cut(link.ExternalRef, "/")
			if !valid || machine == "" || session == "" {
				return sessiontree.ErrInvalidRef
			}
			if tx, ok := exec.(pgx.Tx); ok {
				key, err := findTodoNodeKeyTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: session})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				link.ExternalRef = SessionTreeTodoLinkRef(key.MachineID, key.SessionID)
			}
		}
		if err := lockTaskLinkTask(ctx, exec, link.TaskID); err != nil {
			return err
		}
		current, err := scanTaskLink(exec.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links
            WHERE task_id = $1 AND kind = $2 AND external_ref = $3 FOR UPDATE`, link.TaskID, link.Kind, link.ExternalRef))
		insert := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !insert {
			return err
		}
		var state *TaskLinkLifecycle
		if !insert {
			lifecycle := taskLinkLifecycle(current)
			state = &lifecycle
			link.ID, link.CreatedAt, link.RejectedAt = current.ID, current.CreatedAt, current.RejectedAt
		}
		decision, err := taskLinkDecision(state, link.Kind, link.TaskLinkAttributes, automatic, link.UpdatedAt)
		if err != nil {
			return err
		}
		if decision.BlockedByTombstone {
			return ErrTaskLinkTombstone
		}
		if !insert && len(createOnly) != 0 && createOnly[0] && current.State != "rejected" {
			return ErrTaskLinkExists
		}
		if !decision.ShouldWrite {
			saved = current
			return nil
		}
		if !insert {
			link.TaskLinkAttributes, err = preserveTodoNodeBindingMetadata(current, link.TaskLinkAttributes)
			if err != nil {
				return err
			}
			if current.State == "rejected" && decision.Lifecycle.State == "confirmed" && link.Kind == sessionTreeTodoLinkKind {
				var meta map[string]json.RawMessage
				if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
					return err
				}
				delete(meta, "released_at")
				delete(meta, "dismissed_at")
				link.MetaJSON, err = json.Marshal(meta)
				if err != nil {
					return err
				}
			}
		}
		link = applyTaskLinkDecision(link, decision)
		saved, err = saveTaskLinkTx(ctx, exec, link, insert)
		return err
	})
	return saved, err
}

// GetLink reads an active link by ID. Missing and rejected links return pgx.ErrNoRows.
func (s TaskLinkStore) GetLink(ctx context.Context, id string) (TaskLinkRow, error) {
	return scanTaskLink(s.queries.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links WHERE id = $1 AND state <> 'rejected'`, id))
}

// GetLinkIncludingRejected explicitly reads a link or tombstone by ID.
func (s TaskLinkStore) GetLinkIncludingRejected(ctx context.Context, id string) (TaskLinkRow, error) {
	return scanTaskLink(s.queries.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links WHERE id = $1`, id))
}

// Lookup reads an exact association, including its tombstone, for governance and automation decisions.
func (s TaskLinkStore) Lookup(ctx context.Context, taskID, kind, externalRef string) (TaskLinkRow, error) {
	return scanTaskLink(s.queries.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links
        WHERE task_id = $1 AND kind = $2 AND external_ref = $3`, taskID, kind, externalRef))
}

// AllowsAutomation fails closed on missing, unreadable, or unknown states. Only confirmed links permit side effects.
func (s TaskLinkStore) AllowsAutomation(ctx context.Context, taskID, kind, externalRef string) (bool, error) {
	link, err := s.Lookup(ctx, taskID, kind, externalRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	policy, err := taskLinkPolicy()
	if err != nil {
		return false, err
	}
	return policy.AllowsAutomation(link.State)
}

// UpdateLink replaces an active link's attributes within its task. Rejected links return pgx.ErrNoRows;
// an owner can restore them with ConfirmLink or CreateLink.
func (s TaskLinkStore) UpdateLink(ctx context.Context, taskID, id string, attributes TaskLinkAttributes, at time.Time) (TaskLinkRow, error) {
	if err := attributes.Role.validate(); err != nil {
		return TaskLinkRow{}, err
	}
	return s.changeLink(ctx, taskID, id, false, func(current TaskLinkRow) (TaskLinkRow, error) {
		lifecycle := taskLinkLifecycle(current)
		decision, err := taskLinkDecision(&lifecycle, current.Kind, attributes, false, at)
		if err != nil {
			return TaskLinkRow{}, err
		}
		if !decision.ShouldWrite {
			return current, errTaskLinkUnchanged
		}
		attributes, err = preserveTodoNodeBindingMetadata(current, attributes)
		if err != nil {
			return TaskLinkRow{}, err
		}
		current.TaskLinkAttributes, current.UpdatedAt = attributes, at
		return applyTaskLinkDecision(current, decision), nil
	})
}

var errTaskLinkUnchanged = errors.New("task link unchanged")

func (s TaskLinkStore) changeLink(ctx context.Context, taskID, id string, includeRejected bool, change func(TaskLinkRow) (TaskLinkRow, error)) (TaskLinkRow, error) {
	var saved TaskLinkRow
	err := s.withWriteTx(ctx, func(exec dbExec) error {
		if err := lockTaskLinkTask(ctx, exec, taskID); err != nil {
			return err
		}
		current, err := scanTaskLink(exec.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links
            WHERE task_id = $1 AND id = $2 AND ($3 OR state <> 'rejected') FOR UPDATE`, taskID, id, includeRejected))
		if err != nil {
			return err
		}
		changed, err := change(current)
		if errors.Is(err, errTaskLinkUnchanged) {
			saved = current
			return nil
		}
		if err != nil {
			return err
		}
		saved, err = saveTaskLinkTx(ctx, exec, changed, false)
		return err
	})
	return saved, err
}

// ConfirmLink is an explicit owner action that confirms a suggestion or revives a rejected link.
func (s TaskLinkStore) ConfirmLink(ctx context.Context, taskID, id string, at time.Time) (TaskLinkRow, error) {
	return s.changeLink(ctx, taskID, id, true, func(current TaskLinkRow) (TaskLinkRow, error) {
		policy, err := taskLinkPolicy()
		if err != nil {
			return TaskLinkRow{}, err
		}
		decision, err := policy.Confirm(taskLinkLifecycle(current), at)
		if err != nil {
			return TaskLinkRow{}, err
		}
		if current.Kind == sessionTreeTodoLinkKind {
			var meta map[string]json.RawMessage
			if err := json.Unmarshal(current.MetaJSON, &meta); err != nil {
				return TaskLinkRow{}, err
			}
			delete(meta, "released_at")
			delete(meta, "dismissed_at")
			current.MetaJSON, err = json.Marshal(meta)
			if err != nil {
				return TaskLinkRow{}, err
			}
		}
		current.UpdatedAt = at
		return applyTaskLinkDecision(current, decision), nil
	})
}

func (s TaskLinkStore) rejectLink(ctx context.Context, taskID, id string, at time.Time, includeRejected bool) (TaskLinkRow, error) {
	return s.changeLink(ctx, taskID, id, includeRejected, func(current TaskLinkRow) (TaskLinkRow, error) {
		policy, err := taskLinkPolicy()
		if err != nil {
			return TaskLinkRow{}, err
		}
		decision, err := policy.Reject(taskLinkLifecycle(current), at)
		if err != nil {
			return TaskLinkRow{}, err
		}
		if !decision.ShouldWrite {
			return current, errTaskLinkUnchanged
		}
		current.UpdatedAt = at
		return applyTaskLinkDecision(current, decision), nil
	})
}

// RejectLink records an owner rejection. Repeated rejection preserves the original tombstone timestamp.
func (s TaskLinkStore) RejectLink(ctx context.Context, taskID, id string, at time.Time) (TaskLinkRow, error) {
	return s.rejectLink(ctx, taskID, id, at, true)
}

// DeleteLink hides a link by recording a durable tombstone. Missing and already-rejected links return pgx.ErrNoRows.
func (s TaskLinkStore) DeleteLink(ctx context.Context, taskID, id string) error {
	_, err := s.rejectLink(ctx, taskID, id, time.Now().UTC(), false)
	return err
}

// ListForTask reads a task's links by ID order. A nil role includes every role.
func (s TaskLinkStore) ListForTask(ctx context.Context, taskID string, role *TaskLinkRole) ([]TaskLinkRow, error) {
	return s.listTaskLinks(ctx, role, `task_id = $2`, taskID)
}

// ListForExternalRef reads links to the exact kind and external reference by ID order. A nil role includes every role.
func (s TaskLinkStore) ListForExternalRef(ctx context.Context, kind, externalRef string, role *TaskLinkRole) ([]TaskLinkRow, error) {
	return s.listTaskLinks(ctx, role, `kind = $2 AND external_ref = $3`, kind, externalRef)
}

func (s TaskLinkStore) listTaskLinks(ctx context.Context, role *TaskLinkRole, predicate string, keys ...any) ([]TaskLinkRow, error) {
	var roleName *string
	if role != nil {
		if err := role.validate(); err != nil {
			return nil, err
		}
		roleName = &role.name
	}
	rows, err := s.queries.Query(ctx, `SELECT `+taskLinkColumns+` FROM task_links
		WHERE `+predicate+` AND state <> 'rejected' AND ($1::text IS NULL OR role = $1) ORDER BY id`, append([]any{roleName}, keys...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
}

func scanTaskLink(row pgx.Row) (TaskLinkRow, error) {
	var link TaskLinkRow
	err := row.Scan(&link.ID, &link.TaskID, &link.Kind, &link.ExternalRef, &link.SourceExtension,
		&link.Role.name, &link.DeliveryState, &link.Label, &link.URL, &link.MetaJSON, &link.CreatedAt, &link.UpdatedAt,
		&link.State, &link.SourceKind, &link.Confidence, &link.RejectedAt)
	return link, err
}
