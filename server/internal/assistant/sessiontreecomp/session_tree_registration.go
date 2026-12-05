package sessiontreecomp

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const sessionTreeBackfillMarker = "project_tree.observed_sessions_sorted"

func (c *Component) backfillSessionTreeOnStartup(ctx context.Context) {
	for ctx.Err() == nil {
		if err := c.backfillSessionTree(ctx); err != nil && ctx.Err() == nil {
			c.host.Logf("assistant: backfill session tree: %v", err)
		} else {
			return
		}
		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *Component) backfillSessionTree(ctx context.Context) error {
	if st := c.host.Store(); st != nil {
		var done bool
		if _, err := st.Setting(ctx, sessionTreeBackfillMarker, &done); err != nil || done {
			return err
		}
	}
	known := make(map[sessiontree.NodeKey]proto.Session)
	add := func(row proto.Session) {
		row.MachineID, _ = c.host.ResolvePhysicalMachine(row.MachineID)
		if row.SessionID != "" && !row.IsDeleted() {
			key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
			old := known[key]
			row.Cwd = cmp.Or(row.Cwd, old.Cwd)
			row.Title = cmp.Or(row.Title, old.Title)
			if row.UpdatedAt.Before(old.UpdatedAt) {
				row.UpdatedAt = old.UpdatedAt
			}
			if row.ParentSessionID == "" && old.ParentSessionID != "" {
				row.ParentSessionID = old.ParentSessionID
				row.SetSubagentProvenance(old.ParentMachineID(), old.A2ATaskID(), old.SubagentOrigin())
			}
			known[key] = row
		}
	}
	projectSessions, err := c.host.KnownProjectSessions(ctx)
	if err != nil {
		return err
	}
	for _, row := range projectSessions {
		add(row)
	}
	archived, err := c.host.ArchiveSessions(ctx)
	if err != nil {
		return err
	}
	for _, row := range archived {
		add(row)
	}
	for _, mid := range c.host.FleetMachineIDs() {
		for _, row := range c.host.NodeSessions(mid) {
			row.MachineID = mid
			add(row)
		}
	}
	for _, row := range c.host.ProjectLiveSessions(nil, false) {
		add(row)
	}
	if err := c.registerSessionTreeRows(ctx, slices.Collect(maps.Values(known))); err != nil {
		return err
	}
	// Registration only places nodes on their recorded edges. Filing existing
	// sessions by the ruleset is an explicit owner action (sort-all), which
	// can be previewed with dry_run first.
	if st := c.host.Store(); st != nil {
		return st.PutSetting(ctx, sessionTreeBackfillMarker, true)
	}
	return nil
}

// sessionRegistrationParents is the only inferred-edge ordering. Explicit
// persisted edges win before this is called. Prefer the direct herdr parent
// and native subagent provenance, then the fleet's durable A2A, dispatch and
// task-spawn link, then the projection's flattened parent and the supervisor.
func sessionRegistrationParents(row proto.Session, parentLink, supervisor sessiontree.NodeKey) []sessiontree.NodeKey {
	direct := row
	direct.Hierarchy = nil
	direct.SetParentAgentID(row.ParentAgentID())
	direct.SetSubagentProvenance(row.ParentMachineID(), row.A2ATaskID(), row.SubagentOrigin())
	parents := sessiontree.LiveParentCandidates(direct)
	if parentLink.SessionID != "" {
		parents = append(parents, sessiontree.NodeKey{
			MachineID: cmp.Or(parentLink.MachineID, row.MachineID), SessionID: parentLink.SessionID,
		})
	}
	if id := row.AskingParentSessionID(); id != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.ParentMachineID(), row.MachineID), SessionID: id})
	}
	if id := row.FoldedUnder(); id != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.FoldedUnderMachineID(), row.MachineID), SessionID: id})
	}
	if row.RootSessionID != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.ParentMachineID(), row.MachineID), SessionID: row.RootSessionID})
	}
	if supervisor.SessionID != "" {
		parents = append(parents, supervisor)
	}
	return parents
}

// registerSessionTreeRows registers parents before children. Unknown references
// stay at Main's Unsorted position until an explicit parent becomes available.
func (c *Component) registerSessionTreeRows(ctx context.Context, rows []proto.Session) error {
	if len(rows) == 0 {
		return nil
	}
	if err := c.host.InitializeProjectTree(ctx); err != nil {
		return err
	}
	root, err := c.host.ProjectTreeRoot(ctx)
	if err != nil {
		return err
	}
	inventory := make(map[sessiontree.NodeKey]proto.Session, len(rows))
	ids := make(map[string][]string)
	for _, row := range rows {
		row.MachineID, _ = c.host.ResolvePhysicalMachine(row.MachineID)
		key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
		if !db.ValidFilingNodeKey(key) || row.IsDeleted() || key == root {
			continue
		}
		inventory[key] = row
		ids[key.MachineID] = append(ids[key.MachineID], key.SessionID)
	}
	for machine, sessions := range ids {
		for batch := range slices.Chunk(sessions, projectSortBatch) {
			c.host.EnsureSubagentsChecked(ctx, machine, batch)
		}
	}
	supervisors, err := c.sessionRegistrationSupervisors(ctx, inventory, root)
	if err != nil {
		return err
	}
	links := c.host.SubagentParentLinks(slices.Collect(maps.Keys(inventory)))

	visiting := make(map[sessiontree.NodeKey]bool)
	resolved := make(map[sessiontree.NodeKey]*proto.SessionTreeNode)
	changed := false
	defer func() {
		if changed {
			c.broadcastSessionTreeChanged(ctx)
		}
	}()
	var register func(sessiontree.NodeKey) (*proto.SessionTreeNode, error)
	register = func(key sessiontree.NodeKey) (*proto.SessionTreeNode, error) {
		if visiting[key] {
			return nil, nil
		}
		if node, known := resolved[key]; known {
			return node, nil
		}
		node, err := c.host.ProjectSessionNode(ctx, key.MachineID, key.SessionID)
		if err != nil {
			return nil, err
		}
		row, seen := inventory[key]
		if !seen || node != nil && (!node.Observed || sessiontree.KeyOf(*node) != key ||
			node.ParentMachineID != root.MachineID || node.ParentSessionID != root.SessionID) {
			resolved[key] = node
			return node, nil
		}
		visiting[key] = true
		defer delete(visiting, key)
		parent := root
		for _, candidate := range sessionRegistrationParents(row, links[key], supervisors[key]) {
			candidate.MachineID, _ = c.host.ResolvePhysicalMachine(candidate.MachineID)
			if candidate == key {
				continue
			}
			n, err := register(candidate)
			if err != nil {
				return nil, err
			}
			if n != nil && sessiontree.KeyOf(*n) != key && n.Depth < sessiontree.HardMaxDepth {
				parent = sessiontree.KeyOf(*n)
				break
			}
		}
		if node == nil || parent != root {
			wrote, err := c.host.RegisterObservedSession(ctx, row, parent)
			if errors.Is(err, sessiontree.ErrCycleDetected) || errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
				wrote, err = c.host.RegisterObservedSession(ctx, row, root)
			}
			if err != nil {
				return nil, err
			}
			changed = changed || wrote
			node, err = c.host.ProjectSessionNode(ctx, key.MachineID, key.SessionID)
			if err != nil {
				return nil, err
			}
		}
		resolved[key] = node
		return node, nil
	}
	keys := slices.Collect(maps.Keys(inventory))
	slices.SortFunc(keys, func(a, b sessiontree.NodeKey) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	for _, key := range keys {
		if _, err := register(key); err != nil {
			return err
		}
	}
	return nil
}

func (c *Component) sessionRegistrationSupervisors(ctx context.Context, rows map[sessiontree.NodeKey]proto.Session, root sessiontree.NodeKey) (map[sessiontree.NodeKey]sessiontree.NodeKey, error) {
	workers, err := c.host.SessionWorkerSupervisors(ctx, slices.Collect(maps.Keys(rows)))
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]sessiontree.NodeKey, len(workers))
	if len(workers) == 0 {
		return out, nil
	}
	projectManagers, err := c.host.ProjectManagerNodeKeys(ctx)
	if err != nil {
		return nil, err
	}
	directionMachines := c.host.DirectionMachines(ctx)
	for key, id := range workers {
		switch {
		case id == root.SessionID:
			out[key] = root
		case projectManagers[id].SessionID != "":
			out[key] = projectManagers[id]
		case directionMachines[id] != "":
			out[key] = sessiontree.NodeKey{MachineID: directionMachines[id], SessionID: id}
		default:
			// A ledger stores the supervisor's ID. A unique exact ID in the
			// inventory resolves it without guessing a machine.
			var parent sessiontree.NodeKey
			for candidate := range rows {
				if candidate.SessionID == id {
					if parent.SessionID != "" {
						parent = sessiontree.NodeKey{}
						break
					}
					parent = candidate
				}
			}
			if parent.SessionID != "" {
				out[key] = parent
			}
		}
	}
	return out, nil
}
