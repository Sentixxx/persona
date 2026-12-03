package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type hideSessionTreeProjects struct{}

func sessionTreeVisibleAncestors(ancestors []proto.SessionTreeNode, root sessiontree.NodeKey) []proto.SessionTreeNode {
	if len(ancestors) > 0 && sessiontree.KeyOf(ancestors[0]) == root {
		return ancestors[1:]
	}
	return ancestors
}

func sessionTreeVisibleInputs(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session) {
	if ctx.Value(hideSessionTreeProjects{}) == nil {
		return nodes, live
	}
	nodes = slices.Clone(nodes)
	managers := make(map[sessiontree.NodeKey]bool)
	for i := range nodes {
		n := &nodes[i]
		if sessiontree.IsProjectSessionID(n.SessionID) {
			managers[sessiontree.NodeKey{MachineID: sessiontree.RuntimeMachine(*n), SessionID: n.ResumeHandle}] = true
			n.Title, n.Description, n.DefaultPool, n.Instructions, n.ArtifactSummary = "", "", "", "", ""
			n.ResumeHandle = ""
		}
	}
	live = slices.DeleteFunc(slices.Clone(live), func(s proto.Session) bool {
		return managers[sessiontree.NodeKey{MachineID: s.MachineID, SessionID: s.SessionID}]
	})
	return nodes, live
}

func (s *Service) sessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	if ctx.Value(hideSessionTreeProjects{}) != nil {
		return nil
	}
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return nil
	}

	names := make(map[assistantwire.ProjectID]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	keys := make([]sessiontree.NodeKey, 0, len(nodes)+len(live))
	for _, n := range nodes {
		keys = append(keys, sessiontree.NodeKey{MachineID: n.MachineID, SessionID: n.SessionID})
	}
	for _, ls := range live {
		keys = append(keys, sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID})
	}
	memberships, err := s.effectiveSessionProjects(ctx, store, keys, nodes, live, nil)
	if err != nil {
		s.logf("project session tree memberships: %v", err)
		return nil
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeProject, len(memberships))
	for key, effective := range memberships {
		if name, ok := names[effective.ProjectID]; ok {
			out[key] = proto.SessionTreeProject{ID: proto.SessionTreeProjectID(effective.ProjectID), Name: name, Path: effective.Path, NodeKey: effective.NodeKey}
		} else if effective.Path == "held_out" {
			out[key] = proto.SessionTreeProject{Path: effective.Path}
		}
	}
	return out
}

func (s *Service) sessionProjectFilings(ctx context.Context, store projectStore, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]assistantwire.ProjectAssignment, error) {
	subjects := make(map[sessiontree.NodeKey]db.ProjectSubject, len(keys))
	allIDs := make(map[string]bool)
	for _, key := range keys {
		key.MachineID, key.SessionID = strings.TrimSpace(key.MachineID), strings.TrimSpace(key.SessionID)
		if _, seen := subjects[key]; seen {
			continue
		}
		subject, err := s.projectSubject("session", runtimeListID(key.MachineID, key.SessionID))
		if err != nil {
			continue
		}
		subjects[key] = subject
		for _, id := range subject.StorageIDs() {
			allIDs[id] = true
		}
	}
	assignments := make(map[string]assistantwire.ProjectAssignment)
	removals := make(map[string]time.Time)
	for ids := range slices.Chunk(slices.Collect(maps.Keys(allIDs)), 512) {
		rows, removed, err := store.SessionProjectAssignments(ctx, ids)
		if err != nil {
			return nil, err
		}
		maps.Copy(assignments, rows)
		maps.Copy(removals, removed)
	}
	out := make(map[sessiontree.NodeKey]assistantwire.ProjectAssignment)
	for key, subject := range subjects {
		var removal time.Time
		ids := subject.StorageIDs()
		for _, id := range ids {
			if at := removals[id]; at.After(removal) {
				removal = at
			}
		}
		var rows []assistantwire.ProjectAssignment
		for _, id := range ids {
			if a, ok := assignments[id]; ok && !db.SuppressedImport(a, removal) {
				rows = append(rows, a)
			}
		}
		a, _ := subject.Reconcile(rows)
		if (a.State == "assigned" || a.State == "held_out") && !db.IsDerivedProjectSource(a.Source) {
			out[key] = a
		}
	}
	return out, nil
}

type routingDeviceSessions struct {
	Device
	sessions []proto.Session
	muted    map[string]bool
}

func (s *Service) sessionRoutingInventory(ctx context.Context, snap *sessionRoutingSnapshot, devices []Device) []routingDeviceSessions {
	inventory := make([]routingDeviceSessions, 0, len(devices))
	var live []proto.Session
	for _, machine := range devices {
		list, muted, _ := s.sessionsMuted(ctx, machine.ID)
		inventory = append(inventory, routingDeviceSessions{Device: machine, sessions: list, muted: muted})
		if snap != nil {
			for _, row := range list {
				row.MachineID = machine.ID
				live = append(live, row)
			}
		}
	}
	if snap != nil {
		s.loadSessionProjectRoutes(ctx, snap, live, true)
	}
	return inventory
}

func (s *Service) loadSessionProjectRoutes(ctx context.Context, snap *sessionRoutingSnapshot, sessions []proto.Session, complete bool) {
	snap.sessionProjects = make(map[sessiontree.NodeKey]assistantwire.ProjectEffective)
	if len(sessions) == 0 {
		return
	}
	store := s.projectStore()
	if snap.routingProjects == nil {
		projects, err := store.ListProjects(ctx)
		if err != nil {
			s.logf("session routing projects: %v", err)
			return
		}
		snap.routingProjects = make(map[assistantwire.ProjectID]assistantwire.ProjectRecord)
		for _, project := range projects {
			if project.Status == "active" {
				snap.routingProjects[project.ID] = project
			}
		}
	}
	if len(snap.routingProjects) == 0 {
		return
	}
	keys := make([]sessiontree.NodeKey, 0, len(sessions))
	for _, session := range sessions {
		if !session.Assistant && !session.IsDeleted() && session.SessionID != "" {
			keys = append(keys, sessiontree.NodeKey{MachineID: session.MachineID, SessionID: session.SessionID})
		}
	}
	nodes, err := s.sessionTreeStore().SessionTreeListAll(ctx, 2000)
	if err != nil {
		s.logf("session routing project tree: %v", err)
		return
	}
	live := s.projectLiveSessions(sessions, complete)
	memberships, err := s.effectiveSessionProjects(ctx, store, keys, nodes, live, nil)
	if err != nil {
		s.logf("session routing project memberships: %v", err)
		return
	}
	for key, effective := range memberships {
		key.MachineID = s.canonical(key.MachineID)
		snap.sessionProjects[key] = effective
	}
}

// projectLiveSessions fills gaps in a request's inventory from published or local rows.
func (s *Service) projectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	machines := make(map[string]bool)
	keys := make(map[sessiontree.NodeKey]bool, len(sessions))
	for _, row := range sessions {
		machine := s.canonical(row.MachineID)
		machines[machine] = complete
		keys[sessiontree.NodeKey{MachineID: machine, SessionID: row.SessionID}] = true
	}
	live := slices.Clone(sessions)
	add := func(machine string, rows []proto.Session) {
		machine = s.canonical(machine)
		if machines[machine] {
			return
		}
		machines[machine] = true
		for _, row := range rows {
			key := sessiontree.NodeKey{MachineID: machine, SessionID: row.SessionID}
			if !keys[key] {
				row.MachineID = machine
				live = append(live, row)
			}
		}
	}
	s.fleet.shownMu.Lock()
	shown := maps.Clone(s.fleet.shown)
	s.fleet.shownMu.Unlock()
	for machine, rows := range shown {
		add(machine, rows)
	}
	for _, machine := range s.fleetMachines() {
		if !machines[s.canonical(machine.ID)] {
			add(machine.ID, s.nodeSessions(machine.ID))
		}
	}
	return live
}

func (s *Service) projectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := s.resolvePhysicalMachine(strings.TrimSpace(machine))
	return s.resolveSessionTreeNode(ctx, session, append([]string{canon}, aliases...)...)
}

func (s *Service) effectiveSessionProjects(ctx context.Context, store projectStore, keys []sessiontree.NodeKey,
	nodes []proto.SessionTreeNode, live []proto.Session, override *assistantwire.ProjectAssignment,
) (map[sessiontree.NodeKey]assistantwire.ProjectEffective, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	canonical := make(map[string]string)
	canon := func(machine string) string {
		if machine == "" {
			return ""
		}
		if mid, seen := canonical[machine]; seen {
			return mid
		}
		mid, _ := s.resolvePhysicalMachine(machine)
		canonical[machine] = mid
		return mid
	}
	nodes = slices.Clone(nodes)
	known := make(map[sessiontree.NodeKey]bool, len(nodes))
	handles := make(map[sessiontree.NodeKey]sessiontree.NodeKey)
	refs := make(map[sessiontree.NodeKey]string)
	physicalParents := make(map[string]sessiontree.NodeKey)
	todos := make(map[sessiontree.NodeKey]string)
	normalizeNode := func(node proto.SessionTreeNode) proto.SessionTreeNode {
		ref := string(node.EntityRef())
		node.MachineID, node.ParentMachineID, node.RootMachineID = canon(node.MachineID), canon(node.ParentMachineID), canon(node.RootMachineID)
		k := sessiontree.NodeKey{MachineID: node.MachineID, SessionID: node.SessionID}
		known[k] = true
		refs[k] = ref
		physicalParents[ref] = sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
		if node.ResumeHandle != "" && node.ResumeHandle != node.SessionID {
			handle := sessiontree.NodeKey{MachineID: k.MachineID, SessionID: node.ResumeHandle}
			handles[handle] = k
			physicalHandle := sessiontree.NodeKey{MachineID: canon(sessiontree.RuntimeMachine(node)), SessionID: node.ResumeHandle}
			handles[physicalHandle] = k
			known[physicalHandle] = true
			known[handle] = true
		}
		if node.TodoID != "" {
			todos[k] = node.TodoID
		}
		return node
	}
	for i := range nodes {
		nodes[i] = normalizeNode(nodes[i])
	}
	// A bounded projection may omit older trees. Resolve requested persisted keys and their parents.
	need := make([]sessiontree.NodeKey, 0, len(keys))
	for _, k := range keys {
		need = append(need, sessiontree.NodeKey{MachineID: canon(k.MachineID), SessionID: k.SessionID})
	}
	for _, n := range nodes {
		if n.ParentSessionID != "" {
			need = append(need, sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID})
		}
	}
	live = slices.Clone(live)
	for i := range live {
		row := &live[i]
		row.MachineID = canon(row.MachineID)
		if row.Hierarchy != nil {
			hierarchy := *row.Hierarchy
			hierarchy.ParentMachineID = canon(hierarchy.ParentMachineID)
			hierarchy.FoldedUnderMachineID = canon(hierarchy.FoldedUnderMachineID)
			row.Hierarchy = &hierarchy
		}
		if !row.Assistant && !row.IsDeleted() && !row.Archived {
			need = append(need, sessiontree.LiveParentCandidates(*row)...)
		}
	}
	for len(need) != 0 {
		k := need[len(need)-1]
		need = need[:len(need)-1]
		if known[k] {
			continue
		}
		known[k] = true
		node, err := s.projectSessionNode(ctx, k.MachineID, k.SessionID)
		if err != nil {
			return nil, err
		}
		if node != nil {
			n := normalizeNode(*node)
			nodes = append(nodes, n)
			if n.ParentSessionID != "" {
				need = append(need, sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID})
			}
		}
	}
	parents := sessiontree.ProjectParentKeys(nodes, live)
	for handle, key := range handles {
		parents[handle] = key
	}
	records, err := store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(map[sessiontree.NodeKey]assistantwire.ProjectID, len(records))
	projects := make(map[sessiontree.NodeKey]bool, len(records))
	for _, p := range records {
		key := projectNodeKey(p.NodeKey)
		key.MachineID = canon(key.MachineID)
		ids[key], projects[key] = p.ID, true
		if refs[key] == "" {
			refs[key] = p.NodeKey
		}
	}

	all := make(map[sessiontree.NodeKey]bool)
	for _, requested := range keys {
		for k := (sessiontree.NodeKey{MachineID: canon(requested.MachineID), SessionID: requested.SessionID}); k.SessionID != "" && !all[k]; k = parents[k] {
			all[k] = true
		}
	}
	filings, err := s.sessionProjectFilings(ctx, store, slices.Collect(maps.Keys(all)))
	if err != nil {
		return nil, err
	}
	held := make(map[sessiontree.NodeKey]bool)
	for key, filing := range filings {
		// Verified aliases can have two physical nodes until reconciliation.
		// Use the winning decision's real parent edge for their canonical view.
		if parent, found := physicalParents[filing.NodeKey]; found {
			parents[key] = parent
		} else if filing.NodeKey != "" {
			alias := projectNodeKey(filing.NodeKey)
			n, err := s.sessionTreeStore().SessionTreeGet(ctx, alias.MachineID, alias.SessionID)
			if err != nil {
				return nil, err
			}
			if n != nil {
				parents[key] = sessiontree.NodeKey{MachineID: canon(n.ParentMachineID), SessionID: n.ParentSessionID}
			}
		}
		if filing.Locked && filing.State == "held_out" {
			held[key] = true
		}
	}
	if override != nil {
		var ref [2]string
		if err := json.Unmarshal([]byte(override.SubjectID), &ref); err != nil {
			return nil, err
		}
		key := sessiontree.NodeKey{MachineID: canon(ref[0]), SessionID: ref[1]}
		if override.State == "assigned" {
			target := projectNodeKey(override.NodeKey)
			target.MachineID = canon(target.MachineID)
			parents[key] = target
			filings[key] = *override
		} else if override.Source == "rule" && filings[key].State == "assigned" {
			delete(parents, key)
			delete(filings, key)
		}
	}
	resolve := func(start sessiontree.NodeKey, path string) *assistantwire.ProjectEffective {
		node, heldOut := sessiontree.NearestProject(start, parents, projects, held)
		if heldOut {
			return &assistantwire.ProjectEffective{Path: "held_out"}
		}
		if node.SessionID == "" {
			return nil
		}
		return &assistantwire.ProjectEffective{ProjectID: ids[node], NodeKey: refs[node], Path: path}
	}
	results := make(map[sessiontree.NodeKey]assistantwire.ProjectEffective)
	var unresolved []sessiontree.NodeKey
	var unlinked []sessiontree.NodeKey
	for _, requested := range keys {
		key := sessiontree.NodeKey{MachineID: canon(requested.MachineID), SessionID: requested.SessionID}
		path := "ancestor"
		if projects[key] || projects[parents[key]] {
			path = "own"
		}
		if effective := resolve(key, path); effective != nil {
			results[requested] = *effective
			continue
		}
		// A legacy reference can still resolve before its session is observed.
		// A registered session's parent edge is authoritative.
		if refs[key] != "" || refs[handles[key]] != "" {
			continue
		}
		unresolved = append(unresolved, requested)
		if todos[key] == "" {
			unlinked = append(unlinked, key)
		}
	}
	links, err := s.projectSessionTodos(ctx, unlinked)
	if err != nil {
		return nil, err
	}
	maps.Copy(todos, links)
	todoIDs := make(map[string]bool)
	for _, requested := range unresolved {
		key := sessiontree.NodeKey{MachineID: canon(requested.MachineID), SessionID: requested.SessionID}
		if todo := todos[key]; todo != "" {
			todoIDs[todo] = true
		}
	}
	todoFilings := make(map[string]assistantwire.ProjectAssignment)
	for ids := range slices.Chunk(slices.Collect(maps.Keys(todoIDs)), 512) {
		filings, err := store.TodoProjectAssignments(ctx, ids)
		if err != nil {
			return nil, err
		}
		maps.Copy(todoFilings, filings)
	}
	for _, requested := range unresolved {
		key := sessiontree.NodeKey{MachineID: canon(requested.MachineID), SessionID: requested.SessionID}
		filing := todoFilings[todos[key]]
		start := projectNodeKey(filing.NodeKey)
		start.MachineID = canon(start.MachineID)
		if filing.State == "assigned" && !db.IsDerivedProjectSource(filing.Source) {
			if effective := resolve(start, "todo"); effective != nil {
				results[requested] = *effective
			}
		}
	}
	return results, nil
}

func (s *Service) effectiveProject(ctx context.Context, store projectStore, subject db.ProjectSubject,
	own assistantwire.ProjectAssignment,
) (*assistantwire.ProjectEffective, error) {
	kind, id := subject.Canonical()
	if db.IsDerivedProjectSource(own.Source) {
		own = assistantwire.ProjectAssignment{}
	}
	if kind != "session" {
		if own.Locked && own.State == "held_out" {
			return &assistantwire.ProjectEffective{Path: "held_out"}, nil
		}
		path := "own"
		if kind == "inbox_item" && own.State != "assigned" {
			item, err := s.projectInboxItem(ctx, string(id))
			if err != nil || item == nil {
				return nil, err
			}
			var linked string
			if item.Parent != nil && item.Parent.Kind == ParentTodo {
				linked = item.Parent.ID
			} else {
				linked, err = s.projectInboxTodo(ctx, item)
			}
			if err != nil || linked == "" {
				return nil, err
			}
			target, err := s.projectSubject("todo", linked)
			if err != nil {
				return nil, err
			}
			own, err = projectAssignmentOrEmpty(ctx, store, target)
			if err != nil || own.State == "held_out" {
				return nil, err
			}
			path = "todo"
		}
		if own.State != "assigned" {
			return nil, nil
		}
		key := projectNodeKey(own.NodeKey)
		projects, err := s.effectiveSessionProjects(ctx, store, []sessiontree.NodeKey{key}, nil, nil, nil)
		if project, found := projects[key]; found {
			project.Path = path
			return &project, err
		}
		return nil, err
	}
	var ref [2]string
	if err := json.Unmarshal([]byte(id), &ref); err != nil {
		return nil, err
	}
	key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
	var preview *assistantwire.ProjectAssignment
	if own.Source == "rule" && own.UpdatedAt.IsZero() {
		own = subject.Bind(own)
		preview = &own
	}
	projects, err := s.effectiveSessionProjects(ctx, store, []sessiontree.NodeKey{key}, nil, s.projectLiveSessions(nil, false), preview)
	if p, found := projects[key]; found {
		return &p, err
	}
	return nil, err
}

// projectSessionTodos reads current links without running to-do recovery on a Project read.
func (s *Service) projectSessionTodos(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	candidates := make(map[[2]string][]string, len(keys))
	machines := make(map[string][]string)
	for _, key := range keys {
		if _, found := machines[key.MachineID]; !found {
			_, aliases := s.resolvePhysicalMachine(key.MachineID)
			machines[key.MachineID] = append([]string{key.MachineID}, aliases...)
		}
		candidates[[2]string{key.MachineID, key.SessionID}] = machines[key.MachineID]
	}
	out := make(map[sessiontree.NodeKey]string)
	if store, ok := s.store().(interface {
		ProjectSessionTodos(context.Context, map[[2]string][]string) (map[[2]string]string, error)
	}); ok {
		for batch := range slices.Chunk(keys, 512) {
			query := make(map[[2]string][]string, len(batch))
			for _, key := range batch {
				id := [2]string{key.MachineID, key.SessionID}
				query[id] = candidates[id]
			}
			rows, err := store.ProjectSessionTodos(ctx, query)
			if err != nil {
				return nil, err
			}
			for key, todo := range rows {
				out[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}] = todo
			}
		}
		return out, nil
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return nil, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for key, aliases := range candidates {
		for _, machine := range aliases {
			id := s.todos.activeBySession[[2]string{machine, key[1]}]
			if todo := s.todos.todos[id]; todo != nil && todo.DoneAt == nil {
				out[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}] = id
				break
			}
		}
	}
	return out, nil
}

func (s *Service) projectInboxTodo(ctx context.Context, item *InboxItem) (string, error) {
	if st, ok := s.store().(interface {
		ProjectInboxTodo(context.Context, string, string) (string, error)
	}); ok {
		var url string
		if item.Connector != nil {
			url = item.Connector.URL
		}
		return st.ProjectInboxTodo(ctx, item.ID, url)
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return "", err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var first string
	for id, t := range s.todos.todos {
		if t.InboxItem == item.ID && (first == "" || id < first) {
			first = id
		}
	}
	return first, nil
}
