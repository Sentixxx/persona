package db

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

// TodoAgentProjection is the consistent input to the manager's agent read model.
type TodoAgentProjection struct {
	Links []TaskLinkRow
	Nodes []proto.SessionTreeNode
}

// TodoNodeExecution is the guard-bearing portion of a governed binding. Display
// corruption is independent; undecodable execution records are quarantined.
type TodoNodeExecution struct {
	TaskID, NodeRef, MachineID, SessionID string
	LinkedAt                              time.Time
	ReleasedAt, DismissedAt               *time.Time
	Valid, Active, Quarantined            bool
}

// TodoAgentProjectionResult reports the projected membership and degraded records.
type TodoAgentProjectionResult struct {
	Agents           []TodoAgentRow
	MalformedLinks   int
	QuarantinedTasks []string
}

var todoAgentMalformedLinks atomic.Uint64
var todoAgentProjectionLinksRead atomic.Uint64

// TodoAgentProjectionLinksRead counts full projection records materialized.
func TodoAgentProjectionLinksRead() uint64 { return todoAgentProjectionLinksRead.Load() }

// TodoAgentProjectionMalformedLinks counts records with degraded display or
// quarantined execution metadata, without failing the task list.
func TodoAgentProjectionMalformedLinks() uint64 { return todoAgentMalformedLinks.Load() }

// ListAllTodoAgents reads the governed agent projection, including retained history.
// Every cache, report and tool using this port sees the same membership rules.
func (d *DB) ListAllTodoAgents(ctx context.Context) ([]TodoAgentRow, error) {
	var agents []TodoAgentRow
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		agents, err = projectedTodoAgentsTx(ctx, tx, nil)
		return err
	})
	return agents, err
}

const todoAgentProjectionLinksQuery = `SELECT ` + taskLinkColumns + ` FROM task_links l
 WHERE kind='session_tree_node'`

const todoAgentProjectionOrder = ` ORDER BY task_id,created_at,external_ref,id`

// The composite primary key bounds node metadata reads to the selected links.
const todoAgentProjectionNodesQuery = `SELECT machine_id,session_id,title,workspace_path,workspace_base_cwd,workspace_engine,resume_handle,runtime_machine
 FROM session_tree_nodes JOIN (
  SELECT DISTINCT split_part(ref,'/',1) AS machine_id,substr(ref,strpos(ref,'/')+1) AS session_id
  FROM unnest($1::text[]) AS refs(ref)
 ) selected USING (machine_id,session_id)`

const todoAgentExecutionJSON = `CASE WHEN jsonb_typeof(meta_json)='object'
 THEN meta_json-ARRAY['agent_snapshot','agent_history','agent_projection_prior_annotations'] ELSE meta_json END`

// Runtime identity defaults to the durable key when the writer metadata omits it.
const todoAgentMachineSQL = `COALESCE(NULLIF(l.meta_json->>'agent_machine_id',''),split_part(l.external_ref,'/',1))`
const todoAgentSessionSQL = `COALESCE(NULLIF(l.meta_json->>'agent_session_id',''),substr(l.external_ref,strpos(l.external_ref,'/')+1))`

// A pair can also appear as a retired runtime identity. The projection still
// decides visibility, validation, deduplication and lifecycle.
const todoAgentIdentityMatchSQL = `((` + todoAgentMachineSQL + `,` + todoAgentSessionSQL + `)=(k.machine,k.session)
 OR l.meta_json->'agent_history' @> jsonb_build_array(jsonb_build_object('machine_id',k.machine,'session_id',k.session)))`

// Visible history includes ordinary releases and tombstones as well as retired
// aliases. Workspace removals retain a governed record while hiding its row.
const todoAgentHistorySQL = `jsonb_array_elements(CASE WHEN jsonb_typeof(l.meta_json->'agent_history')='array'
 THEN l.meta_json->'agent_history' ELSE '[]'::jsonb END)`

const todoAgentHasProjectionSQL = `(l.role='delivery' OR (jsonb_typeof(l.meta_json->'agent_snapshot')='object'
 AND (l.meta_json#>>'{agent_snapshot,projection_removed}'='true'
   OR (l.meta_json#>>'{agent_snapshot,machine_id}'<>'' AND l.meta_json#>>'{agent_snapshot,session_id}'<>''))))`

const todoAgentVisibleSQL = todoAgentHasProjectionSQL + `
 AND (l.meta_json#>>'{agent_snapshot,projection_removed}' IS DISTINCT FROM 'true'
   OR (l.role='delivery' AND l.state='confirmed' AND NULLIF(l.meta_json->>'released_at','') IS NULL
       AND NULLIF(l.meta_json->>'dismissed_at','') IS NULL))`

const todoAgentVisibleHistorySQL = todoAgentHasProjectionSQL + ` AND a->>'projection_removed' IS DISTINCT FROM 'true'
 AND a->>'machine_id' <> '' AND a->>'session_id' <> ''
 AND (a->>'machine_id',a->>'session_id')<>(` + todoAgentMachineSQL + `,` + todoAgentSessionSQL + `)`

// SQL consumers use the projection's rows for ranking and joining with their
// own data. Marshal an empty recordset as an array as well.
func todoAgentRecordset(rows []TodoAgentRow) ([]byte, error) {
	if rows == nil {
		rows = []TodoAgentRow{}
	}
	return json.Marshal(rows)
}

func projectedTodoAgentsTx(ctx context.Context, tx pgx.Tx, ids []string) ([]TodoAgentRow, error) {
	if ids == nil {
		return projectTodoAgentLinksTx(ctx, tx, "")
	}
	return projectTodoAgentLinksTx(ctx, tx, ` AND task_id=ANY($1::text[])`, ids)
}

func projectedTodoAgentsForSessionsTx(ctx context.Context, tx pgx.Tx, machines, sessions []string) ([]TodoAgentRow, error) {
	if len(machines) == 0 {
		return nil, nil
	}
	return projectTodoAgentLinksTx(ctx, tx, ` AND EXISTS (
  SELECT 1 FROM unnest($1::text[],$2::text[]) AS k(machine,session) WHERE `+todoAgentIdentityMatchSQL+`)`, machines, sessions)
}

func projectTodoAgentLinksTx(ctx context.Context, tx pgx.Tx, filter string, args ...any) ([]TodoAgentRow, error) {
	writer := todoNodeBindingWriter.Load()
	if writer == nil {
		return nil, errors.New("todo node binding projection is not installed")
	}
	rows, err := tx.Query(ctx, todoAgentProjectionLinksQuery+filter+todoAgentProjectionOrder, args...)
	if err != nil {
		return nil, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
	if err != nil {
		return nil, err
	}
	refs := make([]string, 0, len(links))
	for _, link := range links {
		refs = append(refs, link.ExternalRef)
	}
	input := TodoAgentProjection{Links: links}
	if len(refs) > 0 {
		rows, err = tx.Query(ctx, todoAgentProjectionNodesQuery, refs)
		if err != nil {
			return nil, err
		}
		input.Nodes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (proto.SessionTreeNode, error) {
			var n proto.SessionTreeNode
			err := row.Scan(&n.MachineID, &n.SessionID, &n.Title, &n.Workspace.Path, &n.Workspace.BaseCWD, &n.Workspace.EngineKind, &n.ResumeHandle, &n.RuntimeMachine)
			return n, err
		})
		if err != nil {
			return nil, err
		}
	}
	todoAgentProjectionLinksRead.Add(uint64(len(links)))
	result := (*writer).ProjectTodoAgents(input)
	if result.MalformedLinks > 0 {
		count := todoAgentMalformedLinks.Add(uint64(result.MalformedLinks))
		if count == uint64(result.MalformedLinks) || count&(count-1) == 0 {
			log.Printf("todos: degraded %d malformed governed agent records (cumulative=%d, quarantined_tasks=%d)", result.MalformedLinks, count, len(result.QuarantinedTasks))
		}
	}
	return result.Agents, nil
}

// TodoMemberships reads complete memberships for the named tasks, or all tasks
// when none are named. A single repeatable-read snapshot feeds both cache indexes.
func (s TaskLinkStore) TodoMemberships(ctx context.Context, ids ...string) (map[string][]TodoAgentRow, error) {
	var out map[string][]TodoAgentRow
	read := func(tx pgx.Tx) error {
		rows, err := projectedTodoAgentsTx(ctx, tx, ids)
		if err != nil {
			return err
		}
		out = make(map[string][]TodoAgentRow, len(ids))
		for _, id := range ids {
			out[id] = []TodoAgentRow{}
		}
		for _, a := range rows {
			out[a.TodoID] = append(out[a.TodoID], a)
		}
		return nil
	}
	var err error
	if s.pool != nil {
		err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
	} else if tx, ok := s.queries.(pgx.Tx); ok {
		err = read(tx)
	} else {
		err = errors.New("todo membership snapshot requires a transaction")
	}
	return out, err
}
