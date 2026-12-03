package assistant

import (
	"cmp"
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

func (s *Service) initializeProjectTree(ctx context.Context) error {
	cfg, _ := s.settingsLastGood(ctx)
	machine := cfg.mainRouteMachine()
	if machine == "" && s.hub != nil {
		machine = s.hello(ctx).Assistant.MachineID
	}
	return s.projectStore().InitializeProjectTree(ctx, s.canonical(machine), cfg.Main)
}

func (b *projectBook) InitializeProjectTree(_ context.Context, machine, main string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.root.SessionID == "" {
		b.root = sessiontree.NodeKey{MachineID: cmp.Or(machine, "assistant"), SessionID: cmp.Or(main, "main")}
	}
	tree := b.projectTreeLocked()
	if machine != "" && main == "" && b.root.MachineID == "assistant" && b.root.SessionID == "main" {
		main = "main"
	}
	if machine == "" || main == "" {
		return nil
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: main}
	if key == b.root {
		return nil
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	oldNodes := tree.nodes
	tree.nodes = maps.Clone(oldNodes)
	if n := tree.registerFilingNodeLocked(key, false); n.Depth != 0 {
		if _, err := tree.reparentLocked(key, sessiontree.NodeKey{}); err != nil {
			tree.nodes = oldNodes
			return err
		}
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

func (b *projectBook) attachProjectSubjectLocked(subject db.ProjectSubject, a assistantwire.ProjectAssignment, before assistantwire.ProjectID) (string, error) {
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	var target assistantwire.ProjectID
	if a.State == "assigned" {
		target = a.ProjectID
	}
	parent := b.projectParentLocked(target)
	kind, id := subject.Canonical()
	if kind != "session" {
		return string(proto.SessionEntityRef(parent.MachineID, parent.SessionID)), nil
	}
	var ref [2]string
	if err := json.Unmarshal([]byte(id), &ref); err != nil {
		return "", err
	}
	key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
	hint := projectNodeKey(a.NodeKey)
	if hint.SessionID == key.SessionID && slices.Contains(subject.StorageIDs(), db.ProjectSessionKey(hint.MachineID, hint.SessionID)) {
		key = hint
	}
	if _, exists := tree.nodes[key]; !exists {
		for _, alias := range subject.StorageIDs() {
			var other [2]string
			if alias == string(id) || json.Unmarshal([]byte(alias), &other) != nil {
				continue
			}
			aliasKey := sessiontree.NodeKey{MachineID: other[0], SessionID: other[1]}
			if _, exists := tree.nodes[aliasKey]; exists {
				key = aliasKey
				break
			}
		}
	}
	n, exists := tree.nodes[key]
	if !exists {
		var latest time.Time
		aliases := subject.StorageIDs()
		for k, candidate := range tree.nodes {
			if candidate.ResumeHandle == ref[1] && slices.Contains(aliases, db.ProjectSessionKey(k.MachineID, ref[1])) &&
				(!exists || candidate.UpdatedAt.After(latest)) {
				n, key, exists, latest = candidate, k, true, candidate.UpdatedAt
			}
		}
	}
	if sessiontree.IsProjectSessionID(key.SessionID) {
		return "", db.ErrProjectSubject
	}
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
	if a.State != "assigned" || a.NodeKey == "" || a.NodeKey == keep {
		return
	}
	tree := b.projectTreeLocked()
	tree.mu.Lock()
	defer tree.mu.Unlock()
	_, _ = tree.reparentLocked(projectNodeKey(a.NodeKey), b.root)
}
