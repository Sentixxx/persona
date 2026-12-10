package db

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrTodoProposalChanged = errors.New("close proposal changed or belongs to an earlier task round; read the current task and proposal")

// TodoProposalInput is one consistent snapshot of the task, contract and facts.
type TodoProposalInput struct {
	Todo         TodoRow
	Run          TodoRun
	Criteria     []TodoCriterion
	Observations []CriterionObservation
}
type TodoProposalProof struct {
	Fingerprint, ContentVersion string
	EvidenceAt, Watermark       time.Time
	Ready                       bool
}

// TodoProposalRow retains dismissed/accepted fingerprints permanently, including
// across reopen. Version is the action CAS; ClosedAt is the exact undo receipt.
type TodoProposalRow struct {
	ID             string     `json:"id"`
	TodoID         string     `json:"todo_id"`
	Fingerprint    string     `json:"fingerprint"`
	ContentVersion string     `json:"content_version"`
	Version        int64      `json:"version"`
	Status         string     `json:"status"`
	ReopenedAt     *time.Time `json:"reopened_at"`
	EvidenceAt     time.Time  `json:"evidence_at"`
	Watermark      time.Time  `json:"watermark"`
	MachineID      string     `json:"machine_id"`
	Recipient      string     `json:"recipient"`
	Language       string     `json:"-"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	Title          string     `json:"-"`
}

// TodoProposalAction must echo the stored version and a resolution watermark.
type TodoProposalAction struct {
	ID         string          `json:"id"`
	Version    int64           `json:"version"`
	ResolvedAt time.Time       `json:"resolved_at"`
	Review     json.RawMessage `json:"review,omitempty"`
}

// TodoProposalPolicy is installed by the manager; DB owns all serialization.
type TodoProposalPolicy interface {
	Project(TodoProposalInput) (TodoProposalProof, error)
	Card(TodoProposalRow) (AssistantViewRow, FeedRow, error)
}

var todoProposalPolicy atomic.Pointer[TodoProposalPolicy]

func RegisterTodoProposalPolicy(p TodoProposalPolicy) { todoProposalPolicy.Store(&p) }
func proposalPolicy() (TodoProposalPolicy, error) {
	p := todoProposalPolicy.Load()
	if p == nil {
		return nil, errors.New("close proposal policy is not installed")
	}
	return *p, nil
}

type proposalContext struct {
	action TodoProposalAction
	undo   bool
}
type proposalContextKey struct{}

// WithTodoProposal fences the normal review transaction; it grants no authority.
func WithTodoProposal(ctx context.Context, a TodoProposalAction, undo bool) context.Context {
	return context.WithValue(ctx, proposalContextKey{}, proposalContext{a, undo})
}

const proposalColumns = `p.id,p.todo_id,p.fingerprint,p.content_version,p.version,p.status,p.reopened_at,p.evidence_at,p.watermark,p.machine_id,p.recipient,p.language,p.created_at,p.updated_at,p.closed_at,t.title`

func scanProposal(row pgx.Row) (TodoProposalRow, error) {
	var p TodoProposalRow
	err := row.Scan(&p.ID, &p.TodoID, &p.Fingerprint, &p.ContentVersion, &p.Version, &p.Status, &p.ReopenedAt, &p.EvidenceAt, &p.Watermark, &p.MachineID, &p.Recipient, &p.Language, &p.CreatedAt, &p.UpdatedAt, &p.ClosedAt, &p.Title)
	return p, err
}
func (d *DB) TodoProposal(ctx context.Context, task, id string) (TodoProposalRow, error) {
	return scanProposal(d.pool.QueryRow(ctx, `SELECT `+proposalColumns+` FROM todo_proposals p JOIN todos t ON t.id=p.todo_id WHERE p.todo_id=$1 AND p.id=$2`, task, id))
}

// TodoProposalForCard retains the same conversation scope as AssistantView.
func (d *DB) TodoProposalForCard(ctx context.Context, conversation, id string) (TodoProposalRow, error) {
	return scanProposal(d.pool.QueryRow(ctx, `SELECT `+proposalColumns+` FROM todo_proposals p JOIN todos t ON t.id=p.todo_id WHERE p.recipient=$1 AND p.id=$2`, conversation, id))
}
func (d *DB) TodoProposals(ctx context.Context, task string) ([]TodoProposalRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+proposalColumns+` FROM todo_proposals p JOIN todos t ON t.id=p.todo_id WHERE p.todo_id=$1 ORDER BY p.created_at,p.id`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoProposalRow{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type proposalQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func proposalInputs(ctx context.Context, q proposalQuerier, ids []string) ([]TodoProposalInput, error) {
	rows, err := q.Query(ctx, `SELECT t.id,t.title,t.notes,t.origin,t.project,t.direction_id,t.reopened_at,t.updated_at,t.reopen_epoch,t.run_epoch,s.done_when,s.criteria
 FROM todos t JOIN todo_supervision s ON s.todo_id=t.id
 WHERE t.done_at IS NULL AND t.start_error='' AND t.kind<>'concern' AND t.origin<>'' AND ($1::text[] IS NULL OR t.id=ANY($1)) ORDER BY t.id`, ids)
	if err != nil {
		return nil, err
	}
	var out []TodoProposalInput
	var taskIDs []string
	for rows.Next() {
		var in TodoProposalInput
		var when, criteria []byte
		if err := rows.Scan(&in.Todo.ID, &in.Todo.Title, &in.Todo.Notes, &in.Todo.Origin, &in.Todo.Project, &in.Todo.DirectionID, &in.Todo.ReopenedAt, &in.Todo.UpdatedAt, &in.Run.ReopenEpoch, &in.Run.RunEpoch, &when, &criteria); err != nil {
			rows.Close()
			return nil, err
		}
		var texts []string
		if err := json.Unmarshal(when, &texts); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(criteria, &in.Criteria); err != nil {
			rows.Close()
			return nil, err
		}
		in.Criteria = AlignTodoCriteria(texts, in.Criteria)
		out = append(out, in)
		taskIDs = append(taskIDs, in.Todo.ID)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	facts, err := criterionObservations(ctx, q, taskIDs)
	if err != nil {
		return nil, err
	}
	byTask := map[string][]CriterionObservation{}
	for _, f := range facts {
		byTask[f.TodoID] = append(byTask[f.TodoID], f)
	}
	for i := range out {
		out[i].Observations = byTask[out[i].Todo.ID]
	}
	return out, nil
}

// TodoProposalInputs reads every source before a sweep writes anything.
func (d *DB) TodoProposalInputs(ctx context.Context, ids ...string) (out []TodoProposalInput, err error) {
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error { var err error; out, err = proposalInputs(ctx, tx, ids); return err })
	return
}

// ProposeTodo atomically revalidates evidence, deduplicates forever and inserts
// an existing generic view card. An unchanged sweep does not update any row.
func (d *DB) ProposeTodo(ctx context.Context, p TodoProposalRow) (fresh bool, feed FeedRow, err error) {
	policy, err := proposalPolicy()
	if err != nil {
		return false, feed, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := LockTodoTx(ctx, tx, p.TodoID); err != nil {
			return err
		}
		inputs, err := proposalInputs(ctx, tx, []string{p.TodoID})
		if err != nil {
			return err
		}
		if len(inputs) != 1 {
			return ErrTodoProposalChanged
		}
		proof, err := policy.Project(inputs[0])
		if err != nil {
			return err
		}
		if !proof.Ready || proof.Fingerprint != p.Fingerprint || proof.ContentVersion != p.ContentVersion {
			return ErrTodoProposalChanged
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM todo_proposals WHERE todo_id=$1 AND fingerprint=$2)`, p.TodoID, p.Fingerprint).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		p.EvidenceAt, p.Watermark, p.ReopenedAt, p.Title = proof.EvidenceAt, proof.Watermark, inputs[0].Todo.ReopenedAt, inputs[0].Todo.Title
		p.Status, p.Version = "pending", 1
		p.UpdatedAt = p.CreatedAt
		if p.MachineID == "" || p.Recipient == "" || p.CreatedAt.Before(p.Watermark) {
			return ErrTodoProposalChanged
		}
		_, err = tx.Exec(ctx, `INSERT INTO todo_proposals(id,todo_id,fingerprint,content_version,version,status,reopened_at,evidence_at,watermark,machine_id,recipient,language,created_at,updated_at) VALUES($1,$2,$3,$4,1,'pending',$5,$6,$7,$8,$9,$10,$11,$11)`, p.ID, p.TodoID, p.Fingerprint, p.ContentVersion, p.ReopenedAt, p.EvidenceAt, p.Watermark, p.MachineID, p.Recipient, p.Language, p.CreatedAt)
		if err != nil {
			return err
		}
		view, f, err := policy.Card(p)
		if err != nil {
			return err
		}
		if err := createAssistantViewTx(ctx, tx, view, f); err != nil {
			return err
		}
		fresh, feed = true, f
		return nil
	})
	return
}

func checkProposalAction(p TodoProposalRow, a TodoProposalAction, status string) error {
	if a.ID == "" || p.ID != a.ID || p.Status != status || a.Version != p.Version || a.ResolvedAt.IsZero() || a.ResolvedAt.Before(p.Watermark) || a.ResolvedAt.Before(p.EvidenceAt) {
		return ErrTodoProposalChanged
	}
	return nil
}
func proposalForAction(ctx context.Context, tx pgx.Tx, task string, a TodoProposalAction) (TodoProposalRow, error) {
	return scanProposal(tx.QueryRow(ctx, `SELECT `+proposalColumns+` FROM todo_proposals p JOIN todos t ON t.id=p.todo_id JOIN assistant_views v ON v.id=p.id AND v.conversation=p.recipient AND v.version=p.version WHERE p.todo_id=$1 AND p.id=$2 FOR UPDATE OF p,v`, task, a.ID))
}
func saveProposalStatus(ctx context.Context, tx pgx.Tx, p TodoProposalRow, status string, at time.Time) error {
	policy, err := proposalPolicy()
	if err != nil {
		return err
	}
	p.Status, p.Version, p.UpdatedAt = status, p.Version+1, at
	if status == "accepted" {
		p.ClosedAt = &at
	}
	if _, err := tx.Exec(ctx, `UPDATE todo_proposals SET status=$2,version=$3,updated_at=$4,closed_at=$5 WHERE id=$1`, p.ID, p.Status, p.Version, p.UpdatedAt, p.ClosedAt); err != nil {
		return err
	}
	view, _, err := policy.Card(p)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE assistant_views SET view=$2,version=$3,updated_at=$4 WHERE id=$1`, p.ID, view.View, p.Version, at)
	return err
}
func (d *DB) DismissTodoProposal(ctx context.Context, task string, a TodoProposalAction, at time.Time) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := LockTodoTx(ctx, tx, task); err != nil {
			return err
		}
		p, err := proposalForAction(ctx, tx, task, a)
		if err != nil {
			return err
		}
		if err := checkProposalAction(p, a, "pending"); err != nil {
			return err
		}
		return saveProposalStatus(ctx, tx, p, "dismissed", at)
	})
}
func fenceProposalAcceptance(ctx context.Context, tx pgx.Tx, cur *TodoRow, accepted bool) error {
	marker, ok := ctx.Value(proposalContextKey{}).(proposalContext)
	if !ok {
		return nil
	}
	if marker.undo || !accepted {
		return ErrTodoProposalChanged
	}
	p, err := proposalForAction(ctx, tx, cur.ID, marker.action)
	if err != nil {
		return err
	}
	if err := checkProposalAction(p, marker.action, "pending"); err != nil {
		return err
	}
	policy, err := proposalPolicy()
	if err != nil {
		return err
	}
	inputs, err := proposalInputs(ctx, tx, []string{cur.ID})
	if err != nil {
		return err
	}
	if len(inputs) != 1 {
		return ErrTodoProposalChanged
	}
	proof, err := policy.Project(inputs[0])
	if err != nil {
		return err
	}
	if !proof.Ready || p.Fingerprint != proof.Fingerprint || p.ContentVersion != proof.ContentVersion || !sameMoment(p.ReopenedAt, cur.ReopenedAt) || marker.action.ResolvedAt.Before(cur.UpdatedAt) {
		return ErrTodoProposalChanged
	}
	return nil
}
func finishProposalAcceptance(ctx context.Context, tx pgx.Tx, id string, at time.Time) error {
	marker, ok := ctx.Value(proposalContextKey{}).(proposalContext)
	if !ok {
		return nil
	}
	p, err := proposalForAction(ctx, tx, id, marker.action)
	if err != nil {
		return err
	}
	return saveProposalStatus(ctx, tx, p, "accepted", at)
}
func fenceProposalUndo(ctx context.Context, tx pgx.Tx, cur *TodoRow, e TodoEdit, at time.Time) error {
	marker, ok := ctx.Value(proposalContextKey{}).(proposalContext)
	if !ok {
		return nil
	}
	if !marker.undo {
		return nil
	}
	if e.Done == nil || *e.Done {
		return ErrTodoProposalChanged
	}
	p, err := proposalForAction(ctx, tx, cur.ID, marker.action)
	if err != nil {
		return err
	}
	if err := checkProposalAction(p, marker.action, "accepted"); err != nil {
		return err
	}
	if marker.action.ResolvedAt.Before(cur.UpdatedAt) {
		return ErrTodoProposalChanged
	}
	if p.ClosedAt == nil || !sameMoment(p.ClosedAt, cur.DoneAt) || !sameMoment(p.ReopenedAt, cur.ReopenedAt) {
		return ErrTodoProposalChanged
	}
	var latest bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM todo_proposals WHERE todo_id=$1 AND closed_at>$2)`, cur.ID, p.ClosedAt).Scan(&latest); err != nil {
		return err
	}
	if !latest {
		return ErrTodoProposalChanged
	}
	return saveProposalStatus(ctx, tx, p, "undone", at)
}
