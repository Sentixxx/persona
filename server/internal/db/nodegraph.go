package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type dbExec interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NodeGraphStore reads and writes the unified nodes and connections index tables.
type NodeGraphStore struct {
	pool      *guardedPool
	graphList *graphListCache
}

// NodeGraph returns a store backed by the unified nodes and connections index tables.
func (d *DB) NodeGraph() *NodeGraphStore {
	if d == nil {
		return nil
	}
	return &NodeGraphStore{pool: d.pool, graphList: d.graphList}
}

func defaultGraphConnID(src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind, dst nodegraphwire.NodeID) nodegraphwire.ConnectionID {
	return nodegraphwire.ConnectionID(src.String() + "|" + string(kind) + "|" + dst.String())
}

func graphNodeStateFromTree(n proto.SessionTreeNode) nodegraphwire.NodeState {
	switch {
	case n.State.Terminal():
		return nodegraphwire.StateTerminal
	case n.Hibernated:
		return nodegraphwire.StateHibernated
	case n.Hibernating:
		return nodegraphwire.StateStarting
	case n.ResumeHandle != "":
		return nodegraphwire.StateLive
	default:
		return nodegraphwire.StateActive
	}
}

func graphLabelsFromTree(n proto.SessionTreeNode, isProjectRoot bool) map[string]string {
	labels := map[string]string{
		"tree_kind":      string(n.Kind),
		"allow_write":    strconv.FormatBool(n.Policy.AllowWrite),
		"allow_outbound": strconv.FormatBool(n.Policy.AllowOutbound),
		"auto_commit":    strconv.FormatBool(n.Workspace.AutoCommit),
	}
	if n.Workspace.Mode != "" {
		labels["workspace_mode"] = string(n.Workspace.Mode)
	}
	if n.RootSessionID != "" {
		labels["root"] = nodegraphwire.SessionNodeID(n.RootMachineID, n.RootSessionID).String()
	}
	if n.ParentSessionID != "" {
		labels["parent"] = nodegraphwire.SessionNodeID(n.ParentMachineID, n.ParentSessionID).String()
	}
	if n.TodoID != "" {
		labels["todo_id"] = n.TodoID
	}
	if n.Observed {
		labels["observed"] = "true"
	}
	if n.Resident {
		labels["resident"] = "true"
	}
	if n.RuntimeMachine != "" {
		labels["runtime_machine"] = n.RuntimeMachine.String()
	}
	if isProjectRoot {
		labels["role"] = "project_root"
		labels["hidden_in_tree"] = "true"
	}
	return labels
}

func normalizeNodeForIndex(node nodegraphwire.Node, now time.Time) nodegraphwire.Node {
	if node.Kind == "" {
		node.Kind = node.ID.Kind
	}
	if node.State == "" {
		node.State = nodegraphwire.StateActive
	}
	if node.Labels == nil {
		node.Labels = map[string]string{}
	}
	if node.CreatedAt.IsZero() {
		node.CreatedAt = now
	}
	if node.UpdatedAt.IsZero() {
		node.UpdatedAt = now
	}
	return node
}

const graphNodeColumns = "node_id, kind, scope, entity_id, state, labels, meta, revision, created_at, updated_at"
const graphEdgeColumns = "id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, epoch, expires_at, created_at, updated_at"

func graphSystemTime() time.Time { return time.Now().UTC() }

// errGraphNodeDecode marks a nodes row whose stored columns do not decode into a Node.
var errGraphNodeDecode = errors.New("decode node")

func scanGraphNodeRow(row pgx.Row) (nodegraphwire.Node, bool, error) {
	return scanGraphNode(row, nil)
}

func scanGraphNode(row pgx.Row, fields *graphListFilterFields) (nodegraphwire.Node, bool, error) {
	var nodeIDRaw, kindRaw, scopeRaw, entityRaw, stateRaw string
	var revision int64
	var labelsJSON []byte
	var meta json.RawMessage
	var createdAt, updatedAt time.Time
	err := row.Scan(&nodeIDRaw, &kindRaw, &scopeRaw, &entityRaw, &stateRaw, &labelsJSON, &meta, &revision, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nodegraphwire.Node{}, false, nil
	}
	if err != nil {
		return nodegraphwire.Node{}, false, err
	}
	parsedID, err := nodegraphwire.ParseNodeID(nodeIDRaw)
	if err != nil {
		parsedID = nodegraphwire.NewNodeID(nodegraphwire.NodeKind(kindRaw), nodegraphwire.ScopeID(scopeRaw), nodegraphwire.EntityID(entityRaw))
	}
	labels := map[string]string{}
	if len(labelsJSON) > 0 {
		if err := json.Unmarshal(labelsJSON, &labels); err != nil {
			return nodegraphwire.Node{}, false, fmt.Errorf("%w: labels: %w", errGraphNodeDecode, err)
		}
	}
	if fields != nil {
		fields.scope = nodegraphwire.ScopeID(scopeRaw)
		var err error
		fields.nullLabels, err = graphListNullLabels(labelsJSON)
		if err != nil {
			return nodegraphwire.Node{}, false, fmt.Errorf("%w: labels: %w", errGraphNodeDecode, err)
		}
	}
	return nodegraphwire.Node{
		ID:        parsedID,
		Kind:      nodegraphwire.NodeKind(kindRaw),
		State:     nodegraphwire.NodeState(stateRaw),
		Labels:    labels,
		Meta:      nodegraphwire.OpaqueJSON(meta),
		Revision:  revision,
		CreatedAt: createdAt.UTC(),
		UpdatedAt: updatedAt.UTC(),
	}, true, nil
}

// optionalGraphTime is t for a nullable timestamp column: NULL for the zero time, which the graph's types use for
// "none" (no expiry, no lease, not delivered).
func optionalGraphTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	v := t
	return &v
}

func scanGraphConnRow(row pgx.Row) (nodegraphwire.Connection, bool, error) {
	var idRaw, srcRaw, dstRaw, kindRaw, sourceRaw string
	var permsRaw []string
	var locked bool
	var metaJSON []byte
	var rev, epoch int64
	var expiresAt *time.Time
	var createdAt, updatedAt time.Time
	err := row.Scan(&idRaw, &srcRaw, &dstRaw, &kindRaw, &permsRaw, &sourceRaw, &locked, &metaJSON, &rev, &epoch, &expiresAt, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nodegraphwire.Connection{}, false, nil
	}
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	srcID, err := nodegraphwire.ParseNodeID(srcRaw)
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	dstID, err := nodegraphwire.ParseNodeID(dstRaw)
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	perms := make([]nodegraphwire.Perm, 0, len(permsRaw))
	for _, p := range permsRaw {
		perms = append(perms, nodegraphwire.Perm(p))
	}
	var meta nodegraphwire.OpaqueJSON
	if len(metaJSON) > 0 && string(metaJSON) != "{}" {
		meta = append(nodegraphwire.OpaqueJSON(nil), metaJSON...)
	}
	var exp time.Time
	if expiresAt != nil {
		exp = expiresAt.UTC()
	}
	return nodegraphwire.Connection{
		ID:        nodegraphwire.ConnectionID(idRaw),
		Src:       srcID,
		Dst:       dstID,
		Kind:      nodegraphwire.ConnectionKind(kindRaw),
		Perms:     perms,
		Source:    nodegraphwire.EdgeSource(sourceRaw),
		Locked:    locked,
		Meta:      meta,
		Revision:  rev,
		Epoch:     epoch,
		ExpiresAt: exp,
		CreatedAt: createdAt.UTC(),
		UpdatedAt: updatedAt.UTC(),
	}, true, nil
}

func ensureGraphNodeEndpointTx(ctx context.Context, exec dbExec, id nodegraphwire.NodeID, now time.Time) error {
	if id.IsZero() {
		return fmt.Errorf("nodegraph: endpoint node id is required")
	}
	_, err := exec.Exec(ctx, `INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'active', '{}'::jsonb, $5, $5)
		ON CONFLICT (node_id) DO NOTHING`,
		id.String(), string(id.Kind), string(id.Scope), string(id.Entity), now)
	return err
}

func upsertGraphNodeTx(ctx context.Context, exec dbExec, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	return upsertGraphNodeAt(ctx, exec, node, graphSystemTime())
}

func upsertGraphNodeAt(ctx context.Context, exec dbExec, node nodegraphwire.Node, now time.Time) (nodegraphwire.Node, error) {
	if err := nodegraphwire.CheckNode(node); err != nil {
		return nodegraphwire.Node{}, err
	}
	norm := normalizeNodeForIndex(node, now)
	labelsJSON, err := json.Marshal(norm.Labels)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	saved, _, err := scanGraphNodeRow(exec.QueryRow(ctx, `INSERT INTO nodes
		(node_id, kind, scope, entity_id, state, labels, created_at, updated_at, meta)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (node_id) DO UPDATE SET
			kind = EXCLUDED.kind,
			scope = EXCLUDED.scope,
			entity_id = EXCLUDED.entity_id,
			state = EXCLUDED.state,
			labels = EXCLUDED.labels,
			meta = EXCLUDED.meta,
			revision = nodes.revision + 1,
			updated_at = EXCLUDED.updated_at
		RETURNING `+graphNodeColumns,
		norm.ID.String(), string(norm.Kind), string(norm.ID.Scope), string(norm.ID.Entity),
		string(norm.State), labelsJSON, norm.CreatedAt, norm.UpdatedAt, []byte(norm.Meta)))
	return saved, err
}

func putGraphConnectionTx(ctx context.Context, exec dbExec, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	return putGraphConnectionAt(ctx, exec, conn, graphSystemTime())
}

func putGraphConnectionAt(ctx context.Context, exec dbExec, conn nodegraphwire.Connection, now time.Time) (nodegraphwire.Connection, error) {
	if err := nodegraphwire.CheckConnection(conn); err != nil {
		return nodegraphwire.Connection{}, err
	}
	// Endpoint FK ordering invariant: upsert both endpoint nodes BEFORE writing connections.
	if err := ensureGraphNodeEndpointTx(ctx, exec, conn.Src, now); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if err := ensureGraphNodeEndpointTx(ctx, exec, conn.Dst, now); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if conn.Kind == nodegraphwire.ConnParent || conn.Kind == nodegraphwire.ConnBelongsTo {
		if _, err := exec.Exec(ctx, `DELETE FROM connections WHERE src_node_id = $1 AND kind = $2 AND dst_node_id <> $3`,
			conn.Src.String(), string(conn.Kind), conn.Dst.String()); err != nil {
			return nodegraphwire.Connection{}, err
		}
	}
	id := conn.ID
	if id == "" {
		id = defaultGraphConnID(conn.Src, conn.Kind, conn.Dst)
	}
	srcKind := conn.Source
	if srcKind == "" {
		srcKind = nodegraphwire.SourceRuntime
	}
	perms := make([]string, len(conn.Perms))
	for i, p := range conn.Perms {
		perms[i] = string(p)
	}
	meta := conn.Meta
	if len(meta) == 0 {
		meta = nodegraphwire.OpaqueJSON(`{}`)
	}
	rev := max(1, conn.Revision)
	createdAt := conn.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := conn.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}
	saved, _, err := scanGraphConnRow(exec.QueryRow(ctx, `INSERT INTO connections
		(id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at, epoch, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (src_node_id, dst_node_id, kind) DO UPDATE SET
			perms = EXCLUDED.perms,
			source = EXCLUDED.source,
			locked = EXCLUDED.locked,
			meta = EXCLUDED.meta,
			revision = connections.revision + 1,
			epoch = GREATEST(connections.epoch, EXCLUDED.epoch),
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
		RETURNING `+graphEdgeColumns,
		string(id), conn.Src.String(), conn.Dst.String(), string(conn.Kind),
		perms, string(srcKind), conn.Locked, []byte(meta), rev, createdAt, updatedAt, conn.Epoch, optionalGraphTime(conn.ExpiresAt)))
	return saved, err
}

func deleteGraphConnectionsTx(ctx context.Context, exec dbExec, filter nodegraphwire.ConnFilter) error {
	var srcStr, dstStr string
	if filter.Src != nil {
		srcStr = filter.Src.String()
	}
	if filter.Dst != nil {
		dstStr = filter.Dst.String()
	}
	_, err := exec.Exec(ctx, `DELETE FROM connections
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR src_node_id = $2)
		  AND ($3 = '' OR dst_node_id = $3)`,
		string(filter.Kind), srcStr, dstStr)
	return err
}

func hydrateSessionTreeMeta(ctx context.Context, q dbExec, nodes []nodegraphwire.Node) error {
	return hydrateGraphSessionTreeMeta(ctx, q, nodes, false)
}

func hydrateGraphSessionTreeMeta(ctx context.Context, q dbExec, nodes []nodegraphwire.Node, full bool) error {
	idxByKey := make(map[sessiontree.NodeKey][]int)
	for i, n := range nodes {
		if n.ID.Kind == nodegraphwire.KindSession && n.ID.Scope != "" && n.ID.Entity != "" {
			key := sessiontree.NodeKey{MachineID: string(n.ID.Scope), SessionID: string(n.ID.Entity)}
			idxByKey[key] = append(idxByKey[key], i)
		}
	}
	if len(idxByKey) == 0 {
		return nil
	}
	query := `SELECT ` + sessionTreeCols + ` FROM session_tree_nodes`
	var args []any
	if !full {
		machines, sessions := make([]string, 0, len(idxByKey)), make([]string, 0, len(idxByKey))
		for key := range idxByKey {
			machines = append(machines, key.MachineID)
			sessions = append(sessions, key.SessionID)
		}
		query = `WITH keys(machine_id, session_id) AS (SELECT * FROM unnest($1::text[], $2::text[]))
			` + query + ` JOIN keys USING (machine_id, session_id)`
		args = []any{machines, sessions}
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		tn, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			if full { // a filtered query might never have read this row: let the cache fall back per filter
				return fmt.Errorf("%w: session tree row: %w", errGraphNodeDecode, err)
			}
			return err
		}
		if !ok {
			continue
		}
		indices := idxByKey[sessiontree.KeyOf(tn)]
		if len(indices) == 0 {
			continue
		}
		raw, err := json.Marshal(tn)
		if err != nil {
			if full {
				return fmt.Errorf("%w: session tree meta: %w", errGraphNodeDecode, err)
			}
			return err
		}
		for _, idx := range indices {
			nodes[idx].Meta = raw
		}
	}
	return rows.Err()
}

// GetGraphNode reads one node from the nodes index (hydrating session_tree_nodes payload if present).
func (s *NodeGraphStore) GetGraphNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	if id.IsZero() {
		return nil, nil
	}
	n, ok, err := scanGraphNodeRow(s.pool.QueryRow(ctx, `SELECT `+graphNodeColumns+`
		FROM nodes WHERE node_id = $1`, id.String()))
	if err != nil || !ok {
		return nil, err
	}
	slice := []nodegraphwire.Node{n}
	if err := hydrateSessionTreeMeta(ctx, s.pool, slice); err != nil {
		return nil, err
	}
	return &slice[0], nil
}

// GetGraphNodeByHandle resolves a session-tree node by runtime resume handle and loads its index node.
func (s *NodeGraphStore) GetGraphNodeByHandle(ctx context.Context, machine, handle string) (*nodegraphwire.Node, error) {
	if strings.TrimSpace(handle) == "" {
		return nil, nil
	}
	tn, found, err := scanSessionTreeNode(s.pool.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE (machine_id=$1 OR runtime_machine=$1 OR machine_id='assistant' AND kind='project' AND root_machine=$1)
		  AND resume_handle=$2 AND resume_handle<>''
		ORDER BY updated_at DESC, session_id LIMIT 1`, machine, handle))
	if err != nil || !found {
		return nil, err
	}
	id := nodegraphwire.SessionNodeID(tn.MachineID, tn.SessionID)
	raw, err := json.Marshal(tn)
	if err != nil {
		return nil, err
	}
	n, ok, err := scanGraphNodeRow(s.pool.QueryRow(ctx, `SELECT `+graphNodeColumns+`
		FROM nodes WHERE node_id = $1`, id.String()))
	if err != nil {
		return nil, err
	}
	if !ok {
		kind := nodegraphwire.KindSession
		if tn.Kind == proto.SessionTreeKindProject {
			kind = nodegraphwire.KindProject
		}
		n = nodegraphwire.Node{
			ID:        id,
			Kind:      kind,
			State:     graphNodeStateFromTree(tn),
			Labels:    graphLabelsFromTree(tn, false),
			CreatedAt: tn.CreatedAt,
			UpdatedAt: tn.UpdatedAt,
		}
	}
	n.Meta = raw
	return &n, nil
}

// ListGraphNodes queries nodes matching filter from the nodes index.
func (s *NodeGraphStore) ListGraphNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	if s.graphList != nil {
		entry, err := s.graphList.load(ctx, s.pool)
		if err == nil {
			return entry.list(filter), nil
		}
		if !errors.Is(err, errGraphListUncacheable) {
			return nil, err
		}
	}
	nodes, err := queryGraphNodes(ctx, s.pool, filter, nil)
	if err != nil {
		return nil, err
	}
	if err := hydrateSessionTreeMeta(ctx, s.pool, nodes); err != nil {
		return nil, err
	}
	return nodes, nil
}

func queryGraphNodes(ctx context.Context, q dbExec, filter nodegraphwire.NodeFilter, filterFields *[]graphListFilterFields) ([]nodegraphwire.Node, error) {
	var labelsFilter []byte
	if len(filter.Labels) > 0 {
		var err error
		labelsFilter, err = json.Marshal(filter.Labels)
		if err != nil {
			return nil, err
		}
	}
	rows, err := q.Query(ctx, `SELECT `+graphNodeColumns+`
		FROM nodes
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR scope = $2)
		  AND ($3::jsonb IS NULL OR labels @> $3::jsonb)
		ORDER BY node_id`,
		string(filter.Kind), string(filter.Scope), labelsFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nodegraphwire.Node
	for rows.Next() {
		var fields *graphListFilterFields
		if filterFields != nil {
			fields = new(graphListFilterFields)
		}
		n, ok, err := scanGraphNode(rows, fields)
		if err != nil {
			// A full-listing reload (filterFields set) reads rows a filtered query may never have: any per-row decode
			// failure, not just labels, lets the cache fall back per filter. Transport errors surface via rows.Err.
			if filterFields != nil && !errors.Is(err, errGraphNodeDecode) {
				err = fmt.Errorf("%w: row: %w", errGraphNodeDecode, err)
			}
			return nil, err
		}
		if ok {
			out = append(out, n)
			if fields != nil {
				*filterFields = append(*filterFields, *fields)
			}
		}
	}
	return out, rows.Err()
}

// ListGraphConnections queries connections matching filter from the connections index.
func (s *NodeGraphStore) ListGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	var srcStr, dstStr string
	if filter.Src != nil {
		srcStr = filter.Src.String()
	}
	if filter.Dst != nil {
		dstStr = filter.Dst.String()
	}
	rows, err := s.pool.Query(ctx, `SELECT `+graphEdgeColumns+`
		FROM connections
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR src_node_id = $2)
		  AND ($3 = '' OR dst_node_id = $3)
		ORDER BY id`,
		string(filter.Kind), srcStr, dstStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nodegraphwire.Connection
	for rows.Next() {
		c, ok, err := scanGraphConnRow(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// UpsertGraphNode inserts or updates a node in the nodes index.
func (s *NodeGraphStore) UpsertGraphNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	return upsertGraphNodeTx(ctx, s.pool, node)
}

// PutGraphConnection atomically upserts endpoint nodes and the connection in one SQL transaction.
func (s *NodeGraphStore) PutGraphConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	var saved nodegraphwire.Connection
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		saved, err = putGraphConnectionTx(ctx, tx, conn)
		return err
	})
	return saved, err
}

// RemoveGraphConnection deletes one connection by ID.
func (s *NodeGraphStore) RemoveGraphConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM connections WHERE id = $1`, string(id))
	return err
}

// RemoveGraphConnections deletes all connections matching filter.
func (s *NodeGraphStore) RemoveGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) error {
	return deleteGraphConnectionsTx(ctx, s.pool, filter)
}

// --- Dual-write transaction helpers for domain stores ---

func syncSessionTreeGraphNodeTx(ctx context.Context, tx pgx.Tx, n proto.SessionTreeNode) error {
	var isRoot bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_project_root WHERE singleton AND (node_machine, node_session) = ($1, $2))`,
		n.MachineID, n.SessionID).Scan(&isRoot); err != nil {
		return err
	}
	kind := nodegraphwire.KindSession
	if n.Kind == proto.SessionTreeKindProject {
		kind = nodegraphwire.KindProject
	}
	srcID := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
	if _, err := upsertGraphNodeTx(ctx, tx, nodegraphwire.Node{
		ID:        srcID,
		Kind:      kind,
		State:     graphNodeStateFromTree(n),
		Labels:    graphLabelsFromTree(n, isRoot),
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}); err != nil {
		return err
	}
	if n.ParentMachineID != "" && n.ParentSessionID != "" {
		dstID := nodegraphwire.SessionNodeID(n.ParentMachineID, n.ParentSessionID)
		if _, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
			Src:       srcID,
			Dst:       dstID,
			Kind:      nodegraphwire.ConnParent,
			Source:    nodegraphwire.SourceRuntime,
			CreatedAt: n.CreatedAt,
			UpdatedAt: n.UpdatedAt,
		}); err != nil {
			return err
		}
	} else {
		if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnParent}); err != nil {
			return err
		}
	}
	return syncSessionWorkspaceGraphTx(ctx, tx, n)
}

func syncSessionWorkspaceGraphTx(ctx context.Context, tx pgx.Tx, n proto.SessionTreeNode) error {
	srcID := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
	path := cmp.Or(strings.TrimSpace(n.Workspace.Path), strings.TrimSpace(n.Workspace.BaseCWD))
	if path == "" {
		return deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnWorkspace})
	}
	machine := cmp.Or(sessiontree.RuntimeMachine(n), strings.TrimSpace(n.MachineID))
	wtID := nodegraphwire.WorktreeNodeID(machine, path)
	labels := map[string]string{
		"mode":        string(n.Workspace.Mode),
		"auto_commit": strconv.FormatBool(n.Workspace.AutoCommit),
	}
	if base := strings.TrimSpace(n.Workspace.BaseCWD); base != "" {
		labels["base_cwd"] = base
	}
	if branch := strings.TrimSpace(n.Workspace.Branch); branch != "" {
		labels["branch"] = branch
	}
	if _, err := upsertGraphNodeTx(ctx, tx, nodegraphwire.Node{
		ID:        wtID,
		Kind:      nodegraphwire.KindWorktree,
		State:     nodegraphwire.StateActive,
		Labels:    labels,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM connections WHERE src_node_id = $1 AND kind = $2 AND dst_node_id <> $3`,
		srcID.String(), string(nodegraphwire.ConnWorkspace), wtID.String()); err != nil {
		return err
	}
	perms := []nodegraphwire.Perm{nodegraphwire.PermRead}
	if n.Policy.AllowWrite && !n.Workspace.AutoCommit && (n.Depth == 0 || n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree) {
		perms = []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermWrite}
	}
	meta, _ := json.Marshal(n.Workspace)
	_, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
		Src:       srcID,
		Dst:       wtID,
		Kind:      nodegraphwire.ConnWorkspace,
		Perms:     perms,
		Source:    nodegraphwire.SourceRuntime,
		Meta:      meta,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	})
	return err
}

func syncSessionTreeAllowlistGraphTx(ctx context.Context, tx pgx.Tx, child sessiontree.NodeKey, targets []sessiontree.NodeKey) error {
	srcID := nodegraphwire.SessionNodeID(child.MachineID, child.SessionID)
	if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare}); err != nil {
		return err
	}
	for _, target := range targets {
		if _, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnSiblingShare,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceExplicitBinding,
		}); err != nil {
			return err
		}
	}
	return nil
}

func syncSessionTreeUserGrantsGraphTx(ctx context.Context, exec dbExec, to sessiontree.NodeKey, messageID string, targets []sessiontree.NodeKey) error {
	srcID := nodegraphwire.SessionNodeID(to.MachineID, to.SessionID)
	meta, _ := json.Marshal(map[string]string{"message_id": messageID})
	for _, target := range targets {
		if _, err := putGraphConnectionTx(ctx, exec, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnQuoteGrant,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceUser,
			Meta:   meta,
		}); err != nil {
			return err
		}
	}
	return nil
}

func syncSessionTreeTodoLinkGraphTx(ctx context.Context, tx pgx.Tx, machine, session, todoID, label string) error {
	if todoID != "" {
		// Serialize this second graph writer with link rejection and revival before reading visibility.
		if err := lockTaskLinkTask(ctx, tx, todoID); err != nil {
			return err
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_links
            WHERE task_id = $1 AND kind = $2 AND external_ref = $3 AND state = 'confirmed' AND role='delivery'
 AND NULLIF(meta_json->>'released_at', '') IS NULL)`,
			todoID, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef(machine, session)).Scan(&active); err != nil {
			return err
		}
		if !active {
			todoID = ""
		}
	}
	srcID := nodegraphwire.SessionNodeID(machine, session)
	if todoID == "" {
		return deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnWorksOn})
	}
	dstID := nodegraphwire.TodoNodeID(todoID)
	if _, err := tx.Exec(ctx, `DELETE FROM connections WHERE src_node_id = $1 AND kind = $2 AND dst_node_id <> $3`,
		srcID.String(), string(nodegraphwire.ConnWorksOn), dstID.String()); err != nil {
		return err
	}
	meta, _ := json.Marshal(map[string]string{"label": label})
	_, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
		Src:    srcID,
		Dst:    dstID,
		Kind:   nodegraphwire.ConnWorksOn,
		Source: nodegraphwire.SourceRuntime,
		Meta:   meta,
	})
	return err
}

func syncProjectGraphTx(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) error {
	state := nodegraphwire.StateActive
	if p.Status == "archived" || p.Status == "merged" {
		state = nodegraphwire.StateTerminal
	} else if p.Status == "paused" {
		state = nodegraphwire.StateHibernated
	}
	if _, err := upsertGraphNodeTx(ctx, tx, nodegraphwire.Node{
		ID:        nodegraphwire.ProjectNodeID(string(p.ID)),
		Kind:      nodegraphwire.KindProject,
		State:     state,
		Labels:    map[string]string{"node_key": p.NodeKey, "status": p.Status, "name": p.Name},
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
	}); err != nil {
		return err
	}
	if p.NodeKey == "" {
		return nil
	}
	pn := projectNodeKey(p.NodeKey)
	dst := nodegraphwire.SessionNodeID(pn.MachineID, pn.SessionID)
	if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages}); err != nil {
		return err
	}
	dirID := p.MasterDirectionID.String()
	if dirID == "" {
		return nil
	}
	var resumeHandle, runtimeMachine string
	err := tx.QueryRow(ctx, `SELECT resume_handle, runtime_machine FROM session_tree_nodes WHERE machine_id = $1 AND session_id = $2`,
		pn.MachineID, pn.SessionID).Scan(&resumeHandle, &runtimeMachine)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	handle := cmp.Or(resumeHandle, dirID)
	rm := cmp.Or(runtimeMachine, pn.MachineID)
	meta, _ := json.Marshal(map[string]string{"project_id": string(p.ID), "direction_id": dirID})
	_, err = putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
		Src:       nodegraphwire.SessionNodeID(rm, handle),
		Dst:       dst,
		Kind:      nodegraphwire.ConnManages,
		Perms:     []nodegraphwire.Perm{nodegraphwire.PermManage, nodegraphwire.PermRead, nodegraphwire.PermMessage},
		Source:    nodegraphwire.SourceExplicitBinding,
		Meta:      meta,
		Revision:  max(1, p.Revision),
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
	})
	return err
}

func syncProjectAttachmentGraphTx(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment, key sessiontree.NodeKey) error {
	if a.SubjectKind == "session" {
		if key.MachineID == "" || key.SessionID == "" {
			return nil
		}
		src := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
		if a.State != "assigned" && a.State != "held_out" {
			return deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo})
		}
		dst := nodegraphwire.ExternalNodeID()
		if a.State == "assigned" {
			var pm, ps string
			err := tx.QueryRow(ctx, `SELECT node_machine, node_session FROM session_tree_projects WHERE id = $1`, a.ProjectID).Scan(&pm, &ps)
			if err == nil && ps != "" {
				dst = nodegraphwire.SessionNodeID(pm, ps)
			} else if errors.Is(err, pgx.ErrNoRows) {
				dst = nodegraphwire.ProjectNodeID(string(a.ProjectID))
			} else if err != nil {
				return err
			}
		}
		srcKind := nodegraphwire.EdgeSource(a.Source)
		if a.Locked {
			srcKind = nodegraphwire.SourceOwnerLock
		}
		meta, _ := json.Marshal(a)
		_, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
			Src:       src,
			Dst:       dst,
			Kind:      nodegraphwire.ConnBelongsTo,
			Source:    srcKind,
			Locked:    a.Locked,
			Meta:      meta,
			UpdatedAt: a.UpdatedAt,
		})
		return err
	}
	var src nodegraphwire.NodeID
	switch a.SubjectKind {
	case "todo":
		src = nodegraphwire.TodoNodeID(string(a.SubjectID))
	case "inbox_item":
		src = nodegraphwire.InboxItemNodeID(string(a.SubjectID))
	default:
		return nil
	}
	if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnAttachedTo}); err != nil {
		return err
	}
	if a.State != "assigned" || a.ProjectID == "" {
		return nil
	}
	srcKind := nodegraphwire.EdgeSource(a.Source)
	if a.Locked {
		srcKind = nodegraphwire.SourceOwnerLock
	}
	meta, _ := json.Marshal(a)
	_, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
		Src:       src,
		Dst:       nodegraphwire.ProjectNodeID(string(a.ProjectID)),
		Kind:      nodegraphwire.ConnAttachedTo,
		Source:    srcKind,
		Locked:    a.Locked,
		Meta:      meta,
		UpdatedAt: a.UpdatedAt,
	})
	return err
}

func taskLinkGraphEdge(link TaskLinkRow) (nodegraphwire.Connection, bool) {
	if link.State == "rejected" || link.TaskID == "" || link.ExternalRef == "" {
		return nodegraphwire.Connection{}, false
	}
	if link.Kind == sessionTreeTodoLinkKind {
		if link.Role == TaskLinkDelivery() && (link.State != "confirmed" || bindingReleased(link.MetaJSON)) {
			return nodegraphwire.Connection{}, false
		}
		m, s, ok := strings.Cut(link.ExternalRef, "/")
		if !ok || m == "" || s == "" {
			return nodegraphwire.Connection{}, false
		}
		src, dst := nodegraphwire.TodoNodeID(link.TaskID), nodegraphwire.SessionNodeID(m, s)
		kind := nodegraphwire.ConnAttachedTo
		if link.Role == TaskLinkDelivery() {
			src, dst = dst, src
			kind = nodegraphwire.ConnWorksOn
		}
		meta, _ := json.Marshal(map[string]string{"link_id": link.ID, "role": link.Role.name, "label": link.Label})
		return nodegraphwire.Connection{
			Src:       src,
			Dst:       dst,
			Kind:      kind,
			Source:    nodegraphwire.SourceRuntime,
			Meta:      meta,
			CreatedAt: link.CreatedAt,
			UpdatedAt: link.UpdatedAt,
		}, true
	}
	meta, _ := json.Marshal(map[string]string{"link_id": link.ID, "kind": link.Kind, "role": link.Role.name, "label": link.Label, "url": link.URL})
	return nodegraphwire.Connection{
		Src:       nodegraphwire.TodoNodeID(link.TaskID),
		Dst:       nodegraphwire.ChannelNodeID(link.Kind, link.ExternalRef),
		Kind:      nodegraphwire.ConnAttachedTo,
		Source:    nodegraphwire.SourceRuntime,
		Meta:      meta,
		CreatedAt: link.CreatedAt,
		UpdatedAt: link.UpdatedAt,
	}, true
}

func syncTaskLinkGraphTx(ctx context.Context, exec dbExec, link TaskLinkRow) error {
	conn, ok := taskLinkGraphEdge(link)
	if !ok {
		return deleteTaskLinkGraphTx(ctx, exec, link)
	}
	if link.Kind == sessionTreeTodoLinkKind {
		// Changing a role changes the edge's direction and kind. Retire the old
		// shape while keeping an unchanged current edge's identity and revision.
		if err := deleteSessionLinkGraphExceptTx(ctx, exec, link, conn.Kind); err != nil {
			return err
		}
	}
	_, err := putGraphConnectionTx(ctx, exec, conn)
	return err
}

func deleteTaskLinkGraphTx(ctx context.Context, exec dbExec, link TaskLinkRow) error {
	if link.Kind == sessionTreeTodoLinkKind {
		return deleteSessionLinkGraphExceptTx(ctx, exec, link, "")
	}
	// Resolve the endpoints even when removing a rejected link's former connection.
	link.State = "confirmed"
	conn, ok := taskLinkGraphEdge(link)
	if !ok {
		return nil
	}
	return deleteGraphConnectionsTx(ctx, exec, nodegraphwire.ConnFilter{
		Src:  &conn.Src,
		Dst:  &conn.Dst,
		Kind: conn.Kind,
	})
}

func deleteSessionLinkGraphExceptTx(ctx context.Context, exec dbExec, link TaskLinkRow, keep nodegraphwire.ConnectionKind) error {
	machine, session, ok := strings.Cut(link.ExternalRef, "/")
	if !ok || machine == "" || session == "" || link.TaskID == "" {
		return nil
	}
	_, err := exec.Exec(ctx, `DELETE FROM connections WHERE kind <> $3 AND (
        (kind = 'works_on' AND src_node_id = $1 AND dst_node_id = $2) OR
        (kind = 'attached_to' AND src_node_id = $2 AND dst_node_id = $1))`,
		nodegraphwire.SessionNodeID(machine, session).String(), nodegraphwire.TodoNodeID(link.TaskID).String(), string(keep))
	return err
}

func syncProjectRootLabelTx(ctx context.Context, tx pgx.Tx, root sessiontree.NodeKey) error {
	if _, err := tx.Exec(ctx, `UPDATE nodes
		SET labels = labels - 'role' - 'hidden_in_tree', updated_at = $2, revision = revision + 1
		WHERE labels->>'role' = 'project_root' AND node_id <> $1`,
		nodegraphwire.SessionNodeID(root.MachineID, root.SessionID).String(), graphSystemTime()); err != nil {
		return err
	}
	n, err := sessionTreeNodeTx(ctx, tx, root)
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncSessionTreeGraphNodeTx(ctx, tx, n)
}

func syncSubtreeGraphNodesTx(ctx context.Context, tx pgx.Tx, nodes []proto.SessionTreeNode) error {
	slices.SortFunc(nodes, func(a, b proto.SessionTreeNode) int {
		return cmp.Compare(a.Depth, b.Depth)
	})
	for _, n := range nodes {
		if err := syncSessionTreeGraphNodeTx(ctx, tx, n); err != nil {
			return err
		}
	}
	return nil
}

// GraphGrantEdges reads the connections of one authority chain from a single snapshot.
func (s *NodeGraphStore) GraphGrantEdges(ctx context.Context, ids []nodegraphwire.ConnectionID) ([]nodegraphwire.Connection, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+graphEdgeColumns+` FROM connections WHERE id = ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (nodegraphwire.Connection, error) {
		edge, _, err := scanGraphConnRow(row)
		return edge, err
	})
}
