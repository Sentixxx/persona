package projects

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type hideSessionTreeProjects struct{}

func (c *Component) sessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, fullGraph bool, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	return c.sessionTreeProjectsOf(ctx, graphTreeListing{nodes: nodes}, fullGraph, live)
}

func (c *Component) sessionTreeProjectsOf(ctx context.Context, listing graphTreeListing, fullGraph bool, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	nodes := listing.nodes
	if ctx.Value(hideSessionTreeProjects{}) != nil {
		return nil
	}
	store := c.projectStore()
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
	memberships, err := c.effectiveSessionProjectsOf(ctx, store, keys, listing, fullGraph, live, nil)
	if err != nil {
		c.host.Logf("project session tree memberships: %v", err)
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

func (c *Component) sessionProjectFilings(ctx context.Context, store ProjectStore, keys []sessiontree.NodeKey, snapshot *graphSessionSnapshot) (map[sessiontree.NodeKey]assistantwire.ProjectAssignment, error) {
	subjects := make(map[sessiontree.NodeKey]db.ProjectSubject, len(keys))
	allIDs := make(map[string]bool)
	for _, key := range keys {
		key.MachineID, key.SessionID = strings.TrimSpace(key.MachineID), strings.TrimSpace(key.SessionID)
		if _, seen := subjects[key]; seen {
			continue
		}
		subject, err := c.projectSubject("session", runtimeListID(key.MachineID, key.SessionID))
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
	readAssignments := store.SessionProjectAssignments
	if book, ok := store.(*ProjectBook); ok && snapshot != nil && snapshot.nodes != nil {
		// The in-memory store can resolve filing subjects from the same graph listing.
		snapshot.indexNodes()
		readAssignments = func(_ context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
			return book.sessionProjectAssignments(ids, snapshot.byKey)
		}
	}
	for ids := range slices.Chunk(slices.Collect(maps.Keys(allIDs)), 512) {
		rows, removed, err := readAssignments(ctx, ids)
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

// RoutingDeviceSessions pairs one device with its live sessions and mute map for snapshot routing.
type RoutingDeviceSessions struct {
	device   assistantwire.Device
	sessions []proto.Session
	muted    map[string]bool
}

// Device returns the device metadata for this inventory entry.
func (r RoutingDeviceSessions) Device() assistantwire.Device { return r.device }

// Sessions returns the live sessions listed on this device.
func (r RoutingDeviceSessions) Sessions() []proto.Session { return r.sessions }

// Muted returns the muted-session map for this device.
func (r RoutingDeviceSessions) Muted() map[string]bool { return r.muted }

const routingInventoryDeviceTimeout = 5 * time.Second

func (c *Component) sessionRoutingInventory(ctx context.Context, snap *SessionRoutingSnapshot, devices []assistantwire.Device) []RoutingDeviceSessions {
	inventory := make([]RoutingDeviceSessions, len(devices))
	if len(devices) > 0 {
		var wg sync.WaitGroup
		wg.Add(len(devices))
		for i, machine := range devices {
			go func(idx int, dev assistantwire.Device) {
				defer wg.Done()
				devCtx, cancel := context.WithTimeout(ctx, routingInventoryDeviceTimeout)
				defer cancel()
				list, muted, err := c.host.SessionsMuted(devCtx, dev.ID)
				if err != nil && len(list) == 0 {
					if cached := c.host.FleetShownSessions(); cached != nil {
						if rows, ok := cached[c.host.Canonical(dev.ID)]; ok {
							list = rows
						} else if rows, ok := cached[dev.ID]; ok {
							list = rows
						}
					}
				}
				inventory[idx] = RoutingDeviceSessions{device: dev, sessions: list, muted: muted}
			}(i, machine)
		}
		wg.Wait()
	}
	var live []proto.Session
	if snap != nil {
		for _, entry := range inventory {
			for _, row := range entry.sessions {
				row.MachineID = entry.device.ID
				live = append(live, row)
			}
		}
		c.loadSessionProjectRoutes(ctx, snap, live, true)
	}
	return inventory
}

func (c *Component) loadSessionProjectRoutes(ctx context.Context, snap *SessionRoutingSnapshot, sessions []proto.Session, complete bool) {
	snap.sessionProjects = make(map[sessiontree.NodeKey]assistantwire.ProjectEffective)
	if len(sessions) == 0 {
		return
	}
	store := c.projectStore()
	if snap.routingProjects == nil {
		projects, err := store.ListProjects(ctx)
		if err != nil {
			c.host.Logf("session routing projects: %v", err)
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
	nodes, err := listGraphTreeNodes(ctx, c.host.Graph())
	if err != nil {
		c.host.Logf("session routing project tree: %v", err)
		return
	}
	live := c.projectLiveSessions(sessions, complete)
	memberships, err := c.effectiveSessionProjects(ctx, store, keys, nodes, true, live, nil)
	if err != nil {
		c.host.Logf("session routing project memberships: %v", err)
		return
	}
	for key, effective := range memberships {
		key.MachineID = c.host.Canonical(key.MachineID)
		snap.sessionProjects[key] = effective
	}
	c.loadSessionProjectSuggestions(ctx, snap, store, keys)
}

// loadSessionProjectSuggestions records confident suggested attachments for
// sessions that have no effective project, so routing can honour them.
func (c *Component) loadSessionProjectSuggestions(ctx context.Context, snap *SessionRoutingSnapshot, store ProjectStore, keys []sessiontree.NodeKey) {
	snap.sessionSuggestions = make(map[sessiontree.NodeKey]assistantwire.ProjectAssignment)
	settings := defaultProjectModelSortSettings()
	if snap.cfg.ProjectModelSort != nil {
		settings = *snap.cfg.ProjectModelSort
	}
	ids := make([]string, 0, len(keys))
	owners := make(map[string]sessiontree.NodeKey, len(keys))
	for _, k := range keys {
		canon := sessiontree.NodeKey{MachineID: c.host.Canonical(k.MachineID), SessionID: k.SessionID}
		if snap.sessionProjects[canon].ProjectID != "" {
			continue
		}
		for _, machine := range []string{k.MachineID, canon.MachineID} {
			if id := db.ProjectSessionKey(machine, k.SessionID); machine != "" && owners[id] == (sessiontree.NodeKey{}) {
				owners[id] = canon
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	assignments, _, err := store.SessionProjectAssignments(ctx, ids)
	if err != nil {
		c.host.Logf("session routing project suggestions: %v", err)
		return
	}
	for id, a := range assignments {
		key, ok := owners[id]
		if !ok || !suggestionRoutes(a, settings.SuggestThreshold) {
			continue
		}
		if _, active := snap.routingProjects[a.ProjectID]; !active {
			continue
		}
		if prev, seen := snap.sessionSuggestions[key]; !seen || a.Confidence > prev.Confidence {
			snap.sessionSuggestions[key] = a
		}
	}
}

// projectLiveSessions fills gaps in a request's inventory from published or local rows.
func (c *Component) projectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	machines := make(map[string]bool)
	keys := make(map[sessiontree.NodeKey]bool, len(sessions))
	for _, row := range sessions {
		machine := c.host.Canonical(row.MachineID)
		machines[machine] = complete
		keys[sessiontree.NodeKey{MachineID: machine, SessionID: row.SessionID}] = true
	}
	live := slices.Clone(sessions)
	add := func(machine string, rows []proto.Session) {
		machine = c.host.Canonical(machine)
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
	for machine, rows := range c.host.FleetShownSessions() {
		add(machine, rows)
	}
	for _, machine := range c.host.FleetMachines() {
		if !machines[c.host.Canonical(machine.id)] {
			add(machine.id, c.host.NodeSessions(machine.id))
		}
	}
	return live
}

func (c *Component) projectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return c.resolveGraphSessionNode(ctx, machine, session)
}

// A full graph listing can seed the lookup before projection normalizes machine aliases.
func (c *Component) effectiveSessionProjects(ctx context.Context, store ProjectStore, keys []sessiontree.NodeKey,
	nodes []proto.SessionTreeNode, fullGraph bool, live []proto.Session, override *assistantwire.ProjectAssignment,
) (map[sessiontree.NodeKey]assistantwire.ProjectEffective, error) {
	return c.effectiveSessionProjectsOf(ctx, store, keys, graphTreeListing{nodes: nodes}, fullGraph, live, override)
}

func (c *Component) effectiveSessionProjectsOf(ctx context.Context, store ProjectStore, keys []sessiontree.NodeKey,
	listing graphTreeListing, fullGraph bool, live []proto.Session, override *assistantwire.ProjectAssignment,
) (map[sessiontree.NodeKey]assistantwire.ProjectEffective, error) {
	var snapshot *graphSessionSnapshot
	if fullGraph {
		snapshot = &graphSessionSnapshot{graph: c.host.Graph(), nodes: listing.nodes, byID: listing.byID}
	}
	return c.effectiveSessionProjectsWithSnapshot(ctx, store, keys, listing.nodes, live, override, snapshot)
}

func (c *Component) effectiveSessionProjectsWithSnapshot(ctx context.Context, store ProjectStore, keys []sessiontree.NodeKey,
	nodes []proto.SessionTreeNode, live []proto.Session, override *assistantwire.ProjectAssignment, snapshot *graphSessionSnapshot,
) (map[sessiontree.NodeKey]assistantwire.ProjectEffective, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if snapshot == nil {
		snapshot = &graphSessionSnapshot{graph: c.host.Graph()}
	}
	lookup := func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		return snapshot.lookup(ctx, key, byHandle)
	}
	canonical := make(map[string]string)
	canon := func(machine string) string {
		if machine == "" {
			return ""
		}
		if mid, seen := canonical[machine]; seen {
			return mid
		}
		mid, _ := c.host.ResolvePhysicalMachine(machine)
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
		node, err := c.resolveGraphSessionNodeWithLookup(ctx, k.MachineID, k.SessionID, lookup)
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
	filings, err := c.sessionProjectFilings(ctx, store, slices.Collect(maps.Keys(all)), snapshot)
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
			n, err := lookup(projectNodeKey(filing.NodeKey), false)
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
	links, err := c.projectSessionTodos(ctx, unlinked)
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

func (c *Component) effectiveProject(ctx context.Context, store ProjectStore, subject db.ProjectSubject,
	own assistantwire.ProjectAssignment,
) (*assistantwire.ProjectEffective, error) {
	return c.effectiveProjectWithSnapshot(ctx, store, subject, own, nil)
}

func (c *Component) effectiveProjectWithSnapshot(ctx context.Context, store ProjectStore, subject db.ProjectSubject,
	own assistantwire.ProjectAssignment, snapshot *graphSessionSnapshot,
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
			item, err := c.host.ProjectInboxItem(ctx, string(id))
			if err != nil || item == nil {
				return nil, err
			}
			var linked string
			if item.parentKind == "todo" {
				linked = item.parentID
			} else {
				linked, err = c.host.ProjectInboxTodo(ctx, item.id, item.connectorURL)
			}
			if err != nil || linked == "" {
				return nil, err
			}
			target, err := c.projectSubject("todo", linked)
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
		projects, err := c.effectiveSessionProjectsWithSnapshot(ctx, store, []sessiontree.NodeKey{key}, nil, nil, nil, snapshot)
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
	projects, err := c.effectiveSessionProjectsWithSnapshot(ctx, store, []sessiontree.NodeKey{key}, nil, c.projectLiveSessions(nil, false), preview, snapshot)
	if p, found := projects[key]; found {
		return &p, err
	}
	return nil, err
}

// projectSessionTodos reads current links without running to-do recovery on a Project read.
func (c *Component) projectSessionTodos(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	candidates := make(map[[2]string][]string, len(keys))
	machines := make(map[string][]string)
	for _, key := range keys {
		if _, found := machines[key.MachineID]; !found {
			_, aliases := c.host.ResolvePhysicalMachine(key.MachineID)
			machines[key.MachineID] = append([]string{key.MachineID}, aliases...)
		}
		candidates[[2]string{key.MachineID, key.SessionID}] = machines[key.MachineID]
	}
	return c.host.ProjectSessionTodos(ctx, candidates)
}
