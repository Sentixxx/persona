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
	return c.projectStore().InitializeProjectTree(ctx, c.host.Canonical(machine), cfg.main)
}

func (b *ProjectBook) ProjectTreeRoot(context.Context) (sessiontree.NodeKey, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.root, nil
}

func (b *ProjectBook) InitializeProjectTree(_ context.Context, machine, main string) error {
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
	return tree.WithLock(func(tx FallbackTreeTx) error {
		nodes := tx.Nodes()
		if !initial && key == b.root && nodes[key].Depth == 0 {
			return nil
		}
		oldNodes := nodes
		tx.SetNodes(maps.Clone(oldNodes))
		if n := tx.RegisterFilingNode(key, false); n.Depth != 0 {
			if _, err := tx.Reparent(key, sessiontree.NodeKey{}); err != nil {
				tx.SetNodes(oldNodes)
				return err
			}
		}
		if key == b.root {
			return nil
		}
		for _, n := range oldNodes {
			if n.ParentMachineID == b.root.MachineID && n.ParentSessionID == b.root.SessionID && sessiontree.KeyOf(n) != key {
				if _, err := tx.Reparent(sessiontree.KeyOf(n), key); err != nil {
					tx.SetNodes(oldNodes)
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
		b.root = key
		tx.SetProjectRoot(key)
		return nil
	})
}

// ProjectNodeKey parses a "session:<machine>/<session>" entity reference into a NodeKey.
func ProjectNodeKey(ref string) sessiontree.NodeKey { return projectNodeKey(ref) }

func projectNodeKey(ref string) sessiontree.NodeKey {
	raw, _ := strings.CutPrefix(ref, "session:")
	machine, session, _ := strings.Cut(raw, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

func (b *ProjectBook) projectTreeLocked() FallbackTree {
	if b.tree == nil {
		b.tree = newMemoryFallbackTree(nil)
	}
	if b.root.SessionID == "" {
		b.root = sessiontree.NodeKey{MachineID: "assistant", SessionID: "main"}
	}
	tree := b.tree
	_ = tree.WithLock(func(tx FallbackTreeTx) error {
		tx.Ensure()
		tx.RegisterFilingNode(b.root, false)
		tx.SetProjectRoot(b.root)
		return nil
	})
	return tree
}

func (b *ProjectBook) projectParentLocked(project assistantwire.ProjectID) sessiontree.NodeKey {
	if project == "" {
		return b.root
	}
	return projectNodeKey(b.projects[project].NodeKey)
}

func (b *ProjectBook) createProjectNodeLocked(p assistantwire.ProjectRecord) (string, error) {
	tree := b.projectTreeLocked()
	var ref string
	err := tree.WithLock(func(tx FallbackTreeTx) error {
		nodes := tx.Nodes()
		parent := nodes[b.projectParentLocked(p.ParentID)]
		n, err := sessiontree.PlanDormantProject(parent, proto.SessionTreeSpawnRequest{
			ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
			MachineID: b.root.MachineID, SessionID: "pn_" + randomHex(16),
			Title: p.Name, Description: p.Description, DefaultPool: p.DefaultPool, Instructions: p.Scope,
		}, p.CreatedAt)
		if err != nil {
			return err
		}
		if p.MasterDirectionID != "" {
			n.ResumeHandle = p.MasterDirectionID.String()
		}
		key := sessiontree.KeyOf(n)
		if _, exists := nodes[key]; exists {
			return sessiontree.ErrDuplicateNode
		}
		nodes[key] = n
		ref = string(n.EntityRef())
		return nil
	})
	return ref, err
}

func (b *ProjectBook) updateProjectNodeLocked(p assistantwire.ProjectRecord) error {
	tree := b.projectTreeLocked()
	return tree.WithLock(func(tx FallbackTreeTx) error {
		key := projectNodeKey(p.NodeKey)
		n, err := tx.Reparent(key, b.projectParentLocked(p.ParentID))
		if err != nil {
			return err
		}
		n.Title, n.Description, n.DefaultPool, n.Instructions = p.Name, p.Description, p.DefaultPool, p.Scope
		tx.Nodes()[key] = n
		return nil
	})
}

func (b *ProjectBook) resolveFilingSubjectLocked(subject db.ProjectSubject) (db.ProjectSubject, error) {
	kind, _ := subject.Canonical()
	if kind != "session" {
		return subject, nil
	}
	tree := b.projectTreeLocked()
	var resolved db.ProjectSubject
	err := tree.WithLock(func(tx FallbackTreeTx) error {
		var rerr error
		resolved, rerr = resolveMemoryFilingSubject(tx, subject)
		return rerr
	})
	return resolved, err
}

func resolveMemoryFilingSubject(tx FallbackTreeTx, subject db.ProjectSubject) (db.ProjectSubject, error) {
	return subject.ResolveSession(func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return tx.NodeByHandle(key.MachineID, key.SessionID), nil
		}
		if n, ok := tx.Nodes()[key]; ok {
			return &n, nil
		}
		return nil, nil
	})
}

func (b *ProjectBook) attachProjectSubjectLocked(subject db.ProjectSubject, a assistantwire.ProjectAssignment, before assistantwire.ProjectID) (string, error) {
	tree := b.projectTreeLocked()
	var ref string
	err := tree.WithLock(func(tx FallbackTreeTx) error {
		var target assistantwire.ProjectID
		if a.State == "assigned" {
			target = a.ProjectID
		}
		parent := b.projectParentLocked(target)
		kind, _ := subject.Canonical()
		if kind != "session" {
			ref = string(proto.SessionEntityRef(parent.MachineID, parent.SessionID))
			return nil
		}
		key := subject.SessionNode()
		if !db.ValidFilingNodeKey(key) {
			return db.ErrProjectSubject
		}
		nodes := tx.Nodes()
		n, exists := nodes[key]
		if !exists {
			n = tx.RegisterFilingNode(key, true)
		}
		if a.State == "assigned" || a.State == "held_out" || before != "" {
			if key == b.root || n.Kind == proto.SessionTreeKindProject && n.Depth != 0 {
				return db.ErrProjectSubject
			}
			if _, err := tx.Reparent(key, parent); err != nil {
				if !exists {
					delete(tx.Nodes(), key)
				}
				return err
			}
		}
		ref = string(n.EntityRef())
		return nil
	})
	return ref, err
}

func (b *ProjectBook) unfileProjectAliasLocked(a assistantwire.ProjectAssignment, keep string) {
	if a.State != "assigned" || a.PendingMove || a.NodeKey == "" || a.NodeKey == keep {
		return
	}
	tree := b.projectTreeLocked()
	_ = tree.WithLock(func(tx FallbackTreeTx) error {
		_, _ = tx.Reparent(projectNodeKey(a.NodeKey), b.root)
		return nil
	})
}

// ReparentFiling updates in-memory filing state atomically when a fallback tree node is reparented.
func (c *Component) ReparentFiling(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	return c.projects.reparentFiling(c.projects.tree, key, parent)
}

func (b *ProjectBook) reparentFiling(tree FallbackTree, key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if tree == nil {
		tree = b.projectTreeLocked()
	}
	var out proto.SessionTreeNode
	err := tree.WithLock(func(tx FallbackTreeTx) error {
		if key == b.root || sessiontree.IsProjectSessionID(key.SessionID) {
			return sessiontree.ErrInvalidState
		}
		subject, err := db.ResolveProjectSubject("session", db.ProjectSessionKey(key.MachineID, key.SessionID), nil)
		if err != nil {
			return err
		}
		subject, err = resolveMemoryFilingSubject(tx, subject)
		if err != nil {
			return err
		}
		key = subject.SessionNode()
		current, _ := b.projectSubjectRows(subject)
		if current.Locked {
			return sessiontree.ErrInvalidState
		}
		before, target := b.filingProjectLocked(tx, key), b.filingProjectLocked(tx, parent)
		next, changed, err := db.FilingAfterReparent(current, before, target, time.Now().UTC())
		if err != nil {
			return err
		}
		if changed && target != "" && b.projects[target].Status != "active" {
			return db.ErrProjectConflict
		}
		if !changed {
			out, err = tx.Reparent(key, parent)
			return err
		}

		oldNodes := tx.Nodes()
		tx.SetNodes(maps.Clone(oldNodes))
		n, err := tx.Reparent(key, parent)
		if err != nil {
			tx.SetNodes(oldNodes)
			return err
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
			if member == key || !tx.Below(member, key) {
				continue
			}
			dest := b.filingProjectLocked(tx, member)
			proposed, changed, err := db.FilingAfterReparent(a, a.ProjectID, dest, next.UpdatedAt)
			if err == nil && changed && dest != "" && b.projects[dest].Status != "active" {
				err = db.ErrProjectConflict
			}
			if err != nil {
				tx.SetNodes(oldNodes)
				return err
			}
			if changed {
				subject, err := db.ResolveProjectSubject("session", string(a.SubjectID), nil)
				if err == nil {
					subject, err = resolveMemoryFilingSubject(tx, subject)
				}
				if err != nil {
					tx.SetNodes(oldNodes)
					return err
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
		out = n
		return nil
	})
	return out, err
}

func (b *ProjectBook) recordReparentLocked(subject db.ProjectSubject, before assistantwire.ProjectID, next assistantwire.ProjectAssignment) {
	winner, losers := b.projectSubjectRows(subject)
	// The move already updated the tree, so remove aliases without moving it again.
	delete(b.assignments, [2]string{winner.SubjectKind, string(winner.SubjectID)})
	for _, loser := range losers {
		delete(b.assignments, [2]string{loser.SubjectKind, string(loser.SubjectID)})
		b.events = append(b.events, projectEvent{assignment: subject.Bind(next), from: loser.ProjectID, actor: db.ProjectAliasReconciliationActor, superseded: &loser})
	}
	b.recordLocked(subject, next, before, "tree_reparent")
}

func (b *ProjectBook) projectSessionHeldOutLocked(key sessiontree.NodeKey) bool {
	tree := b.projectTreeLocked()
	var held bool
	_ = tree.WithLock(func(tx FallbackTreeTx) error {
		nodes := tx.Nodes()
		for key.SessionID != "" {
			node, exists := nodes[key]
			if !exists {
				break
			}
			ref := string(node.EntityRef())
			for _, a := range b.assignments {
				if a.SubjectKind == "session" && a.NodeKey == ref && a.Locked && a.State == "held_out" {
					held = true
					return nil
				}
			}
			key = sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
		}
		return nil
	})
	return held
}

func (b *ProjectBook) filingProjectLocked(tx FallbackTreeTx, key sessiontree.NodeKey) assistantwire.ProjectID {
	nodes := tx.Nodes()
	for key.SessionID != "" {
		node := nodes[key]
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

func (b *ProjectBook) RegisterObservedSession(_ context.Context, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tree := b.projectTreeLocked()
	var changed bool
	err := tree.WithLock(func(tx FallbackTreeTx) error {
		nodes := tx.Nodes()
		key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
		if existing, found := nodes[key]; found {
			if !existing.Observed || parentKey == b.root || existing.ParentMachineID != b.root.MachineID || existing.ParentSessionID != b.root.SessionID {
				return nil
			}
			for _, filing := range b.assignments {
				if filing.SubjectKind == "session" && filing.NodeKey == string(existing.EntityRef()) && (filing.Locked || filing.State == "assigned") {
					return nil
				}
			}
			_, err := tx.Reparent(key, parentKey)
			changed = err == nil
			return err
		}
		parent, found := nodes[parentKey]
		if !found {
			return sessiontree.ErrParentNotFound
		}
		node, err := sessiontree.PlanObservedSession(parent, row, time.Now())
		if err == nil {
			nodes[key] = node
			changed = true
		}
		return err
	})
	return changed, err
}

func (b *ProjectBook) UnsortedProjectManager(_ context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unsortedManager, nil
}

func (b *ProjectBook) SaveProjectRouting(ctx context.Context, _, unsorted string, _ any, _, replaceRules bool,
	plan func([]assistantwire.ProjectRecord, assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error),
) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	tree := b.projectTreeLocked()
	return tree.WithLock(func(tx FallbackTreeTx) error {
		old := db.CloneProjectRuleset(b.rules)
		updates, rules, err := plan(slices.Collect(maps.Values(b.projects)), old)
		if err != nil {
			return err
		}
		staged := ProjectBook{
			root:     b.root,
			tree:     tx.NewStaged(maps.Clone(tx.Nodes())),
			projects: maps.Clone(b.projects),
		}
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
		var stagedNodes map[sessiontree.NodeKey]proto.SessionTreeNode
		_ = staged.tree.WithLock(func(stx FallbackTreeTx) error {
			stagedNodes = stx.Nodes()
			return nil
		})
		b.projects, b.rules, b.unsortedManager = staged.projects, next, unsorted
		tx.SetNodes(stagedNodes)
		return nil
	})
}
