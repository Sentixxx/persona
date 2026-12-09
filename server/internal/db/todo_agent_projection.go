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

// TodoAgentSource is a compatibility row with its canonical durable node reference.
// It is consulted only if that task/node has no governed link.
type TodoAgentSource struct {
	TodoAgentRow
	NodeRef string
}

// TodoAgentProjection is the consistent input to the manager's agent read model.
type TodoAgentProjection struct {
	Links  []TaskLinkRow
	Nodes  []proto.SessionTreeNode
	Legacy []TodoAgentSource
	Owners []TodoNodeExecution
}

// TodoNodeExecution is the guard-bearing portion of a governed binding. Display
// corruption is independent; undecodable execution records are quarantined.
type TodoNodeExecution struct {
	TaskID, NodeRef, MachineID, SessionID string
	LinkedAt                              time.Time
	ReleasedAt, DismissedAt               *time.Time
	Valid, Active, Quarantined            bool
}

// TodoAgentProjectionResult separates unresolved compatibility candidates from
// projected rows so healthy reads never resolve aliases one legacy row at a time.
type TodoAgentProjectionResult struct {
	Agents           []TodoAgentRow
	Unresolved       []TodoAgentSource
	Fallbacks        int
	MalformedLinks   int
	QuarantinedTasks []string
}

var todoAgentFallbacks atomic.Uint64
var todoAgentMalformedLinks atomic.Uint64
var todoAgentAliasResolutions atomic.Uint64
var todoAgentProjectionLinksRead atomic.Uint64

// TodoAgentProjectionLinksRead counts full projection records materialized,
// excluding skinny competing-owner records used by scoped refreshes.
func TodoAgentProjectionLinksRead() uint64 { return todoAgentProjectionLinksRead.Load() }

// TodoAgentProjectionMalformedLinks counts records with degraded display or
// quarantined execution metadata, without failing the task list.
func TodoAgentProjectionMalformedLinks() uint64 { return todoAgentMalformedLinks.Load() }

// TodoAgentProjectionAliasResolutions counts only missing-link candidates whose
// canonical runtime identity needed a database lookup.
func TodoAgentProjectionAliasResolutions() uint64 { return todoAgentAliasResolutions.Load() }

// TodoAgentProjectionFallbacks counts compatibility rows used because a governed
// link was missing. Repeated reads count again; this is a drift signal, not a gauge.
func TodoAgentProjectionFallbacks() uint64 { return todoAgentFallbacks.Load() }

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

const todoAgentProjectionLinksQuery = `SELECT ` + taskLinkColumns + ` FROM task_links
 WHERE kind='session_tree_node' ORDER BY task_id,external_ref,id`

// Resolve node references through the composite primary key, not a concatenated
// expression on every node. EXISTS also avoids duplicating historical nodes.
const todoAgentProjectionNodesQuery = `SELECT machine_id,session_id,title,workspace_path,workspace_base_cwd,workspace_engine,resume_handle,runtime_machine
 FROM session_tree_nodes n WHERE EXISTS (SELECT 1 FROM task_links l
  WHERE l.kind='session_tree_node' AND n.machine_id=split_part(l.external_ref,'/',1)
   AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1))`

const todoAgentProjectionScopedLinksQuery = `SELECT ` + taskLinkColumns + ` FROM task_links
 WHERE kind='session_tree_node' AND task_id=ANY($1::text[]) ORDER BY task_id,external_ref,id`

const todoAgentProjectionScopedNodesQuery = `SELECT machine_id,session_id,title,workspace_path,workspace_base_cwd,workspace_engine,resume_handle,runtime_machine
 FROM session_tree_nodes n WHERE EXISTS (SELECT 1 FROM task_links l
  WHERE l.kind='session_tree_node' AND l.task_id=ANY($1::text[])
   AND n.machine_id=split_part(l.external_ref,'/',1) AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1))`

const todoAgentExecutionJSON = `CASE WHEN jsonb_typeof(meta_json)='object'
 THEN meta_json-ARRAY['agent_snapshot','agent_history','agent_projection_prior_annotations'] ELSE meta_json END`

const todoAgentProjectionOwnersQuery = `SELECT id,task_id,external_ref,created_at,updated_at,` + todoAgentExecutionJSON + ` FROM task_links
 WHERE kind='session_tree_node' AND role='delivery' AND state='confirmed'
 AND external_ref=ANY($1::text[]) AND NOT(task_id=ANY($2::text[]))`

// Keep this identical to the original reader. It had no ORDER BY: its observed
// row sequence breaks agent timestamp ties in the unchanged wire formatter.
const todoAgentProjectionLegacyQuery = `SELECT todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at FROM todo_agents`

func projectedTodoAgentsTx(ctx context.Context, tx pgx.Tx, ids []string) ([]TodoAgentRow, error) {
	writer := todoNodeBindingWriter.Load()
	if writer == nil {
		return nil, errors.New("todo node binding projection is not installed")
	}
	var input TodoAgentProjection
	// Ownership is global even for a scoped cache refresh: another task's binding
	// must prevent this task's legacy-only alias from becoming an execution owner.
	linksQuery, args := todoAgentProjectionLinksQuery, []any{}
	if ids != nil {
		linksQuery = todoAgentProjectionScopedLinksQuery
		args = []any{ids}
	}
	rows, err := tx.Query(ctx, linksQuery, args...)
	if err != nil {
		return nil, err
	}
	input.Links, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
	if err != nil {
		return nil, err
	}
	nodesQuery := todoAgentProjectionNodesQuery
	if ids != nil {
		nodesQuery = todoAgentProjectionScopedNodesQuery
	}
	rows, err = tx.Query(ctx, nodesQuery, args...)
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
	rows, err = tx.Query(ctx, todoAgentProjectionLegacyQuery)
	if err != nil {
		return nil, err
	}
	input.Legacy, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (TodoAgentSource, error) {
		var a TodoAgentSource
		err := row.Scan(&a.TodoID, &a.MachineID, &a.SessionID, &a.LinkedAt, &a.ReleasedAt, &a.Title, &a.Cwd, &a.Agent, &a.StartError, &a.Source, &a.Via, &a.DismissedAt)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	if ids != nil {
		wanted := map[string]bool{}
		for _, id := range ids {
			wanted[id] = true
		}
		scoped := make([]TodoAgentSource, 0)
		for _, a := range input.Legacy {
			if wanted[a.TodoID] {
				scoped = append(scoped, a)
			}
		}
		input.Legacy = scoped
	}
	todoAgentProjectionLinksRead.Add(uint64(len(input.Links)))
	result := (*writer).ProjectTodoAgents(input)
	if len(result.Unresolved) > 0 {
		// Only unknown identities reach the lateral resolver. The healthy case does
		// three batched reads and zero per-row node/alias probes.
		candidates, err := json.Marshal(result.Unresolved)
		if err != nil {
			return nil, err
		}
		rows, err = tx.Query(ctx, `SELECT a.todo_id,a.machine_id,a.session_id,
   COALESCE(n.machine_id,a.machine_id)||'/'||COALESCE(n.session_id,a.session_id)
   FROM jsonb_to_recordset($1::jsonb) AS a(todo_id text,machine_id text,session_id text)
   LEFT JOIN LATERAL (`+todoNodeResolutionQuery+`) n ON true`, candidates)
		if err != nil {
			return nil, err
		}
		type identity struct{ task, machine, session string }
		refs := map[identity]string{}
		for rows.Next() {
			var key identity
			var ref string
			if err := rows.Scan(&key.task, &key.machine, &key.session, &ref); err != nil {
				rows.Close()
				return nil, err
			}
			refs[key] = ref
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for i, a := range input.Legacy {
			input.Legacy[i].NodeRef = refs[identity{a.TodoID, a.MachineID, a.SessionID}]
		}
		todoAgentAliasResolutions.Add(uint64(len(result.Unresolved)))
		result = (*writer).ProjectTodoAgents(input)
	}
	if ids != nil {
		// Resolve only owners of this refresh's node references, across all tasks.
		// Other tasks' display/history JSON is never materialized or projected.
		refs := map[string]bool{}
		for _, l := range input.Links {
			refs[l.ExternalRef] = true
		}
		for _, a := range input.Legacy {
			if a.NodeRef != "" {
				refs[a.NodeRef] = true
			}
		}
		list := make([]string, 0, len(refs))
		for ref := range refs {
			list = append(list, ref)
		}
		if len(list) > 0 {
			owners, err := tx.Query(ctx, todoAgentProjectionOwnersQuery, list, ids)
			if err != nil {
				return nil, err
			}
			for owners.Next() {
				var l TaskLinkRow
				if err := owners.Scan(&l.ID, &l.TaskID, &l.ExternalRef, &l.CreatedAt, &l.UpdatedAt, &l.MetaJSON); err != nil {
					owners.Close()
					return nil, err
				}
				l.Kind, l.State, l.Role = sessionTreeTodoLinkKind, "confirmed", TaskLinkDelivery()
				input.Owners = append(input.Owners, (*writer).DecodeTodoNodeExecution(l))
			}
			owners.Close()
			if err := owners.Err(); err != nil {
				return nil, err
			}
			result = (*writer).ProjectTodoAgents(input)
		}
	}
	if result.Fallbacks > 0 {
		count := todoAgentFallbacks.Add(uint64(result.Fallbacks))
		if count == uint64(result.Fallbacks) || count&(count-1) == 0 {
			log.Printf("todos: governed agent projection used %d missing-link fallback rows (cumulative=%d)", result.Fallbacks, count)
		}
	}
	if result.MalformedLinks > 0 {
		count := todoAgentMalformedLinks.Add(uint64(result.MalformedLinks))
		if count == uint64(result.MalformedLinks) || count&(count-1) == 0 {
			log.Printf("todos: degraded %d malformed governed agent records (cumulative=%d, quarantined_tasks=%d)", result.MalformedLinks, count, len(result.QuarantinedTasks))
		}
	}
	if ids == nil {
		return result.Agents, nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]TodoAgentRow, 0)
	for _, a := range result.Agents {
		if wanted[a.TodoID] {
			out = append(out, a)
		}
	}
	return out, nil
}

// Keep canonical alias resolution identical in the writer and read fallback.
// The lateral form uses a.machine_id/a.session_id; the writer substitutes parameters.
const todoNodeResolutionQuery = `SELECT machine_id,session_id FROM (
 SELECT machine_id,session_id,0 AS priority,(machine_id=a.machine_id AND session_id=a.session_id) AS exact,
  (successor_ref='') AS current,updated_at,'' AS id FROM session_tree_nodes
 WHERE (machine_id=a.machine_id AND session_id=a.session_id) OR
  (resume_handle=a.session_id AND (machine_id=a.machine_id OR runtime_machine=a.machine_id))
 UNION ALL
 SELECT n.machine_id,n.session_id,1,false,(l.state='confirmed' AND NULLIF(l.meta_json->>'released_at','') IS NULL),l.updated_at,l.id
 FROM task_links l JOIN session_tree_nodes n ON n.machine_id=split_part(l.external_ref,'/',1) AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1)
 WHERE l.kind='session_tree_node' AND l.meta_json->>'agent_machine_id'=a.machine_id AND l.meta_json->>'agent_session_id'=a.session_id
 ) candidates ORDER BY priority,exact DESC,current DESC,updated_at DESC,id LIMIT 1`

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
