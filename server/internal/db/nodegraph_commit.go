package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	wire "github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// CommitGraph checks the caller's snapshot and persists the transition and its outbox together.
func (s *NodeGraphStore) CommitGraph(ctx context.Context, req wire.CommitRequest, now time.Time) (wire.CommitReceipt, error) {
	receipt := wire.CommitReceipt{ID: req.ID, CommittedAt: now}
	if receipt.ID == "" {
		receipt.ID = wire.CommitID(rand.Text())
	}
	opts := pgx.TxOptions{}
	if len(req.CheckNodes)+len(req.CheckEdges) > 0 {
		// Row locks alone cannot protect a check for a missing node or edge.
		opts.IsoLevel = pgx.Serializable
	}
	err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		if err := checkGraphVersions(ctx, tx, req); err != nil {
			return err
		}
		if req.Ack != nil {
			if err := ackGraphSignal(ctx, tx, *req.Ack, now); err != nil {
				return err
			}
		}
		nodePositions := make(map[wire.NodeID]int, len(req.PutNodes))
		edgePositions := make(map[wire.ConnectionID]int, len(req.PutEdges))
		for _, n := range req.PutNodes {
			n.UpdatedAt = now
			saved, err := putCommitNode(ctx, tx, n, now)
			if err != nil {
				return err
			}
			receipt.Nodes = recordGraphVersion(receipt.Nodes, nodePositions, saved.ID, wire.NodeCheck{ID: saved.ID, MustExist: true, ExpectedRevision: &saved.Revision})
		}
		for _, edge := range req.PutEdges {
			edge.UpdatedAt = now
			saved, err := putGraphConnectionAt(ctx, tx, edge, now)
			if err != nil {
				return err
			}
			receipt.Edges = recordGraphVersion(receipt.Edges, edgePositions, saved.ID, graphEdgeVersion(saved))
		}
		for _, id := range req.BumpEpoch {
			saved, ok, err := scanGraphConnRow(tx.QueryRow(ctx, `UPDATE connections
				SET epoch = epoch + 1, revision = revision + 1, updated_at = $2
				WHERE id = $1 RETURNING `+graphEdgeColumns, id, now))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: edge %s", wire.ErrNotFound, id)
			}
			receipt.Edges = recordGraphVersion(receipt.Edges, edgePositions, saved.ID, graphEdgeVersion(saved))
		}
		for _, id := range req.RemoveEdges {
			if _, err := tx.Exec(ctx, `DELETE FROM connections WHERE id = $1`, id); err != nil {
				return err
			}
			receipt.Edges = recordGraphVersion(receipt.Edges, edgePositions, id, wire.EdgeCheck{ID: id})
		}
		for _, signal := range req.Signals {
			id, err := enqueueGraphSignal(ctx, tx, signal, now)
			if err != nil {
				return err
			}
			receipt.Signals = append(receipt.Signals, id)
		}
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch {
			case pgErr.Code == "23505" && pgErr.ConstraintName == "nodegraph_signals_pkey":
				err = fmt.Errorf("%w: %w", wire.ErrDuplicateSignal, err)
			case pgErr.Code == "40001" || pgErr.Code == "40P01" || pgErr.Code == "23505":
				err = fmt.Errorf("%w: %w", wire.ErrConflict, err)
			}
		}
		return wire.CommitReceipt{}, err
	}
	return receipt, nil
}

// Keep the final version of each touched entity in first-touch order.
func recordGraphVersion[K comparable, V any](versions []V, positions map[K]int, key K, v V) []V {
	if pos, exists := positions[key]; exists {
		versions[pos] = v
		return versions
	}
	positions[key] = len(versions)
	return append(versions, v)
}

func graphEdgeVersion(e wire.Connection) wire.EdgeCheck {
	epoch := wire.Epoch(e.Epoch)
	return wire.EdgeCheck{ID: e.ID, Src: e.Src, Dst: e.Dst, Kind: e.Kind, MustExist: true,
		ExpectedRevision: &e.Revision, ExpectedEpoch: &epoch}
}

func checkGraphVersions(ctx context.Context, tx pgx.Tx, req wire.CommitRequest) error {
	for _, check := range req.CheckNodes {
		var revision int64
		err := tx.QueryRow(ctx, `SELECT revision FROM nodes WHERE node_id = $1 FOR UPDATE`, check.ID.String()).Scan(&revision)
		if err := checkGraphRevision(err, revision, check.ExpectedRevision, check.MustExist); err != nil {
			return fmt.Errorf("node %s: %w", check.ID, err)
		}
	}
	for _, check := range req.CheckEdges {
		var row pgx.Row
		if check.ID != "" {
			row = tx.QueryRow(ctx, `SELECT revision, epoch FROM connections WHERE id = $1 FOR UPDATE`, check.ID)
		} else {
			row = tx.QueryRow(ctx, `SELECT revision, epoch FROM connections
				WHERE src_node_id = $1 AND dst_node_id = $2 AND kind = $3 FOR UPDATE`, check.Src.String(), check.Dst.String(), check.Kind)
		}
		var revision int64
		var epoch wire.Epoch
		err := row.Scan(&revision, &epoch)
		if err := checkGraphRevision(err, revision, check.ExpectedRevision, check.MustExist || check.ExpectedEpoch != nil); err != nil {
			return fmt.Errorf("edge %s: %w", check.ID, err)
		}
		if check.ExpectedEpoch != nil && epoch != *check.ExpectedEpoch {
			return fmt.Errorf("%w: edge %s epoch %d", wire.ErrFenced, check.ID, epoch)
		}
	}
	return nil
}

func checkGraphRevision(err error, revision int64, expected *int64, mustExist bool) error {
	if errors.Is(err, pgx.ErrNoRows) {
		if !mustExist && expected == nil {
			return nil
		}
		return wire.ErrConflict
	}
	if err != nil {
		return err
	}
	if (!mustExist && expected == nil) || (expected != nil && revision != *expected) {
		return wire.ErrConflict
	}
	return nil
}

// Indexed sessions hydrate their metadata from session_tree_nodes. Write that
// source in this transaction so a committed lifecycle change survives the next read.
func putCommitNode(ctx context.Context, tx pgx.Tx, n wire.Node, now time.Time) (wire.Node, error) {
	next, isTree := sessionTreeNodeFromGraphNode(n)
	if !isTree || n.ID.Kind != wire.KindSession {
		return upsertGraphNodeAt(ctx, tx, n, now)
	}
	if n.ID != wire.SessionNodeID(next.MachineID, next.SessionID) {
		return wire.Node{}, fmt.Errorf("nodegraph: session metadata belongs to a different node")
	}
	cur, err := lockSessionTreeNode(ctx, tx, next.MachineID, next.SessionID)
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		return upsertGraphNodeAt(ctx, tx, n, now)
	}
	if err != nil {
		return wire.Node{}, err
	}
	patch := runtimePatchFromSessionNode(next)
	// RuntimeMachine is a private tree field and is omitted from graph JSON.
	patch.RuntimeMachine = nil
	next, err = sessiontree.ApplyRuntimePatch(cur, patch, now)
	if err != nil {
		return wire.Node{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE session_tree_nodes
		SET state=$3, workspace_dirty=$4, artifact_summary=$5,
		    hibernated=$6, hibernating=$7, hibernated_at=$8, resume_handle=$9,
		    retry_count=$10, retry_after=$11, retry_anchor=$12,
		    last_error=$13, last_error_kind=$14, final_failure_notified=$15,
		    handover_artifact=$16, handover_pending=$17, handover_count=$18,
		    predecessor_ref=$19, successor_ref=$20, updated_at=$21
		WHERE machine_id=$1 AND session_id=$2 AND updated_at=$22`, next.MachineID, next.SessionID,
		next.State, next.Workspace.Dirty, next.ArtifactSummary,
		next.Hibernated, next.Hibernating, nullableTime(next.HibernatedAt), next.ResumeHandle,
		next.RetryCount, nullableTime(next.RetryAfter), next.RetryAnchor,
		next.LastError, next.LastErrorKind, next.FinalFailureNotified,
		next.HandoverArtifact, next.HandoverPending, next.HandoverCount,
		next.PredecessorRef, next.SuccessorRef, now, cur.UpdatedAt)
	if err != nil {
		return wire.Node{}, err
	}
	if tag.RowsAffected() != 1 {
		return wire.Node{}, wire.ErrConflict
	}
	if err := moveSessionTreeBrief(ctx, tx, cur, next.ResumeHandle); err != nil {
		return wire.Node{}, err
	}
	// The session table remains authoritative. Other nodes keep their payload in nodes.meta.
	n.Meta = nil
	return upsertGraphNodeAt(ctx, tx, n, now)
}

// sessionTreeNodeFromGraphNode is nodegraph.SessionTreeNodeFromGraphNode: the session tree node a graph Node's Meta
// carries. It is repeated here so internal/db, which the hub's program links, does not link the graph kernel
// (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager).
func sessionTreeNodeFromGraphNode(n wire.Node) (proto.SessionTreeNode, bool) {
	if len(n.Meta) == 0 {
		return proto.SessionTreeNode{}, false
	}
	var out proto.SessionTreeNode
	if err := json.Unmarshal(n.Meta, &out); err != nil || out.SessionID == "" {
		return proto.SessionTreeNode{}, false
	}
	return out, true
}

// runtimePatchFromSessionNode is nodegraph.RuntimePatchFromSessionNode (repeated for the same reason): the lifecycle
// fields a graph writer can update on a tree node.
func runtimePatchFromSessionNode(node proto.SessionTreeNode) proto.SessionTreeRuntimePatch {
	return proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, State: &node.State,
		Dirty: &node.Workspace.Dirty, ArtifactSummary: &node.ArtifactSummary,
		Hibernated: &node.Hibernated, Hibernating: &node.Hibernating, HibernatedAt: &node.HibernatedAt,
		ResumeHandle: &node.ResumeHandle, RuntimeMachine: &node.RuntimeMachine,
		RetryCount: &node.RetryCount, RetryAfter: &node.RetryAfter, RetryAnchor: &node.RetryAnchor,
		LastError: &node.LastError, LastErrorKind: &node.LastErrorKind,
		FinalFailureNotified: &node.FinalFailureNotified, HandoverArtifact: &node.HandoverArtifact,
		HandoverPending: &node.HandoverPending, HandoverCount: &node.HandoverCount,
		PredecessorRef: &node.PredecessorRef, SuccessorRef: &node.SuccessorRef,
	}
}
