package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (s *Service) initializeProjectTree(ctx context.Context) error {
	cfg, _ := s.settingsLastGood(ctx)
	machine := cfg.mainRouteMachine()
	if machine == "" && s.hub != nil {
		machine = s.hello(ctx).Assistant.MachineID
	}
	return s.projectStore().InitializeProjectTree(ctx, s.canonical(machine), cfg.Main)
}

func (b *projectBook) ProjectTreeRoot(context.Context) (sessiontree.NodeKey, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.root, nil
}

func (b *projectBook) InitializeProjectTree(_ context.Context, machine, main string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	initial := b.root.SessionID == ""
	if initial {
		b.root = sessiontree.NodeKey{MachineID: cmp.Or(machine, "assistant"), SessionID: cmp.Or(main, "main")}
	}
	tree := b.projectTreeLocked()
	if machine != "" && main == "" && b.root.MachineID == "assistant" && b.root.SessionID == "main" {
		main = "main"
	}
	key := b.root
	if machine != "" && main != "" {
		key = sessiontree.NodeKey{MachineID: machine, SessionID: main}
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if !initial && key == b.root && tree.nodes[key].Depth == 0 {
		return nil
	}
	oldNodes := tree.nodes
	tree.nodes = maps.Clone(oldNodes)
	if n := tree.registerFilingNodeLocked(key, false); n.Depth != 0 {
		if _, err := tree.reparentLocked(key, sessiontree.NodeKey{}); err != nil {
			tree.nodes = oldNodes
			return err
		}
	}
	if key == b.root {
		return nil
	}
	for _, n := range oldNodes {
		if n.ParentMachineID == b.root.MachineID && n.ParentSessionID == b.root.SessionID && sessiontree.KeyOf(n) != key {
			if _, err := tree.reparentLocked(sessiontree.KeyOf(n), key); err != nil {
				tree.nodes = oldNodes
				return err
			}
		}
	}
	oldRef := string(proto.SessionEntityRef(b.root.MachineID, b.root.SessionID))
	for subject, a := range b.assignments {
		if a.NodeKey == oldRef {
			a.NodeKey = string(proto.SessionEntityRef(key.MachineID, key.SessionID))
			b.assignments[subject] = a
		}
	}
	b.root, tree.projectRoot = key, key
	return nil
}

func projectNodeKey(ref string) sessiontree.NodeKey {
	raw, _ := strings.CutPrefix(ref, "session:")
	machine, session, _ := strings.Cut(raw, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

func (b *projectBook) projectTreeLocked() *sessionTreeBook {
	if b.tree == nil {
		b.tree = &sessionTreeBook{}
	}
	if b.root.SessionID == "" {
		b.root = sessiontree.NodeKey{MachineID: "assistant", SessionID: "main"}
	}
	tree := b.tree
	tree.mu.Lock()
	defer tree.mu.Unlock()
	tree.ensureLocked()
	tree.registerFilingNodeLocked(b.root, false)
	tree.projectRoot = b.root
	return tree
}

func (b *sessionTreeBook) registerFilingNodeLocked(key sessiontree.NodeKey, dormant bool) proto.SessionTreeNode {
	if n, ok := b.nodes[key]; ok {
		return n
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowWrite = false
	node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
	}, time.Now())
	node.Hibernated = dormant
	b.nodes[key] = node
	return node
}

func (b *projectBook) projectParentLocked(project assistantwire.ProjectID) sessiontree.NodeKey {
	if project == "" {
		return b.root
	}
	return projectNodeKey(b.projects[project].NodeKey)
}

func (b *projectBook) createProjectNodeLocked(p assistantwire.ProjectRecord) (string, error) {
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	parent := tree.nodes[b.projectParentLocked(p.ParentID)]
	n, err := sessiontree.PlanDormantProject(parent, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
		MachineID: b.root.MachineID, SessionID: "pn_" + randomHex(16),
		Title: p.Name, Description: p.Description, DefaultPool: p.DefaultPool, Instructions: p.Scope,
	}, p.CreatedAt)
	if err != nil {
		return "", err
	}
	if p.MasterDirectionID != "" {
		n.ResumeHandle = p.MasterDirectionID.String()
	}
	key := sessiontree.KeyOf(n)
	if _, exists := tree.nodes[key]; exists {
		return "", sessiontree.ErrDuplicateNode
	}
	tree.nodes[key] = n
	return string(n.EntityRef()), nil
}

func (b *projectBook) updateProjectNodeLocked(p assistantwire.ProjectRecord) error {
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	key := projectNodeKey(p.NodeKey)
	n, err := tree.reparentLocked(key, b.projectParentLocked(p.ParentID))
	if err != nil {
		return err
	}
	n.Title, n.Description, n.DefaultPool, n.Instructions = p.Name, p.Description, p.DefaultPool, p.Scope
	tree.nodes[key] = n
	return nil
}

func (b *projectBook) resolveFilingSubjectLocked(subject db.ProjectSubject) (db.ProjectSubject, error) {
	kind, _ := subject.Canonical()
	if kind != "session" {
		return subject, nil
	}
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	return resolveMemoryFilingSubject(tree, subject)
}

func resolveMemoryFilingSubject(tree *sessionTreeBook, subject db.ProjectSubject) (db.ProjectSubject, error) {
	return subject.ResolveSession(func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return tree.nodeByHandleLocked(key.MachineID, key.SessionID), nil
		}
		if n, ok := tree.nodes[key]; ok {
			return &n, nil
		}
		return nil, nil
	})
}

func (b *projectBook) attachProjectSubjectLocked(subject db.ProjectSubject, a assistantwire.ProjectAssignment, before assistantwire.ProjectID) (string, error) {
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	var target assistantwire.ProjectID
	if a.State == "assigned" {
		target = a.ProjectID
	}
	parent := b.projectParentLocked(target)
	kind, _ := subject.Canonical()
	if kind != "session" {
		return string(proto.SessionEntityRef(parent.MachineID, parent.SessionID)), nil
	}
	key := subject.SessionNode()
	if !db.ValidFilingNodeKey(key) {
		return "", db.ErrProjectSubject
	}
	n, exists := tree.nodes[key]
	if !exists {
		n = tree.registerFilingNodeLocked(key, true)
	}
	if a.State == "assigned" || a.State == "held_out" || before != "" {
		if key == b.root || n.Kind == proto.SessionTreeKindProject && n.Depth != 0 {
			return "", db.ErrProjectSubject
		}
		if _, err := tree.reparentLocked(key, parent); err != nil {
			if !exists {
				delete(tree.nodes, key)
			}
			return "", err
		}
	}
	return string(n.EntityRef()), nil
}

func (b *projectBook) unfileProjectAliasLocked(a assistantwire.ProjectAssignment, keep string) {
	if a.State != "assigned" || a.PendingMove || a.NodeKey == "" || a.NodeKey == keep {
		return
	}
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	_, _ = tree.reparentLocked(projectNodeKey(a.NodeKey), b.root)
}

func (b *projectBook) reparentFiling(tree *sessionTreeBook, key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if key == b.root || sessiontree.IsProjectSessionID(key.SessionID) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	subject, err := db.ResolveProjectSubject("session", db.ProjectSessionKey(key.MachineID, key.SessionID), nil)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	subject, err = resolveMemoryFilingSubject(tree, subject)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key = subject.SessionNode()
	current, _ := b.projectSubjectRows(subject)
	if current.Locked {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	before, target := b.filingProjectLocked(tree, key), b.filingProjectLocked(tree, parent)
	next, changed, err := db.FilingAfterReparent(current, before, target, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if changed && target != "" && b.projects[target].Status != "active" {
		return proto.SessionTreeNode{}, db.ErrProjectConflict
	}
	if !changed {
		return tree.reparentLocked(key, parent)
	}

	oldNodes := tree.nodes
	tree.nodes = maps.Clone(oldNodes)
	n, err := tree.reparentLocked(key, parent)
	if err != nil {
		tree.nodes = oldNodes
		return n, err
	}
	type descendantChange struct {
		subject db.ProjectSubject
		before  assistantwire.ProjectID
		next    assistantwire.ProjectAssignment
	}
	var descendants []descendantChange
	for _, a := range b.assignments {
		if a.SubjectKind != "session" || a.State != "assigned" || a.PendingMove {
			continue
		}
		member := projectNodeKey(a.NodeKey)
		if member == key || !tree.belowLocked(member, key) {
			continue
		}
		dest := b.filingProjectLocked(tree, member)
		proposed, changed, err := db.FilingAfterReparent(a, a.ProjectID, dest, next.UpdatedAt)
		if err == nil && changed && dest != "" && b.projects[dest].Status != "active" {
			err = db.ErrProjectConflict
		}
		if err != nil {
			tree.nodes = oldNodes
			return n, err
		}
		if changed {
			subject, err := db.ResolveProjectSubject("session", string(a.SubjectID), nil)
			if err == nil {
				subject, err = resolveMemoryFilingSubject(tree, subject)
			}
			if err != nil {
				tree.nodes = oldNodes
				return n, err
			}
			proposed.NodeKey = a.NodeKey
			descendants = append(descendants, descendantChange{subject: subject, before: a.ProjectID, next: proposed})
		}
	}
	next.NodeKey = string(n.EntityRef())
	b.recordReparentLocked(subject, current.ProjectID, next)
	for _, change := range descendants {
		b.recordReparentLocked(change.subject, change.before, change.next)
	}
	return n, nil
}

func (b *projectBook) recordReparentLocked(subject db.ProjectSubject, before assistantwire.ProjectID, next assistantwire.ProjectAssignment) {
	winner, losers := b.projectSubjectRows(subject)
	// The move already updated the tree, so remove aliases without moving it again.
	delete(b.assignments, [2]string{winner.SubjectKind, string(winner.SubjectID)})
	for _, loser := range losers {
		delete(b.assignments, [2]string{loser.SubjectKind, string(loser.SubjectID)})
		b.events = append(b.events, projectEvent{assignment: subject.Bind(next), from: loser.ProjectID, actor: db.ProjectAliasReconciliationActor, superseded: &loser})
	}
	b.recordLocked(subject, next, before, "tree_reparent")
}

func (b *projectBook) projectSessionHeldOutLocked(key sessiontree.NodeKey) bool {
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	for key.SessionID != "" {
		node, exists := tree.nodes[key]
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

func (b *projectBook) filingProjectLocked(tree *sessionTreeBook, key sessiontree.NodeKey) assistantwire.ProjectID {
	for key.SessionID != "" {
		node := tree.nodes[key]
		ref := string(node.EntityRef())
		for _, a := range b.assignments {
			if a.SubjectKind == "session" && a.NodeKey == ref && a.Locked && a.State == "held_out" {
				return ""
			}
		}
		for id, p := range b.projects {
			if p.NodeKey == ref {
				return id
			}
		}
		key = sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
	}
	return ""
}

func (b *sessionTreeBook) belowLocked(key, parent sessiontree.NodeKey) bool {
	for key.SessionID != "" {
		n := b.nodes[key]
		key = sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		if key == parent {
			return true
		}
	}
	return false
}

func (b *projectBook) UnsortedProjectManager(_ context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unsortedManager, nil
}

func (b *projectBook) SaveProjectRouting(ctx context.Context, _, unsorted string, _ any, _, replaceRules bool,
	plan func([]assistantwire.ProjectRecord, assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error),
) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	old := db.CloneProjectRuleset(b.rules)
	updates, rules, err := plan(slices.Collect(maps.Values(b.projects)), old)
	if err != nil {
		return err
	}
	staged := projectBook{root: b.root, tree: &sessionTreeBook{nodes: maps.Clone(tree.nodes)}, projects: maps.Clone(b.projects)}
	for _, p := range updates {
		if p.Revision == 0 {
			_, err = staged.CreateProject(ctx, p)
		} else {
			_, err = staged.UpdateProject(ctx, p)
		}
		if err != nil {
			return err
		}
	}
	next, err := db.NextProjectRules(old, rules, slices.Collect(maps.Values(staged.projects)))
	if err != nil {
		return err
	}
	if replaceRules && next.Revision == old.Revision {
		next.Revision++
	}
	if unsorted != "" {
		for _, p := range staged.projects {
			if p.MasterDirectionID.String() == unsorted {
				return db.ErrProjectManagerBound
			}
		}
	}
	b.projects, tree.nodes, b.rules, b.unsortedManager = staged.projects, staged.tree.nodes, next, unsorted
	return nil
}
