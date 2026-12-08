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

// TodoNodeBindingWriter is installed by the assistant. All compatibility writes
// call it inside their existing transaction; database code owns no binding policy.
type TodoNodeBindingWriter interface {
	SyncTodoNodeBinding(context.Context, TodoNodeBindingStore, sessiontree.NodeKey, TodoAgentRow, bool) error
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
	err := tx.QueryRow(ctx, `SELECT machine_id, session_id FROM session_tree_nodes
  WHERE (machine_id=$1 AND session_id=$2) OR
   (resume_handle=$2 AND (machine_id=$1 OR runtime_machine=$1))
  ORDER BY (machine_id=$1 AND session_id=$2) DESC, (successor_ref='') DESC, updated_at DESC LIMIT 1`, key.MachineID, key.SessionID).Scan(&resolved.MachineID, &resolved.SessionID)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return key, err
	}
	// Compatibility rows may still name an earlier runtime handle. Its stored
	// provenance remains a durable alias after resume_handle changes again.
	err = tx.QueryRow(ctx, `SELECT n.machine_id,n.session_id FROM task_links l
      JOIN session_tree_nodes n ON n.machine_id=split_part(l.external_ref,'/',1)
       AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1)
      WHERE l.kind='session_tree_node' AND l.meta_json->>'agent_machine_id'=$1 AND l.meta_json->>'agent_session_id'=$2
      ORDER BY (l.state='confirmed' AND NULLIF(l.meta_json->>'released_at','') IS NULL) DESC,l.updated_at DESC,l.id LIMIT 1`,
		key.MachineID, key.SessionID).Scan(&resolved.MachineID, &resolved.SessionID)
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
func (s TodoNodeBindingStore) SaveBinding(ctx context.Context, link TaskLinkRow, automatic bool) error {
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
			return nil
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

const todoAgentBindingColumns = `todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at`

func todoAgentBindingsTx(ctx context.Context, tx pgx.Tx, predicate string, args ...any) ([]TodoAgentRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+todoAgentBindingColumns+` FROM todo_agents WHERE `+predicate+` ORDER BY (released_at IS NULL), todo_id, machine_id, session_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TodoAgentRow, error) {
		var a TodoAgentRow
		err := row.Scan(&a.TodoID, &a.MachineID, &a.SessionID, &a.LinkedAt, &a.ReleasedAt, &a.Title, &a.Cwd, &a.Agent, &a.StartError, &a.Source, &a.Via, &a.DismissedAt)
		return a, err
	})
}

func syncTodoAgentBindingsTx(ctx context.Context, tx pgx.Tx, predicate string, automatic bool, args ...any) error {
	rows, err := todoAgentBindingsTx(ctx, tx, predicate, args...)
	if err != nil {
		return err
	}
	for _, a := range rows {
		if err := syncTodoNodeBindingTx(ctx, tx, a, automatic); err != nil {
			return err
		}
	}
	return nil
}

// releaseSpaceBindingsTx retains governed history before removing workspace fanout
// from the compatibility projection, preserving the existing workspace read behavior.
func releaseSpaceBindingsTx(ctx context.Context, tx pgx.Tx, predicate string, args ...any) error {
	rows, err := todoAgentBindingsTx(ctx, tx, predicate, args...)
	if err != nil {
		return err
	}
	for _, a := range rows {
		at := time.Now().UTC()
		if a.ReleasedAt == nil {
			a.ReleasedAt = &at
		}
		if a.DismissedAt == nil {
			a.DismissedAt = &at
		}
		if _, err := tx.Exec(ctx, `UPDATE todo_agents SET released_at=$4, dismissed_at=$5 WHERE todo_id=$1 AND machine_id=$2 AND session_id=$3`,
			a.TodoID, a.MachineID, a.SessionID, a.ReleasedAt, a.DismissedAt); err != nil {
			return err
		}
		if err := syncTodoNodeBindingTx(ctx, tx, a, true); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `DELETE FROM todo_agents WHERE `+predicate, args...)
	return err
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

// mirrorTodoNodeLinkTx is the persistence projection, also covering generic link
// create/update/confirm/reject routes. It never makes a governance decision.
func mirrorTodoNodeLinkTx(ctx context.Context, exec dbExec, link TaskLinkRow, previous *TaskLinkRow) error {
	if link.Kind != sessionTreeTodoLinkKind {
		return nil
	}
	machine, session, ok := strings.Cut(link.ExternalRef, "/")
	if !ok || machine == "" || session == "" {
		return sessiontree.ErrInvalidRef
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: session}
	var meta struct {
		MachineID   string     `json:"agent_machine_id"`
		SessionID   string     `json:"agent_session_id"`
		LinkedAt    *time.Time `json:"linked_at"`
		ReleasedAt  *time.Time `json:"released_at"`
		DismissedAt *time.Time `json:"dismissed_at"`
		Source      *string    `json:"source"`
		Via         string     `json:"via"`
		StartError  string     `json:"start_error"`
	}
	if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
		return err
	}
	if meta.MachineID != "" {
		machine = meta.MachineID
	}
	if meta.SessionID != "" {
		session = meta.SessionID
	}
	if meta.LinkedAt == nil {
		meta.LinkedAt = &link.CreatedAt
	}
	if previous != nil {
		old, err := todoNodeProjectionIdentity(*previous)
		if err != nil {
			return err
		}
		if old.MachineID != machine || old.SessionID != session {
			if _, err := exec.Exec(ctx, `UPDATE todo_agents SET released_at=COALESCE(released_at,$4),
                dismissed_at=COALESCE(dismissed_at,$5) WHERE todo_id=$1 AND machine_id=$2 AND session_id=$3`,
				previous.TaskID, old.MachineID, old.SessionID, link.UpdatedAt, meta.DismissedAt); err != nil {
				return err
			}
		}
	}
	source := "binding"
	if meta.Source != nil {
		source = *meta.Source
	}
	if link.State != "confirmed" && meta.ReleasedAt == nil {
		meta.ReleasedAt = &link.UpdatedAt
	}
	if tx, ok := exec.(pgx.Tx); ok {
		if _, err := (TodoNodeBindingStore{tx: tx}).ResolveNode(ctx, key,
			TodoAgentRow{Title: link.Label, LinkedAt: *meta.LinkedAt}); err != nil {
			return err
		}
	}
	_, err := exec.Exec(ctx, `INSERT INTO todo_agents
  (todo_id,machine_id,session_id,linked_at,released_at,title,start_error,source,via,dismissed_at)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
  ON CONFLICT (todo_id,machine_id,session_id) DO UPDATE SET
   linked_at=$4,released_at=$5,dismissed_at=$10,source=$8,via=$9,start_error=$7,
   title=CASE WHEN $6<>'' THEN $6 ELSE todo_agents.title END`,
		link.TaskID, machine, session, *meta.LinkedAt, meta.ReleasedAt, link.Label, meta.StartError, source, meta.Via, meta.DismissedAt)
	return err
}

// releaseNodeDeliveriesTx finds the projection identity from the durable link,
// so a tree unlink also works after the runtime handle has changed.
func releaseNodeDeliveriesTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey, exceptTodo string, at time.Time, owner bool) error {
	role := TaskLinkDelivery()
	links, err := TaskLinksTx(tx).ListForExternalRef(ctx, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef(key.MachineID, key.SessionID), &role)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.TaskID == exceptTodo || link.State != "confirmed" || bindingReleased(link.MetaJSON) {
			continue
		}
		var meta struct {
			MachineID  string `json:"agent_machine_id"`
			SessionID  string `json:"agent_session_id"`
			Source     string `json:"source"`
			Via        string `json:"via"`
			StartError string `json:"start_error"`
		}
		if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
			return err
		}
		if meta.MachineID == "" {
			meta.MachineID = key.MachineID
		}
		if meta.SessionID == "" {
			meta.SessionID = key.SessionID
		}
		sources, err := todoAgentBindingsTx(ctx, tx, `todo_id=$1 AND machine_id=$2 AND session_id=$3`, link.TaskID, meta.MachineID, meta.SessionID)
		if err != nil {
			return err
		}
		source := TodoAgentRow{TodoID: link.TaskID, MachineID: meta.MachineID, SessionID: meta.SessionID, LinkedAt: link.CreatedAt, Title: link.Label, Source: meta.Source, Via: meta.Via, StartError: meta.StartError}
		if len(sources) > 0 {
			source = sources[0]
		}
		source.ReleasedAt = &at
		if owner {
			source.DismissedAt = &at
		}
		if _, err := tx.Exec(ctx, `UPDATE todo_agents SET released_at=$4,dismissed_at=$5 WHERE todo_id=$1 AND machine_id=$2 AND session_id=$3`,
			source.TodoID, source.MachineID, source.SessionID, at, source.DismissedAt); err != nil {
			return err
		}
		if err := syncTodoNodeBindingTx(ctx, tx, source, true, key); err != nil {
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
	for _, key := range []string{"agent_machine_id", "agent_session_id", "linked_at", "released_at", "dismissed_at", "source", "via", "start_error"} {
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
            WHERE kind='session_tree_node' AND external_ref=$2)
          OR id IN (SELECT todo_id FROM todo_agents WHERE machine_id=$3 AND session_id=$4)`, taskIDs,
			SessionTreeTodoLinkRef(key.MachineID, key.SessionID), machine, session).Scan(&ids); err != nil {
			return err
		}
		rows, err := todoAgentBindingsTx(ctx, tx, `todo_id=ANY($1::text[])`, ids)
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
