package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// TodoNodeBindingWriter is installed by the assistant. All execution binding writes
// call it inside their existing transaction; database code owns no binding policy.
type TodoNodeBindingWriter interface {
	SyncTodoNodeBinding(context.Context, TodoNodeBindingStore, sessiontree.NodeKey, TodoAgentRow, bool) error
	ProjectTodoAgents(TodoAgentProjection) TodoAgentProjectionResult
	DecodeTodoNodeExecution(TaskLinkRow) TodoNodeExecution
}

var todoNodeBindingOnce sync.Once
var todoNodeBindingWriter atomic.Pointer[TodoNodeBindingWriter]

// RegisterTodoNodeBindingWriter installs the assistant's transaction-aware writer.
func RegisterTodoNodeBindingWriter(writer TodoNodeBindingWriter) {
	if writer == nil {
		panic("nil todo node binding writer")
	}
	todoNodeBindingOnce.Do(func() { todoNodeBindingWriter.Store(&writer) })
}

// TodoNodeBindingStore supplies persistence to the assistant binding component.
type TodoNodeBindingStore struct {
	tx pgx.Tx
}

// BindingTime supplies the application writer's clock.
func (s TodoNodeBindingStore) BindingTime() time.Time { return time.Now().UTC() }

// NewLinkID allocates a storage identity for a new binding.
func (s TodoNodeBindingStore) NewLinkID() string { return "link_" + randomHex16() }

// Lookup includes tombstones so registration can never revive an owner rejection.
func (s TodoNodeBindingStore) Lookup(ctx context.Context, todoID, kind, ref string) (TaskLinkRow, error) {
	return TaskLinksTx(s.tx).Lookup(ctx, todoID, kind, ref)
}

func findTodoNodeKeyTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey) (sessiontree.NodeKey, error) {
	var resolved sessiontree.NodeKey
	err := tx.QueryRow(ctx, todoNodeResolutionQuery, key.MachineID, key.SessionID).Scan(&resolved.MachineID, &resolved.SessionID)
	if err != nil {
		return key, err
	}
	return resolved, nil
}

// ResolveNode uses a persistent node key even when a caller supplies a live resume
// handle. An unregistered session gains an observed root in the binding transaction.
func (s TodoNodeBindingStore) ResolveNode(ctx context.Context, key sessiontree.NodeKey, source TodoAgentRow) (sessiontree.NodeKey, error) {
	resolved, err := findTodoNodeKeyTx(ctx, s.tx, key)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return key, err
	}
	row := proto.Session{MachineID: key.MachineID, SessionID: key.SessionID, Title: source.Title, Cwd: source.Cwd}
	var parentKey sessiontree.NodeKey
	err = s.tx.QueryRow(ctx, projectTreeRootQuery).Scan(&parentKey.MachineID, &parentKey.SessionID)
	var node proto.SessionTreeNode
	if err == nil {
		parent, readErr := sessionTreeNodeTx(ctx, s.tx, parentKey)
		if readErr != nil {
			return key, readErr
		}
		node, err = sessiontree.PlanObservedSession(parent, row, source.LinkedAt)
	} else if errors.Is(err, pgx.ErrNoRows) {
		node, err = sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
			MachineID: key.MachineID, SessionID: key.SessionID, Title: source.Title,
			Workspace: proto.SessionWorkspaceBinding{BaseCWD: source.Cwd},
		}, source.LinkedAt)
		node.Observed = true
	}
	if err != nil {
		return key, err
	}
	// Observed registration grants no launch capabilities by itself. Match the
	// persisted defaults when publishing the node to the graph.
	node.Policy.AllowWrite, node.Policy.AllowOutbound = false, false
	_, err = insertObservedSession(ctx, s.tx, node)
	return key, err
}

// SaveBinding applies governance and updates the graph in the caller's transaction.
// A released tombstone retains its state; an explicit active bind may revive it.
func (s TodoNodeBindingStore) SaveBinding(ctx context.Context, link TaskLinkRow, source TodoAgentRow, automatic bool) error {
	if err := link.Role.validate(); err != nil {
		return err
	}
	var meta struct {
		ReleasedAt  *time.Time `json:"released_at"`
		DismissedAt *time.Time `json:"dismissed_at"`
		MachineID   string     `json:"agent_machine_id"`
		SessionID   string     `json:"agent_session_id"`
		LinkedAt    *time.Time `json:"linked_at"`
	}
	if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
		return err
	}
	store := TaskLinksTx(s.tx)
	if err := lockTaskLinkTask(ctx, s.tx, link.TaskID); err != nil {
		return err
	}
	// Re-linking or unlinking through another runtime handle retires the old
	// projection identity too. The durable task/node association stays one row.
	current, readErr := store.Lookup(ctx, link.TaskID, link.Kind, link.ExternalRef)
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		return readErr
	}
	insert := errors.Is(readErr, pgx.ErrNoRows)
	if !insert {
		link.ID, link.CreatedAt = current.ID, current.CreatedAt
	}
	if !insert && (meta.ReleasedAt != nil || meta.DismissedAt != nil) {
		var owner struct {
			MachineID string     `json:"agent_machine_id"`
			SessionID string     `json:"agent_session_id"`
			LinkedAt  *time.Time `json:"linked_at"`
		}
		if err := json.Unmarshal(current.MetaJSON, &owner); err != nil {
			return err
		}
		if owner.MachineID == "" || owner.SessionID == "" {
			owner.MachineID, owner.SessionID, _ = strings.Cut(current.ExternalRef, "/")
		}
		if owner.MachineID != meta.MachineID || owner.SessionID != meta.SessionID ||
			(owner.LinkedAt != nil && meta.LinkedAt != nil && meta.LinkedAt.Truncate(time.Microsecond).Before(owner.LinkedAt.Truncate(time.Microsecond))) {
			// This is a historical projection, not the link's current owner.
			// Its snapshot may change, but it has no authority over execution.
			// A previous generation of the same identity has no separate legacy row.
			if owner.MachineID == meta.MachineID && owner.SessionID == meta.SessionID {
				return nil
			}
			current, err := retainTodoAgentSnapshot(current, source, false, false)
			if err != nil {
				return err
			}
			_, err = s.tx.Exec(ctx, `UPDATE task_links SET meta_json=$2 WHERE id=$1`, current.ID, current.MetaJSON)
			return err
		}
	}
	if meta.ReleasedAt != nil && !insert && current.State == "rejected" {
		// Metadata maintenance cannot change an existing tombstone's lifecycle.
		link.State, link.SourceKind, link.Confidence, link.RejectedAt = current.State, current.SourceKind, current.Confidence, current.RejectedAt
	} else {
		var lifecycle *TaskLinkLifecycle
		if !insert {
			value := taskLinkLifecycle(current)
			lifecycle = &value
		}
		decision, err := taskLinkDecision(lifecycle, link.Kind, link.TaskLinkAttributes, automatic, link.UpdatedAt)
		if err != nil {
			return err
		}
		if decision.BlockedByTombstone {
			return ErrTaskLinkTombstone
		}
		// KeepConfirmed applies to the lifecycle; release and snapshot metadata
		// still persist alongside the unchanged lifecycle returned by the policy.
		link = applyTaskLinkDecision(link, decision)
	}
	if meta.ReleasedAt == nil {
		rows, err := s.tx.Query(ctx, `SELECT `+taskLinkColumns+` FROM task_links
          WHERE kind=$1 AND external_ref=$2 AND role='delivery' AND state<>'rejected'
          AND NULLIF(meta_json->>'released_at','') IS NULL AND task_id<>$3 ORDER BY task_id`,
			sessionTreeTodoLinkKind, link.ExternalRef, link.TaskID)
		if err != nil {
			return err
		}
		previous, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
		if err != nil {
			return err
		}
		for _, old := range previous {
			fields := make(map[string]json.RawMessage)
			if err := json.Unmarshal(old.MetaJSON, &fields); err != nil {
				return err
			}
			if fields == nil {
				fields = make(map[string]json.RawMessage)
			}
			fields["released_at"], _ = json.Marshal(link.UpdatedAt)
			old.MetaJSON, err = json.Marshal(fields)
			if err != nil {
				return err
			}
			old.UpdatedAt = link.UpdatedAt
			if _, err := saveTaskLinkTx(ctx, s.tx, old, false); err != nil {
				return err
			}
		}
	}
	link, err := retainTodoAgentSnapshot(link, source, true, false)
	if err != nil {
		return err
	}
	saved, err := saveTaskLinkTx(ctx, s.tx, link, insert)
	if err != nil {
		return err
	}
	if meta.DismissedAt != nil {
		_, err = store.RejectLink(ctx, link.TaskID, saved.ID, *meta.DismissedAt)
	}
	return err
}

func syncTodoNodeBindingTx(ctx context.Context, tx pgx.Tx, source TodoAgentRow, automatic bool, keys ...sessiontree.NodeKey) error {
	writer := todoNodeBindingWriter.Load()
	if writer == nil {
		return errors.New("todo node binding writer is not installed")
	}
	key := sessiontree.NodeKey{MachineID: source.MachineID, SessionID: source.SessionID}
	if len(keys) > 0 {
		key = keys[0]
	}
	return (*writer).SyncTodoNodeBinding(ctx, TodoNodeBindingStore{tx: tx}, key, source, automatic)
}

// todoNodeResolutionQuery picks the durable node for a current or retired handle.
const todoNodeResolutionQuery = `SELECT machine_id,session_id FROM (
 SELECT machine_id,session_id,0 AS priority,(machine_id=$1 AND session_id=$2) AS exact,
  (successor_ref='') AS current,updated_at,'' AS id FROM session_tree_nodes
 WHERE (machine_id=$1 AND session_id=$2) OR
  (resume_handle=$2 AND (machine_id=$1 OR runtime_machine=$1))
 UNION ALL
 SELECT n.machine_id,n.session_id,1,false,(l.state='confirmed' AND NULLIF(l.meta_json->>'released_at','') IS NULL),l.updated_at,l.id
 FROM task_links l JOIN session_tree_nodes n ON n.machine_id=split_part(l.external_ref,'/',1) AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1)
 WHERE l.kind='session_tree_node' AND l.meta_json->>'agent_machine_id'=$1 AND l.meta_json->>'agent_session_id'=$2
 UNION ALL
 SELECT n.machine_id,n.session_id,2,false,false,l.updated_at,l.id
 FROM task_links l JOIN session_tree_nodes n ON n.machine_id=split_part(l.external_ref,'/',1) AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1)
 WHERE l.kind='session_tree_node' AND l.meta_json->'agent_history' @> jsonb_build_array(jsonb_build_object('machine_id',$1::text,'session_id',$2::text))
 ) candidates ORDER BY priority,exact DESC,current DESC,updated_at DESC,id LIMIT 1`

// bindingAgentRows uses the same projection for commands that edit stored display
// or history. Writers keep the link alongside the rows to address the durable node.
func bindingAgentRows(link TaskLinkRow) ([]TodoAgentRow, error) {
	writer := todoNodeBindingWriter.Load()
	if writer == nil {
		return nil, errors.New("todo node binding projection is not installed")
	}
	result := (*writer).ProjectTodoAgents(TodoAgentProjection{Links: []TaskLinkRow{link}})
	if len(result.QuarantinedTasks) != 0 {
		return nil, ErrTodoAgentIdentityQuarantined
	}
	return result.Agents, nil
}

func bindingAgentRow(link TaskLinkRow, machine, session string) (TodoAgentRow, bool, error) {
	rows, err := bindingAgentRows(link)
	for _, a := range rows {
		if a.MachineID == machine && a.SessionID == session {
			return a, true, nil
		}
	}
	return TodoAgentRow{}, false, err
}

func lookupBindingAgentTx(ctx context.Context, tx pgx.Tx, todoID string, key sessiontree.NodeKey, machine, session string) (TodoAgentRow, bool, error) {
	link, err := TaskLinksTx(tx).Lookup(ctx, todoID, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef(key.MachineID, key.SessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoAgentRow{}, false, nil
	}
	if err != nil {
		return TodoAgentRow{}, false, err
	}
	return bindingAgentRow(link, machine, session)
}

func bindingReleased(meta json.RawMessage) bool {
	if len(meta) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(meta, &fields) != nil {
		return true
	}
	raw := fields["released_at"]
	return len(raw) != 0 && string(raw) != "null" && string(raw) != `""`
}

// normalizeTodoNodeLink keeps generic link lifecycle actions on the same
// compatibility contract as the binding component. The domain still decides state.
func normalizeTodoNodeLink(link TaskLinkRow) (TaskLinkRow, error) {
	if link.Kind != sessionTreeTodoLinkKind {
		return link, nil
	}
	meta := make(map[string]json.RawMessage)
	if len(link.MetaJSON) > 0 {
		if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
			return link, err
		}
	}
	if meta == nil {
		meta = make(map[string]json.RawMessage)
	}
	identity, err := todoNodeProjectionIdentity(link)
	if err != nil {
		return link, err
	}
	meta["agent_machine_id"], _ = json.Marshal(identity.MachineID)
	meta["agent_session_id"], _ = json.Marshal(identity.SessionID)
	if _, ok := meta["linked_at"]; !ok {
		meta["linked_at"], _ = json.Marshal(link.CreatedAt)
	}
	if link.State == "rejected" || link.Role != TaskLinkDelivery() {
		at := link.UpdatedAt
		if link.RejectedAt != nil {
			at = *link.RejectedAt
		}
		if !bindingReleased(link.MetaJSON) {
			meta["released_at"], _ = json.Marshal(at)
		}
		if link.State == "rejected" {
			meta["dismissed_at"], _ = json.Marshal(at)
		}
	}
	link.MetaJSON, err = json.Marshal(meta)
	return link, err
}

// ensureTodoLinkNodeTx also covers generic link creation, which can introduce
// a node without going through the dispatch writer.
func ensureTodoLinkNodeTx(ctx context.Context, exec dbExec, link TaskLinkRow) error {
	tx, ok := exec.(pgx.Tx)
	if !ok || link.Kind != sessionTreeTodoLinkKind {
		return nil
	}
	key := todoLinkNodeKey(link)
	_, err := (TodoNodeBindingStore{tx: tx}).ResolveNode(ctx, key,
		TodoAgentRow{Title: link.Label, LinkedAt: link.CreatedAt})
	return err
}

func todoLinkNodeKey(link TaskLinkRow) sessiontree.NodeKey {
	machine, session, _ := strings.Cut(link.ExternalRef, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

func openNodeDeliveriesTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey, exceptTodo string) ([]TodoAgentRow, error) {
	role := TaskLinkDelivery()
	links, err := TaskLinksTx(tx).ListForExternalRef(ctx, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef(key.MachineID, key.SessionID), &role)
	if err != nil {
		return nil, err
	}
	var open []TodoAgentRow
	for _, link := range links {
		if link.TaskID == exceptTodo || link.State != "confirmed" {
			continue
		}
		rows, err := bindingAgentRows(link)
		if err != nil {
			return nil, err
		}
		for _, a := range rows {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				open = append(open, a)
			}
		}
	}
	return open, nil
}

func releaseNodeDeliveriesTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey, rows []TodoAgentRow, at time.Time, owner bool) error {
	for _, a := range rows {
		a.ReleasedAt = &at
		if owner {
			a.DismissedAt = &at
		}
		if err := syncTodoNodeBindingTx(ctx, tx, a, true, key); err != nil {
			return err
		}
	}
	return nil
}

func todoNodeProjectionIdentity(link TaskLinkRow) (sessiontree.NodeKey, error) {
	machine, session, ok := strings.Cut(link.ExternalRef, "/")
	if !ok || machine == "" || session == "" {
		return sessiontree.NodeKey{}, sessiontree.ErrInvalidRef
	}
	var owner struct {
		MachineID string `json:"agent_machine_id"`
		SessionID string `json:"agent_session_id"`
	}
	if len(link.MetaJSON) > 0 {
		if err := json.Unmarshal(link.MetaJSON, &owner); err != nil {
			return sessiontree.NodeKey{}, err
		}
	}
	if owner.MachineID != "" {
		machine = owner.MachineID
	}
	if owner.SessionID != "" {
		session = owner.SessionID
	}
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}, nil
}

// Generic link attributes may replace annotations, never the execution writer's
// identity, generation, release, or provenance. ConfirmLink is the explicit
// lifecycle action that can clear a release; an omitted metadata field cannot.
func preserveTodoNodeBindingMetadata(current TaskLinkRow, attributes TaskLinkAttributes) (TaskLinkAttributes, error) {
	if current.Kind != sessionTreeTodoLinkKind {
		return attributes, nil
	}
	original, err := normalizeTodoNodeLink(current)
	if err != nil {
		return attributes, err
	}
	prior := make(map[string]json.RawMessage)
	next := make(map[string]json.RawMessage)
	if err := json.Unmarshal(original.MetaJSON, &prior); err != nil {
		return attributes, err
	}
	if len(attributes.MetaJSON) > 0 {
		if err := json.Unmarshal(attributes.MetaJSON, &next); err != nil {
			return attributes, err
		}
	}
	if next == nil {
		next = make(map[string]json.RawMessage)
	}
	for _, key := range []string{"agent_machine_id", "agent_session_id", "linked_at", "released_at", "dismissed_at", "source", "via", "start_error", "agent_snapshot", "agent_history", "agent_projection_prior_annotations"} {
		delete(next, key)
		if value, ok := prior[key]; ok {
			next[key] = value
		}
	}
	attributes.MetaJSON, err = json.Marshal(next)
	return attributes, err
}

// NodeTodoMemberships reads complete committed projections for every task linked
// to a durable node, including released aliases and empty task projections.
// This read acquires no parent locks and cannot expand a writer's lock set.
func (s TaskLinkStore) NodeTodoMemberships(ctx context.Context, machine, session string, taskIDs ...string) (map[string][]TodoAgentRow, error) {
	var snapshot map[string][]TodoAgentRow
	read := func(tx pgx.Tx) error {
		key, err := findTodoNodeKeyTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: session})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var ids []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(id ORDER BY id),'{}'::text[]) FROM todos
          WHERE id=ANY($1::text[]) OR id IN (SELECT task_id FROM task_links
            l WHERE kind='session_tree_node' AND (external_ref=$2 OR EXISTS (
              SELECT 1 FROM (VALUES ($3::text,$4::text)) AS k(machine,session) WHERE `+todoAgentIdentityMatchSQL+`)))`, taskIDs,
			SessionTreeTodoLinkRef(key.MachineID, key.SessionID), machine, session).Scan(&ids); err != nil {
			return err
		}
		rows, err := projectedTodoAgentsTx(ctx, tx, ids)
		if err != nil {
			return err
		}
		snapshot = make(map[string][]TodoAgentRow, len(ids))
		for _, id := range ids {
			snapshot[id] = []TodoAgentRow{}
		}
		for _, row := range rows {
			snapshot[row.TodoID] = append(snapshot[row.TodoID], row)
		}
		return nil
	}
	var err error
	if s.pool != nil {
		err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
	} else if tx, ok := s.queries.(pgx.Tx); ok {
		err = read(tx)
	} else {
		err = errors.New("node membership snapshot requires a transaction")
	}
	return snapshot, err
}
