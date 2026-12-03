package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const sessionTreeBackfillMarker = "project_tree.observed_sessions_sorted"

func (s *Service) backfillSessionTreeOnStartup(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.backfillSessionTree(ctx); err != nil && ctx.Err() == nil {
			s.logf("assistant: backfill session tree: %v", err)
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

func (s *Service) backfillSessionTree(ctx context.Context) error {
	if st := s.store(); st != nil {
		var done bool
		if _, err := st.Setting(ctx, sessionTreeBackfillMarker, &done); err != nil || done {
			return err
		}
	}
	known := make(map[sessiontree.NodeKey]proto.Session)
	add := func(row proto.Session) {
		row.MachineID, _ = s.resolvePhysicalMachine(row.MachineID)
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
	if st, ok := s.projectStore().(interface {
		KnownProjectSessions(context.Context, [2]string, int) ([]proto.Session, error)
	}); ok {
		for after := ([2]string{}); ; {
			page, err := st.KnownProjectSessions(ctx, after, projectSortBatch)
			if err != nil {
				return err
			}
			for _, row := range page {
				add(row)
			}
			if len(page) < projectSortBatch {
				break
			}
			last := page[len(page)-1]
			after = [2]string{last.MachineID, last.SessionID}
		}
	}
	for after := ""; ; {
		ids, err := s.projectStore().ProjectSubjectIDs(ctx, "session", after, projectSortBatch)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var ref [2]string
			if err := json.Unmarshal([]byte(id), &ref); err != nil {
				return err
			}
			key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
			if _, found := known[key]; !found {
				add(proto.Session{MachineID: ref[0], SessionID: ref[1]})
			}
		}
		if len(ids) < projectSortBatch {
			break
		}
		after = ids[len(ids)-1]
	}

	if st := s.store(); st != nil {
		var archive map[string]agentArchive
		if _, err := st.Setting(ctx, agentArchivesKey, &archive); err != nil {
			return err
		}
		for _, record := range archive {
			add(archiveRow(record))
		}
	}
	for _, machine := range s.fleetMachines() {
		for _, row := range s.nodeSessions(machine.ID) {
			row.MachineID = machine.ID
			add(row)
		}
	}
	for _, row := range s.projectLiveSessions(nil, false) {
		add(row)
	}
	if err := s.registerSessionTreeRows(ctx, slices.Collect(maps.Values(known))); err != nil {
		return err
	}
	// Registration only places nodes on their recorded edges. Filing existing
	// sessions by the ruleset is an explicit owner action (sort-all), which
	// can be previewed with dry_run first.
	if st := s.store(); st != nil {
		return st.PutSetting(ctx, sessionTreeBackfillMarker, true)
	}
	return nil
}

// sessionRegistrationParents is the only inferred-edge ordering. Explicit
// persisted edges win before this is called. Prefer the direct herdr parent
// and native subagent provenance, then the fleet's durable A2A, dispatch and
// task-spawn link, then the projection's flattened parent and the supervisor.
func sessionRegistrationParents(row proto.Session, link subagentLink, supervisor sessiontree.NodeKey) []sessiontree.NodeKey {
	direct := row
	direct.Hierarchy = nil
	direct.SetParentAgentID(row.ParentAgentID())
	direct.SetSubagentProvenance(row.ParentMachineID(), row.A2ATaskID(), row.SubagentOrigin())
	parents := sessiontree.LiveParentCandidates(direct)
	if link.ParentSession != "" {
		parents = append(parents, sessiontree.NodeKey{
			MachineID: cmp.Or(link.ParentMachine, row.MachineID), SessionID: link.ParentSession,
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
func (s *Service) registerSessionTreeRows(ctx context.Context, rows []proto.Session) error {
	if len(rows) == 0 {
		return nil
	}
	if err := s.initializeProjectTree(ctx); err != nil {
		return err
	}
	store := s.projectStore()
	root, err := store.ProjectTreeRoot(ctx)
	if err != nil {
		return err
	}
	inventory := make(map[sessiontree.NodeKey]proto.Session, len(rows))
	ids := make(map[string][]string)
	for _, row := range rows {
		row.MachineID, _ = s.resolvePhysicalMachine(row.MachineID)
		key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
		if !db.ValidFilingNodeKey(key) || row.IsDeleted() || key == root {
			continue
		}
		inventory[key] = row
		ids[key.MachineID] = append(ids[key.MachineID], key.SessionID)
	}
	for machine, sessions := range ids {
		for batch := range slices.Chunk(sessions, projectSortBatch) {
			s.ensureSubagentsChecked(ctx, machine, batch)
		}
	}
	supervisors, err := s.sessionRegistrationSupervisors(ctx, inventory, root)
	if err != nil {
		return err
	}
	f := &s.fleet
	f.subagentsMu.RLock()
	links := make(map[sessiontree.NodeKey]subagentLink, len(inventory))
	for key := range inventory {
		links[key] = f.subagents[[2]string{key.MachineID, key.SessionID}]
	}
	f.subagentsMu.RUnlock()

	visiting := make(map[sessiontree.NodeKey]bool)
	resolved := make(map[sessiontree.NodeKey]*proto.SessionTreeNode)
	changed := false
	defer func() {
		if changed {
			s.broadcastSessionTreeChanged(ctx)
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
		node, err := s.projectSessionNode(ctx, key.MachineID, key.SessionID)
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
			candidate.MachineID, _ = s.resolvePhysicalMachine(candidate.MachineID)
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
			wrote, err := store.RegisterObservedSession(ctx, row, parent)
			if errors.Is(err, sessiontree.ErrCycleDetected) || errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
				wrote, err = store.RegisterObservedSession(ctx, row, root)
			}
			if err != nil {
				return nil, err
			}
			changed = changed || wrote
			node, err = s.projectSessionNode(ctx, key.MachineID, key.SessionID)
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

func (s *Service) sessionRegistrationSupervisors(ctx context.Context, rows map[sessiontree.NodeKey]proto.Session, root sessiontree.NodeKey) (map[sessiontree.NodeKey]sessiontree.NodeKey, error) {
	workers := make(map[sessiontree.NodeKey]string)
	if st, ok := s.projectStore().(interface {
		ProjectWorkerSupervisors(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error)
	}); ok {
		for batch := range slices.Chunk(slices.Collect(maps.Keys(rows)), projectSortBatch) {
			more, err := st.ProjectWorkerSupervisors(ctx, batch)
			if err != nil {
				return nil, err
			}
			maps.Copy(workers, more)
		}
	} else {
		s.todos.mu.RLock()
		for _, todo := range s.todos.todos {
			if todo.Supervision == nil || todo.Supervision.Supervisor == "" {
				continue
			}
			for _, worker := range todo.Agents {
				key := sessiontree.NodeKey{MachineID: worker.MachineID, SessionID: worker.SessionID}
				if _, found := rows[key]; found {
					workers[key] = todo.Supervision.Supervisor
				}
			}
		}
		s.todos.mu.RUnlock()
	}
	out := make(map[sessiontree.NodeKey]sessiontree.NodeKey, len(workers))
	if len(workers) == 0 {
		return out, nil
	}
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	projectManagers := make(map[string]sessiontree.NodeKey)
	for _, project := range projects {
		if project.MasterDirectionID != "" {
			projectManagers[project.MasterDirectionID.String()] = projectNodeKey(project.NodeKey)
		}
	}

	directionMachines := make(map[string]string)
	s.directions.mu.Lock()
	if s.directionsLocked(ctx) {
		for id, direction := range s.directions.m {
			if direction != nil {
				directionMachines[id] = direction.MachineID
			}
		}
	}
	s.directions.mu.Unlock()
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

func (b *projectBook) RegisterObservedSession(_ context.Context, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
	if existing, found := tree.nodes[key]; found {
		if !existing.Observed || parentKey == b.root || existing.ParentMachineID != b.root.MachineID || existing.ParentSessionID != b.root.SessionID {
			return false, nil
		}
		for _, filing := range b.assignments {
			if filing.SubjectKind == "session" && filing.NodeKey == string(existing.EntityRef()) && (filing.Locked || filing.State == "assigned") {
				return false, nil
			}
		}
		_, err := tree.reparentLocked(key, parentKey)
		return err == nil, err
	}
	parent, found := tree.nodes[parentKey]
	if !found {
		return false, sessiontree.ErrParentNotFound
	}
	node, err := sessiontree.PlanObservedSession(parent, row, time.Now())
	if err == nil {
		tree.nodes[key] = node
	}
	return err == nil, err
}
