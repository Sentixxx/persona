package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Team mode's tables (migrations/manager/20261216091915_team_mode.sql, docs/assistant/team-mode.md). The front's
// messages are conversation_items rows like every durable conversation; these rows hold its turn state, its routes
// to execution conversations and the ledger of the directives it emitted.

// ErrTeamTurnBusy is BeginTeamTurn's answer while another turn of the conversation is running.
var ErrTeamTurnBusy = errors.New("team conversation: a turn is already running")

// TeamConversation is one front conversation.
type TeamConversation struct {
	ID, MachineID, Role, Title, APIPool string
	Summary                             string
	SummaryThroughSeq                   int
	Policy                              json.RawMessage
	TurnSeq                             int
	TurnState, TurnTrigger              string
	AutoHops                            int
	CreatedAt, UpdatedAt                time.Time
	ArchivedAt                          *time.Time
}

// TeamRoute binds a front to one execution conversation, symbolically (the main conversation, a project's leader)
// or pinned to one session.
type TeamRoute struct {
	ID, Conversation, RouteKey, Kind string
	ExecMachine, ExecSession         string
	ProjectID, TodoID                string
	Harness                          json.RawMessage
	State                            string
	LastDigestMachine                string
	LastDigestSession                string
	LastDigestSeq                    int
	CreatedAt, LastUsedAt            time.Time
}

// TeamDirective is one directive of one front turn: the ledger that makes dispatch idempotent across restarts.
type TeamDirective struct {
	Conversation                     string
	TurnSeq                          int
	DirectiveID, Op                  string
	Payload, Decision                json.RawMessage
	RouteID, OnceID                  string
	ResolvedMachine, ResolvedSession string
	State, Error                     string
	CreatedAt, UpdatedAt             time.Time
	DispatchedAt                     *time.Time
}

const teamConversationColumns = `id,machine_id,role,title,api_pool,summary,summary_through_seq,policy,turn_seq,turn_state,
	turn_trigger,auto_hops,created_at,updated_at,archived_at`

func scanTeamConversation(row pgx.Row) (*TeamConversation, error) {
	var c TeamConversation
	err := row.Scan(&c.ID, &c.MachineID, &c.Role, &c.Title, &c.APIPool, &c.Summary, &c.SummaryThroughSeq, &c.Policy,
		&c.TurnSeq, &c.TurnState, &c.TurnTrigger, &c.AutoHops, &c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// TeamConversation is conversation id, nil when there is none.
func (d *DB) TeamConversation(ctx context.Context, id string) (*TeamConversation, error) {
	return scanTeamConversation(d.pool.QueryRow(ctx, `SELECT `+teamConversationColumns+` FROM team_conversations WHERE id=$1`, id))
}

// MainTeamConversation is the live main front, nil when there is none.
func (d *DB) MainTeamConversation(ctx context.Context) (*TeamConversation, error) {
	return scanTeamConversation(d.pool.QueryRow(ctx, `SELECT `+teamConversationColumns+` FROM team_conversations
		WHERE role='main_front' AND archived_at IS NULL`))
}

// EnsureMainTeamConversation returns the live main front, creating c when there is none. A concurrent creation
// answers the winner's row.
func (d *DB) EnsureMainTeamConversation(ctx context.Context, c TeamConversation) (*TeamConversation, error) {
	if c.ID == "" || c.MachineID == "" {
		return nil, errors.New("team conversation: id and machine are required")
	}
	policy := c.Policy
	if len(policy) == 0 {
		policy = json.RawMessage(`{}`)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO team_conversations(id,machine_id,role,title,api_pool,policy)
		VALUES($1,$2,'main_front',$3,$4,$5) ON CONFLICT DO NOTHING`, c.ID, c.MachineID, c.Title, c.APIPool, policy); err != nil {
		return nil, err
	}
	return d.MainTeamConversation(ctx)
}

// BeginTeamTurn marks conversation id's next turn running and returns its sequence number. A turn already running
// answers ErrTeamTurnBusy. autoHop counts turns the owner did not start (digest wake-ups); a turn the owner started
// resets the count.
func (d *DB) BeginTeamTurn(ctx context.Context, id, trigger string, autoHop bool) (int, error) {
	var seq int
	err := d.pool.QueryRow(ctx, `UPDATE team_conversations SET turn_seq=turn_seq+1,turn_state='running',turn_trigger=$2,
		auto_hops=CASE WHEN $3 THEN auto_hops+1 ELSE 0 END,updated_at=now()
		WHERE id=$1 AND turn_state='idle' RETURNING turn_seq`, id, trigger, autoHop).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrTeamTurnBusy
	}
	return seq, err
}

// EndTeamTurn marks turn seq of conversation id idle; a turn that is not the running one is left alone.
func (d *DB) EndTeamTurn(ctx context.Context, id string, seq int) error {
	_, err := d.pool.Exec(ctx, `UPDATE team_conversations SET turn_state='idle',updated_at=now()
		WHERE id=$1 AND turn_seq=$2 AND turn_state='running'`, id, seq)
	return err
}

// InterruptedTeamTurns ends every running turn but those of the conversations in running (this process's own): a
// manager restart cut them off. It answers the conversations and turns it ended.
func (d *DB) InterruptedTeamTurns(ctx context.Context, running []string) (map[string]int, error) {
	if running == nil {
		running = []string{}
	}
	rows, err := d.pool.Query(ctx, `UPDATE team_conversations SET turn_state='idle',updated_at=now()
		WHERE turn_state='running' AND NOT (id = ANY($1)) RETURNING id,turn_seq`, running)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var seq int
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		out[id] = seq
	}
	return out, rows.Err()
}

// PutTeamSummary stores conversation id's rolling summary through item seq; an older summary never replaces a newer one.
func (d *DB) PutTeamSummary(ctx context.Context, id, summary string, through int) error {
	_, err := d.pool.Exec(ctx, `UPDATE team_conversations SET summary=$2,summary_through_seq=$3,updated_at=now()
		WHERE id=$1 AND summary_through_seq<=$3`, id, summary, through)
	return err
}

const teamRouteColumns = `id,conversation,route_key,kind,exec_machine,exec_session,project_id,todo_id,harness,state,
	last_digest_machine,last_digest_session,last_digest_seq,created_at,last_used_at`

func scanTeamRoute(row pgx.Row) (TeamRoute, error) {
	var r TeamRoute
	err := row.Scan(&r.ID, &r.Conversation, &r.RouteKey, &r.Kind, &r.ExecMachine, &r.ExecSession, &r.ProjectID, &r.TodoID,
		&r.Harness, &r.State, &r.LastDigestMachine, &r.LastDigestSession, &r.LastDigestSeq, &r.CreatedAt, &r.LastUsedAt)
	return r, err
}

// TeamRoutes are conversation's routes that are not closed, oldest first.
func (d *DB) TeamRoutes(ctx context.Context, conversation string) ([]TeamRoute, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+teamRouteColumns+` FROM team_routes WHERE conversation=$1 AND state<>'closed'
		ORDER BY created_at,id`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamRoute
	for rows.Next() {
		r, err := scanTeamRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EnsureTeamRoute returns the open route of r.Conversation keyed r.RouteKey, creating r when there is none.
func (d *DB) EnsureTeamRoute(ctx context.Context, r TeamRoute) (TeamRoute, error) {
	if r.ID == "" || r.Conversation == "" || r.RouteKey == "" || r.Kind == "" {
		return TeamRoute{}, errors.New("team route: id, conversation, key and kind are required")
	}
	harness := r.Harness
	if len(harness) == 0 {
		harness = json.RawMessage(`{}`)
	}
	state := r.State
	if state == "" {
		state = "idle"
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO team_routes(id,conversation,route_key,kind,exec_machine,exec_session,project_id,todo_id,harness,state)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, r.ID, r.Conversation, r.RouteKey, r.Kind, r.ExecMachine,
		r.ExecSession, r.ProjectID, r.TodoID, harness, state); err != nil {
		return TeamRoute{}, err
	}
	return scanTeamRoute(d.pool.QueryRow(ctx, `SELECT `+teamRouteColumns+` FROM team_routes
		WHERE conversation=$1 AND route_key=$2 AND state<>'closed'`, r.Conversation, r.RouteKey))
}

// CloseTeamRoute closes route id: its key is free for another route, and nothing is dispatched through it again.
func (d *DB) CloseTeamRoute(ctx context.Context, id string) error {
	_, err := d.pool.Exec(ctx, `UPDATE team_routes SET state='closed',last_used_at=now() WHERE id=$1`, id)
	return err
}

// MarkTeamRouteDigested records that route id digested execution item seq of machine/session. It answers false when
// that reply (or a later one of the same session) was digested already, so a settle that fires twice digests once.
func (d *DB) MarkTeamRouteDigested(ctx context.Context, id, machine, session string, seq int) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE team_routes SET last_digest_machine=$2,last_digest_session=$3,last_digest_seq=$4,last_used_at=now()
		WHERE id=$1 AND NOT (last_digest_machine=$2 AND last_digest_session=$3 AND last_digest_seq>=$4)`, id, machine, session, seq)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

const teamDirectiveColumns = `conversation,turn_seq,directive_id,op,payload,decision,route_id,once_id,resolved_machine,
	resolved_session,state,error,created_at,updated_at,dispatched_at`

func scanTeamDirective(row pgx.Row) (TeamDirective, error) {
	var t TeamDirective
	err := row.Scan(&t.Conversation, &t.TurnSeq, &t.DirectiveID, &t.Op, &t.Payload, &t.Decision, &t.RouteID, &t.OnceID,
		&t.ResolvedMachine, &t.ResolvedSession, &t.State, &t.Error, &t.CreatedAt, &t.UpdatedAt, &t.DispatchedAt)
	return t, err
}

// ProposeTeamDirective records t as proposed. Recording the same directive again (same conversation, turn and id)
// answers the row already kept and false.
func (d *DB) ProposeTeamDirective(ctx context.Context, t TeamDirective) (TeamDirective, bool, error) {
	if t.Conversation == "" || t.DirectiveID == "" || t.OnceID == "" || t.Op == "" {
		return TeamDirective{}, false, errors.New("team directive: conversation, id, once id and op are required")
	}
	decision := t.Decision
	if len(decision) == 0 {
		decision = json.RawMessage(`{}`)
	}
	tag, err := d.pool.Exec(ctx, `INSERT INTO team_directives(conversation,turn_seq,directive_id,op,payload,decision,once_id,state)
		VALUES($1,$2,$3,$4,$5,$6,$7,'proposed') ON CONFLICT DO NOTHING`, t.Conversation, t.TurnSeq, t.DirectiveID, t.Op, t.Payload,
		decision, t.OnceID)
	if err != nil {
		return TeamDirective{}, false, err
	}
	kept, err := scanTeamDirective(d.pool.QueryRow(ctx, `SELECT `+teamDirectiveColumns+` FROM team_directives
		WHERE conversation=$1 AND turn_seq=$2 AND directive_id=$3`, t.Conversation, t.TurnSeq, t.DirectiveID))
	return kept, tag.RowsAffected() == 1, err
}

// TeamDirectiveUpdate is a state change of one directive; empty strings and a nil decision leave their column.
type TeamDirectiveUpdate struct {
	From                             []string // the states it may move from; the move fails otherwise
	To                               string
	Decision                         json.RawMessage
	RouteID                          string
	ResolvedMachine, ResolvedSession string
	Error                            string
	Dispatched                       bool // stamp dispatched_at
}

// ErrTeamDirectiveState is MoveTeamDirective's answer when the directive is not in one of the states it may move from.
var ErrTeamDirectiveState = errors.New("team directive: not in an expected state")

// MoveTeamDirective changes the state of the directive with once id onceID.
func (d *DB) MoveTeamDirective(ctx context.Context, onceID string, u TeamDirectiveUpdate) error {
	if u.To == "" || len(u.From) == 0 {
		return errors.New("team directive: a move needs its states")
	}
	tag, err := d.pool.Exec(ctx, `UPDATE team_directives SET state=$2,
		decision=COALESCE($3::jsonb,decision),
		route_id=CASE WHEN $4='' THEN route_id ELSE $4 END,
		resolved_machine=CASE WHEN $5='' THEN resolved_machine ELSE $5 END,
		resolved_session=CASE WHEN $6='' THEN resolved_session ELSE $6 END,
		error=CASE WHEN $7='' THEN error ELSE $7 END,
		dispatched_at=CASE WHEN $8 THEN now() ELSE dispatched_at END,
		updated_at=now()
		WHERE once_id=$1 AND state=ANY($9)`, onceID, u.To, nullableJSON(u.Decision), u.RouteID, u.ResolvedMachine,
		u.ResolvedSession, u.Error, u.Dispatched, u.From)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTeamDirectiveState
	}
	return nil
}

func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

// SettleTeamDirectives settles conversation's dispatched delegations to execution conversation session: its turn
// reported back.
func (d *DB) SettleTeamDirectives(ctx context.Context, conversation, session string) error {
	_, err := d.pool.Exec(ctx, `UPDATE team_directives SET state='settled',updated_at=now()
		WHERE conversation=$1 AND resolved_session=$2 AND op='delegate' AND state='dispatched'`, conversation, session)
	return err
}

// OpenTeamDirectives are the directives a restart must look at again (proposed, awaiting approval, dispatching),
// oldest first.
func (d *DB) OpenTeamDirectives(ctx context.Context) ([]TeamDirective, error) {
	return d.teamDirectives(ctx, `WHERE state IN ('proposed','awaiting_approval','dispatching') ORDER BY created_at,turn_seq,directive_id`)
}

// TeamDirectivesOf are conversation's most recent directives, newest first, at most limit.
func (d *DB) TeamDirectivesOf(ctx context.Context, conversation string, limit int) ([]TeamDirective, error) {
	return d.teamDirectives(ctx, `WHERE conversation=$1 ORDER BY turn_seq DESC,created_at DESC LIMIT $2`, conversation, limit)
}

func (d *DB) teamDirectives(ctx context.Context, where string, args ...any) ([]TeamDirective, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+teamDirectiveColumns+` FROM team_directives `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamDirective
	for rows.Next() {
		t, err := scanTeamDirective(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
