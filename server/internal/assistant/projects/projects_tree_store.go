package projects

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// InitializeProjectTree ensures the project tree root is registered and aligned with the main route machine.
func (c *Component) InitializeProjectTree(ctx context.Context) error {
	return c.initializeProjectTree(ctx)
}

func (c *Component) initializeProjectTree(ctx context.Context) error {
	cfg, _ := c.host.SettingsLastGood(ctx)
	machine := cfg.mainRouteMachine
	if machine == "" && c.host.HasHub() {
		machine = c.host.Hello(ctx).Assistant.MachineID
	}
	err := c.projectStore().InitializeProjectTree(ctx, c.host.Canonical(machine), cfg.main)
	if err == nil {
		c.syncRunsOnConnections(ctx)
	}
	return err
}

func (b *ProjectBook) ProjectTreeRoot(ctx context.Context) (sessiontree.NodeKey, error) {
	g := b.nodeGraph()
	if root, err := getGraphProjectRoot(ctx, g); err == nil && root.SessionID != "" {
		b.mu.Lock()
		b.root = root
		b.mu.Unlock()
		return root, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.root, nil
}

func (b *ProjectBook) ensureGraphRoot(ctx context.Context, g nodegraph.Port) (sessiontree.NodeKey, map[sessiontree.NodeKey]proto.SessionTreeNode, error) {
	b.mu.Lock()
	root := b.root
	b.mu.Unlock()

	if graphRoot, err := getGraphProjectRoot(ctx, g); err != nil {
		return sessiontree.NodeKey{}, nil, err
	} else if graphRoot.SessionID != "" {
		root = graphRoot
	}
	if root.SessionID == "" {
		root = sessiontree.NodeKey{MachineID: "assistant", SessionID: "main"}
	}
	if _, err := registerGraphFilingNode(ctx, g, root, false, true); err != nil {
		return sessiontree.NodeKey{}, nil, err
	}
	b.mu.Lock()
	b.root = root
	b.mu.Unlock()

	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return sessiontree.NodeKey{}, nil, err
	}
	return root, nodes, nil
}

func (b *ProjectBook) InitializeProjectTree(ctx context.Context, machine, main string) error {
	g := b.nodeGraph()
	graphRoot, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}

	b.mu.Lock()
	curRoot := cmp.Or(graphRoot, b.root)
	initial := curRoot.SessionID == ""
	if initial {
		curRoot = sessiontree.NodeKey{MachineID: cmp.Or(machine, "assistant"), SessionID: cmp.Or(main, "main")}
		b.root = curRoot
	}
	if machine != "" && main == "" && curRoot.MachineID == "assistant" && curRoot.SessionID == "main" {
		main = "main"
	}
	key := curRoot
	if machine != "" && main != "" {
		key = sessiontree.NodeKey{MachineID: machine, SessionID: main}
	}
	b.mu.Unlock()

	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return err
	}
	if !initial && key == curRoot && nodes[key].Depth == 0 {
		if _, err := registerGraphFilingNode(ctx, g, key, false, true); err != nil {
			return err
		}
		return nil
	}
	n, err := registerGraphFilingNode(ctx, g, key, false, true)
	if err != nil {
		return err
	}
	fctx := withOwnerFiling(ctx)
	if n.Depth != 0 {
		if _, err := reparentGraphSubtree(fctx, g, key, sessiontree.NodeKey{}, key, nodegraphwire.SourceOwnerLock); err != nil {
			return err
		}
	}
	if key != curRoot {
		if oldNode, ok := nodes[curRoot]; ok {
			if _, err := g.UpsertNode(fctx, nodegraph.GraphNodeFromSessionTreeNode(oldNode, false)); err != nil {
				return err
			}
		}
		for _, child := range nodes {
			if child.ParentMachineID == curRoot.MachineID && child.ParentSessionID == curRoot.SessionID && sessiontree.KeyOf(child) != key {
				if _, err := reparentGraphSubtree(fctx, g, sessiontree.KeyOf(child), key, key, nodegraphwire.SourceOwnerLock); err != nil {
					return err
				}
			}
		}
		oldRef := string(proto.SessionEntityRef(curRoot.MachineID, curRoot.SessionID))
		newRef := string(proto.SessionEntityRef(key.MachineID, key.SessionID))
		b.mu.Lock()
		for subject, a := range b.assignments {
			if a.NodeKey == oldRef {
				a.NodeKey = newRef
				b.assignments[subject] = a
			}
		}
		b.root = key
		b.mu.Unlock()
	} else {
		b.mu.Lock()
		b.root = key
		b.mu.Unlock()
	}
	return nil
}

// ProjectNodeKey parses a "session:<machine>/<session>" entity reference into a NodeKey.
func ProjectNodeKey(ref string) sessiontree.NodeKey { return projectNodeKey(ref) }

func projectNodeKey(ref string) sessiontree.NodeKey {
	raw, _ := strings.CutPrefix(ref, "session:")
	machine, session, _ := strings.Cut(raw, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

func (b *ProjectBook) projectParentWithRootLocked(project assistantwire.ProjectID, root sessiontree.NodeKey) sessiontree.NodeKey {
	if project == "" {
		return root
	}
	return projectNodeKey(b.projects[project].NodeKey)
}

func resolveGraphFilingSubject(nodes map[sessiontree.NodeKey]proto.SessionTreeNode, subject db.ProjectSubject) (db.ProjectSubject, error) {
	return subject.ResolveSession(func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			var latest *proto.SessionTreeNode
			for _, n := range nodes {
				if n.ResumeHandle == key.SessionID && (key.MachineID == "" || sessiontree.RuntimeMachine(n) == key.MachineID || n.MachineID == key.MachineID) &&
					(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
					cp := n
					latest = &cp
				}
			}
			return latest, nil
		}
		if n, ok := nodes[key]; ok {
			return &n, nil
		}
		return nil, nil
	})
}

func attachGraphFilingSubject(ctx context.Context, g nodegraph.Port, subject db.ProjectSubject, a assistantwire.ProjectAssignment, before assistantwire.ProjectID, parent, rootKey sessiontree.NodeKey) (string, error) {
	kind, _ := subject.Canonical()
	if kind != "session" {
		return string(proto.SessionEntityRef(parent.MachineID, parent.SessionID)), nil
	}
	key := subject.SessionNode()
	if !db.ValidFilingNodeKey(key) {
		return "", db.ErrProjectSubject
	}
	fctx := withOwnerFiling(ctx)
	existing, err := getGraphTreeNode(fctx, g, key.MachineID, key.SessionID)
	if err != nil {
		return "", err
	}
	n := proto.SessionTreeNode{}
	if existing != nil {
		n = *existing
	} else {
		n, err = registerGraphFilingNode(fctx, g, key, true, false)
		if err != nil {
			return "", err
		}
	}
	if a.State == "assigned" || a.State == "held_out" || before != "" {
		if key == rootKey || n.Kind == proto.SessionTreeKindProject && n.Depth != 0 {
			return "", db.ErrProjectSubject
		}
		source := nodegraphwire.EdgeSource(a.Source)
		if a.Locked {
			source = nodegraphwire.SourceOwnerLock
		}
		if _, err := reparentGraphSubtree(fctx, g, key, parent, rootKey, source); err != nil {
			return "", err
		}
	}
	if err := putGraphBelongsTo(fctx, g, key, parent, a); err != nil {
		return "", err
	}
	return string(n.EntityRef()), nil
}

func putGraphBelongsTo(ctx context.Context, g nodegraph.Port, key, parent sessiontree.NodeKey, a assistantwire.ProjectAssignment) error {
	src := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
	if a.State != "assigned" && a.State != "held_out" {
		return g.RemoveConnections(withOwnerFiling(ctx), nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo})
	}
	dst := nodegraphwire.ExternalNodeID()
	if a.State == "assigned" && parent.SessionID != "" {
		dst = nodegraphwire.SessionNodeID(parent.MachineID, parent.SessionID)
	}
	source := nodegraphwire.EdgeSource(a.Source)
	if a.Locked {
		source = nodegraphwire.SourceOwnerLock
	}
	_, err := g.PutConnection(withOwnerFiling(ctx), nodegraphwire.Connection{
		Src:    src,
		Dst:    dst,
		Kind:   nodegraphwire.ConnBelongsTo,
		Source: source,
		Locked: a.Locked,
		Meta:   nodegraph.MarshalProjectFilingMeta(a),
	})
	return err
}

func (b *ProjectBook) graphSessionHeldOutLocked(nodes map[sessiontree.NodeKey]proto.SessionTreeNode, key sessiontree.NodeKey) bool {
	for key.SessionID != "" {
		node, exists := nodes[key]
		if !exists {
			break
		}
		ref := string(node.EntityRef())
		for _, a := range b.assignments {
			if a.SubjectKind == "session" && a.NodeKey == ref && a.Locked && a.State == "held_out" {
				return true
			}
		}
		key = sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
	}
	return false
}

func (b *ProjectBook) RegisterObservedSession(ctx context.Context, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	g := b.nodeGraph()
	rootKey, nodes, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return false, err
	}
	key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
	if existing, found := nodes[key]; found {
		if !existing.Observed || parentKey == rootKey || existing.ParentMachineID != rootKey.MachineID || existing.ParentSessionID != rootKey.SessionID {
			return false, nil
		}
		b.mu.Lock()
		lockedOrAssigned := false
		ref := string(existing.EntityRef())
		for _, filing := range b.assignments {
			if filing.SubjectKind == "session" && filing.NodeKey == ref && (filing.Locked || filing.State == "assigned") {
				lockedOrAssigned = true
				break
			}
		}
		b.mu.Unlock()
		if lockedOrAssigned {
			return false, nil
		}
		_, err := reparentGraphSubtree(withOwnerFiling(ctx), g, key, parentKey, rootKey, nodegraphwire.SourceRuntime)
		return err == nil, err
	}
	parent, found := nodes[parentKey]
	if !found {
		return false, sessiontree.ErrParentNotFound
	}
	node, err := sessiontree.PlanObservedSession(parent, row, time.Now())
	if err != nil {
		return false, err
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
		return false, err
	}
	if parent.SessionID != "" {
		if _, err := g.PutConnection(withOwnerFiling(ctx), nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
			Dst:    nodegraphwire.SessionNodeID(parent.MachineID, parent.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (b *ProjectBook) UnsortedProjectManager(_ context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unsortedManager, nil
}

func (b *ProjectBook) SaveProjectRouting(ctx context.Context, _, unsorted string, _ any, _, replaceRules bool,
	plan func([]assistantwire.ProjectRecord, assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error),
) error {
	g := b.nodeGraph()
	rootKey, nodes, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return err
	}
	b.mu.Lock()
	old := db.CloneProjectRuleset(b.rules)
	updates, rules, err := plan(slices.Collect(maps.Values(b.projects)), old)
	if err != nil {
		b.mu.Unlock()
		return err
	}
	stagedNodes := maps.Clone(nodes)
	staged := ProjectBook{
		root:     rootKey,
		projects: maps.Clone(b.projects),
	}
	var created []stagedGraphNode
	var updatedProjects []assistantwire.ProjectRecord
	for _, p := range updates {
		if p.Revision == 0 {
			saved, node, parentKey, err := staged.planCreateLocked(p, rootKey, stagedNodes)
			if err != nil {
				b.mu.Unlock()
				return err
			}
			_ = saved
			created = append(created, stagedGraphNode{node: node, parentKey: parentKey})
		} else {
			oldProj, ok := staged.projects[p.ID]
			if !ok {
				b.mu.Unlock()
				return db.ErrProjectNotFound
			}
			if p.Revision != oldProj.Revision {
				b.mu.Unlock()
				return db.ErrProjectConflict
			}
			if err := db.ValidateProjectLinks(p, staged.projects); err != nil {
				b.mu.Unlock()
				return err
			}
			if p.MasterDirectionID != "" && p.MasterDirectionID != oldProj.MasterDirectionID {
				b.mu.Unlock()
				return db.ErrProjectManagerBound
			}
			p.MasterDirectionID = oldProj.MasterDirectionID
			if p.ManagerSettings == nil {
				p.ManagerSettings = oldProj.ManagerSettings
			}
			p.NodeKey = oldProj.NodeKey
			p.Revision++
			p.CreatedAt = oldProj.CreatedAt
			if p.UpdatedAt.Before(oldProj.UpdatedAt) {
				p.UpdatedAt = oldProj.UpdatedAt
			}
			staged.projects[p.ID] = cloneProject(p)
			updatedProjects = append(updatedProjects, p)
		}
	}
	next, err := db.NextProjectRules(old, rules, slices.Collect(maps.Values(staged.projects)))
	if err != nil {
		b.mu.Unlock()
		return err
	}
	if replaceRules && next.Revision == old.Revision {
		next.Revision++
	}
	if unsorted != "" {
		for _, p := range staged.projects {
			if p.MasterDirectionID.String() == unsorted {
				b.mu.Unlock()
				return db.ErrProjectManagerBound
			}
		}
	}
	b.projects, b.rules, b.unsortedManager = staged.projects, next, unsorted
	b.mu.Unlock()

	fctx := withOwnerFiling(ctx)
	for _, cn := range created {
		if err := commitProjectNode(fctx, g, cn.node, cn.parentKey); err != nil {
			return err
		}
	}
	for _, up := range updatedProjects {
		key := projectNodeKey(up.NodeKey)
		parentKey := rootKey
		if up.ParentID != "" {
			b.mu.Lock()
			parentKey = b.projectParentWithRootLocked(up.ParentID, rootKey)
			b.mu.Unlock()
		}
		moved, err := reparentGraphSubtree(fctx, g, key, parentKey, rootKey, nodegraphwire.SourceExplicitBinding)
		if err != nil {
			return err
		}
		moved.Title, moved.Description, moved.DefaultPool, moved.Instructions = up.Name, up.Description, up.DefaultPool, up.Scope
		if _, err := g.UpsertNode(fctx, nodegraph.GraphNodeFromSessionTreeNode(moved, false)); err != nil {
			return err
		}
	}
	return nil
}
