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
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type hideSessionTreeProjects struct{}

func (s *Service) sessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	if ctx.Value(hideSessionTreeProjects{}) != nil {
		return nil
	}
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) == 0 {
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
			out[key] = proto.SessionTreeProject{ID: proto.SessionTreeProjectID(effective.ProjectID), Name: name, Path: effective.Path}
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
		if a.State == "assigned" && !db.IsDerivedProjectSource(a.Source) {
			out[key] = a
		}
	}
	return out, nil
}

func (s *Service) loadSessionProjectRoutes(ctx context.Context, snap *sessionRoutingSnapshot, machine string, sessions []proto.Session) {
	snap.sessionProjects = make(map[string]assistantwire.ProjectID)
	if len(snap.activeLeaders) == 0 || len(sessions) == 0 {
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
			if snap.activeLeaders[string(project.MasterDirectionID)] {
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
			keys = append(keys, sessiontree.NodeKey{MachineID: machine, SessionID: session.SessionID})
		}
	}
	nodes, err := s.sessionTreeStore().SessionTreeListAll(ctx, 2000)
	if err != nil {
		s.logf("session routing project tree: %v", err)
		return
	}
	live := s.liveFleetSessions()
	for _, row := range sessions {
		row.MachineID = machine
		live = append(live, row)
	}
	memberships, err := s.effectiveSessionProjects(ctx, store, keys, nodes, live, nil)
	if err != nil {
		s.logf("session routing project memberships: %v", err)
		return
	}
	for key, effective := range memberships {
		snap.sessionProjects[key.SessionID] = effective.ProjectID
	}
}

func (s *Service) projectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := s.resolvePhysicalMachine(machine)
	for _, mid := range append([]string{canon}, aliases...) {
		node, err := s.sessionTreeStore().SessionTreeGet(ctx, mid, session)
		if node != nil || err != nil {
			return node, err
		}
	}
	return nil, nil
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
	todos := make(map[sessiontree.NodeKey]string)
	normalizeNode := func(node proto.SessionTreeNode) proto.SessionTreeNode {
		node.MachineID, node.ParentMachineID, node.RootMachineID = canon(node.MachineID), canon(node.ParentMachineID), canon(node.RootMachineID)
		k := sessiontree.NodeKey{MachineID: node.MachineID, SessionID: node.SessionID}
		known[k] = true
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
	live = slices.Clone(live)
	for i := range live {
		live[i].MachineID = canon(live[i].MachineID)
	}
	parents := sessiontree.ProjectParentKeys(nodes, live)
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
	var overrideKey sessiontree.NodeKey
	if override != nil {
		var ref [2]string
		if err := json.Unmarshal([]byte(override.SubjectID), &ref); err != nil {
			return nil, err
		}
		overrideKey = sessiontree.NodeKey{MachineID: canon(ref[0]), SessionID: ref[1]}
		filings[overrideKey] = *override
	}
	results := make(map[sessiontree.NodeKey]assistantwire.ProjectEffective)
	todoFilings := make(map[string]assistantwire.ProjectAssignment)
	for _, requested := range keys {
		key := sessiontree.NodeKey{MachineID: canon(requested.MachineID), SessionID: requested.SessionID}
		var ancestors []assistantwire.ProjectAssignment
		for parent := parents[key]; parent.SessionID != ""; parent = parents[parent] {
			if a := filings[parent]; a.State == "assigned" {
				ancestors = append(ancestors, a)
				break
			}
		}
		effective := projectadapt.EffectiveProject(filings[key], ancestors, assistantwire.ProjectAssignment{})
		if effective == nil {
			todo := todos[key]
			if todo == "" {
				todo, err = s.projectSessionTodo(ctx, key)
				if err != nil {
					return nil, err
				}
			}
			if todo != "" {
				filing, cached := todoFilings[todo]
				if !cached {
					subject, err := s.projectSubject("todo", todo)
					if err != nil {
						return nil, err
					}
					filing, err = projectAssignmentOrEmpty(ctx, store, subject)
					if err != nil {
						return nil, err
					}
					todoFilings[todo] = filing
				}
				effective = projectadapt.EffectiveProject(filings[key], ancestors, filing)
			}
		}
		if effective != nil {
			results[requested] = *effective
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
	if kind == "todo" || own.State == "assigned" {
		return projectadapt.EffectiveProject(own, nil, assistantwire.ProjectAssignment{}), nil
	}
	if kind == "inbox_item" {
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
		filing, err := projectAssignmentOrEmpty(ctx, store, target)
		return projectadapt.EffectiveProject(own, nil, filing), err
	}
	var ref [2]string
	if err := json.Unmarshal([]byte(id), &ref); err != nil {
		return nil, err
	}
	key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
	own = subject.Bind(own)
	projects, err := s.effectiveSessionProjects(ctx, store, []sessiontree.NodeKey{key}, nil, s.liveFleetSessions(), &own)
	if p, found := projects[key]; found {
		return &p, err
	}
	return nil, err
}

// projectSessionTodo reads the current link without running to-do recovery on a routing or projection read.
func (s *Service) projectSessionTodo(ctx context.Context, key sessiontree.NodeKey) (string, error) {
	_, aliases := s.resolvePhysicalMachine(key.MachineID)
	machines := append([]string{key.MachineID}, aliases...)
	if store, ok := s.store().(interface {
		ProjectSessionTodo(context.Context, []string, string) (string, error)
	}); ok {
		return store.ProjectSessionTodo(ctx, machines, key.SessionID)
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return "", err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, machine := range machines {
		id := s.todos.activeBySession[[2]string{machine, key.SessionID}]
		if todo := s.todos.todos[id]; todo != nil && todo.DoneAt == nil {
			return id, nil
		}
	}
	return "", nil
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
