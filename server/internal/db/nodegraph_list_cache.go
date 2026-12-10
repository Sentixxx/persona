package db

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type graphListCache struct {
	mu    sync.Mutex
	entry *graphListEntry
}

// A published entry is immutable, so readers can copy results outside the lock.
type graphListEntry struct {
	fingerprint graphListFingerprint
	nodes       []nodegraphwire.Node
	fields      []graphListFilterFields
}

// graphListFingerprint changes whenever any row version of either table changes: every insert or update writes a
// tuple with a new (ctid, xmin), and deletes change the count. Summing 64-bit hashes of those pairs, rather than the
// raw xmin values, keeps two concurrent updates from cancelling out (versions 100+103 replaced by 101+102).
type graphListFingerprint struct {
	nodes, nodeHash         string
	treeNodes, treeNodeHash string
}

func readGraphListFingerprint(ctx context.Context, q dbExec) (graphListFingerprint, error) {
	var f graphListFingerprint
	err := q.QueryRow(ctx, `SELECT
		(SELECT count(*)::text FROM nodes),
		(SELECT coalesce(sum(hashtextextended(ctid::text || ':' || xmin::text, 0)), 0)::text FROM nodes),
		(SELECT count(*)::text FROM session_tree_nodes),
		(SELECT coalesce(sum(hashtextextended(ctid::text || ':' || xmin::text, 0)), 0)::text FROM session_tree_nodes)`).
		Scan(&f.nodes, &f.nodeHash, &f.treeNodes, &f.treeNodeHash)
	return f, err
}

func (c *graphListCache) load(ctx context.Context, pool *guardedPool) (*graphListEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry != nil {
		f, err := readGraphListFingerprint(ctx, pool)
		if err != nil {
			return nil, err
		}
		if f == c.entry.fingerprint {
			return c.entry, nil
		}
	}

	// Read the fingerprint and both tables from one snapshot. A row inserted and deleted between
	// separate reads could otherwise be cached under the fingerprint from before the insert.
	next := &graphListEntry{}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		next.fingerprint, err = readGraphListFingerprint(ctx, tx)
		if err != nil {
			return err
		}
		next.nodes, err = queryGraphNodes(ctx, tx, nodegraphwire.NodeFilter{}, &next.fields)
		if err != nil {
			return err
		}
		return hydrateGraphSessionTreeMeta(ctx, tx, next.nodes, true)
	})
	if err != nil {
		return nil, err
	}
	c.entry = next
	return next, nil
}

type graphListFilterFields struct {
	scope      nodegraphwire.ScopeID // The SQL scope column can differ from the scope parsed from node_id.
	nullLabels map[string]struct{}
}

func graphListNullLabels(raw []byte) (map[string]struct{}, error) {
	// Unmarshaling into map[string]string turns a JSON null value into an empty string.
	if !bytes.Contains(raw, []byte("null")) {
		return nil, nil
	}
	var labels map[string]*string
	if err := json.Unmarshal(raw, &labels); err != nil {
		return nil, err
	}
	var nulls map[string]struct{}
	for key, value := range labels {
		if value == nil {
			if nulls == nil {
				nulls = make(map[string]struct{})
			}
			nulls[key] = struct{}{}
		}
	}
	return nulls, nil
}

func (f graphListFilterFields) matches(n nodegraphwire.Node, filter nodegraphwire.NodeFilter) bool {
	if filter.Kind != "" && n.Kind != filter.Kind || filter.Scope != "" && f.scope != filter.Scope {
		return false
	}
	for key, value := range filter.Labels {
		label, present := n.Labels[key]
		_, isNull := f.nullLabels[key]
		if !present || label != value || isNull {
			return false
		}
	}
	return true
}

func (e *graphListEntry) list(filter nodegraphwire.NodeFilter) []nodegraphwire.Node {
	var out []nodegraphwire.Node
	if len(e.nodes) > 0 && filter.Kind == "" && filter.Scope == "" && len(filter.Labels) == 0 {
		out = make([]nodegraphwire.Node, 0, len(e.nodes))
	}
	for i, node := range e.nodes {
		if e.fields[i].matches(node, filter) {
			node.Labels = maps.Clone(node.Labels)
			node.Meta = slices.Clone(node.Meta)
			out = append(out, node)
		}
	}
	return out
}
