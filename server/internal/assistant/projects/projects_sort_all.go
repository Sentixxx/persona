package projects

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (c *Component) projectSortAllHandler(k seam.Kernel) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		var input struct {
			DryRun *bool `json:"dry_run"`
		}
		if err := decodeOptionalBody(w, r, &input, 4<<10); err != nil {
			writeProjectBodyError(w, err)
			return
		}
		if input.DryRun == nil {
			writeProjectInputError(w, "project.invalid_input")
			return
		}
		out, err := c.sortAllProjects(r.Context(), *input.DryRun)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		apierr.WriteJSON(w, out)
	}
}

func (c *Component) sortAllProjects(ctx context.Context, dryRun bool) (assistantwire.ProjectSortResult, error) {
	c.sorting.pass.Lock()
	defer c.sorting.pass.Unlock()
	out := assistantwire.ProjectSortResult{Moves: []assistantwire.ProjectSortMove{}}
	store := c.projectStore()
	pass, err := c.projectRulePass(ctx, store)
	if err != nil {
		return out, err
	}
	pass.movesOnly = true
	nodes, err := c.projectInventoryNodes(ctx, store)
	if err != nil {
		return out, err
	}
	pass.nodes = make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(nodes))
	pass.trees = make(map[sessiontree.NodeKey][]proto.SessionTreeNode)
	for _, node := range nodes {
		key := sessiontree.KeyOf(node)
		pass.nodes[key] = node
		root := sessiontree.NodeKey{MachineID: node.RootMachineID, SessionID: node.RootSessionID}
		pass.trees[root] = append(pass.trees[root], node)
	}
	defer func() {
		if pass.changed {
			c.broadcastTreeChanged(ctx)
		}
	}()
	seen := make(map[projectSortKey]bool)
	err = c.walkProjectSubjects(ctx, store, func(key projectSortKey) error {
		subject, err := c.projectSubject(key.kind, key.id)
		if err != nil {
			return err
		}
		if key.kind == "session" {
			node, err := pass.sessionSubjectNode(ctx, subject)
			if err != nil {
				return err
			}
			if node != nil {
				key.id = db.ProjectSessionKey(node.MachineID, node.SessionID)
			}
		}
		if seen[key] {
			return nil
		}
		seen[key] = true
		root, err := pass.isRoot(ctx, subject)
		if err != nil || !root {
			return err
		}
		out.Scanned++
		record, err := pass.projectAttributes(ctx, subject)
		if err != nil || record == nil {
			return err
		}
		move, err := pass.sortSubject(ctx, *record, dryRun)
		if err == nil && move != nil {
			out.Moves = append(out.Moves, *move)
			out.Moved++
		}
		return err
	})
	return out, err
}

func (p *projectSortPass) isRoot(ctx context.Context, subject db.ProjectSubject) (bool, error) {
	kind, id := subject.Canonical()
	switch kind {
	case "session":
		node, err := p.sessionSubjectNode(ctx, subject)
		return err == nil && p.isSessionRoot(node), err
	case "inbox_item":
		item, err := p.service.host.ProjectInboxItem(ctx, string(id))
		return item != nil && item.parentKind == "", err
	default:
		return true, nil
	}
}

func (p *projectSortPass) sessionSubjectNode(ctx context.Context, subject db.ProjectSubject) (*proto.SessionTreeNode, error) {
	var ref [2]string
	_, id := subject.Canonical()
	if err := json.Unmarshal([]byte(id), &ref); err != nil {
		return nil, err
	}
	return p.projectSessionNode(ctx, ref[0], ref[1])
}

func (p *projectSortPass) isSessionRoot(node *proto.SessionTreeNode) bool {
	if node == nil {
		return true
	}
	key := sessiontree.KeyOf(*node)
	if key == p.root || sessiontree.IsProjectSessionID(key.SessionID) {
		return false
	}
	parent := sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
	return parent.SessionID == "" || parent == p.root || slices.ContainsFunc(p.projects, func(project assistantwire.ProjectRecord) bool {
		return projectNodeKey(project.NodeKey) == parent
	})
}

func (p *projectSortPass) canFileSession(ctx context.Context, subject db.ProjectSubject, destination assistantwire.ProjectID, dryRun bool) (bool, error) {
	node, err := p.sessionSubjectNode(ctx, subject)
	if err != nil || !p.isSessionRoot(node) {
		return false, err
	}
	if p.movesOnly {
		fits, err := p.canMoveSession(ctx, node, destination, false)
		if err != nil || !fits {
			return false, err
		}
	}
	if dryRun {
		return true, nil
	}
	// A missing handle can acquire a durable node while the sorter is deciding where to file it. Re-resolve before
	// writing; the snapshot reloads once it is older than graphSnapshotMaxAge, which bounds how stale this check can be.
	fresh, err := p.sessionSubjectNode(ctx, subject)
	if err != nil || !p.isSessionRoot(fresh) || (fresh == nil) != (node == nil) {
		return false, err
	}
	if fresh != nil && sessiontree.KeyOf(*fresh) != sessiontree.KeyOf(*node) {
		return false, nil
	}
	if p.movesOnly {
		return p.canMoveSession(ctx, fresh, destination, true)
	}
	return true, nil
}

// canMoveSession uses the same planner as the committing store.
func (p *projectSortPass) canMoveSession(ctx context.Context, node *proto.SessionTreeNode, destination assistantwire.ProjectID, fresh bool) (bool, error) {
	if node == nil {
		return true, nil
	}
	parent := p.root
	if destination != "" {
		for _, project := range p.projects {
			if project.ID == destination {
				parent = projectNodeKey(project.NodeKey)
				break
			}
		}
	}
	root := sessiontree.NodeKey{MachineID: node.RootMachineID, SessionID: node.RootSessionID}
	next, found := p.nodes[parent]
	tree := p.trees[root]
	if fresh {
		var err error
		next, tree, err = p.loadMoveTree(ctx, root, parent)
		if err != nil {
			return false, err
		}
	} else if !found {
		return false, db.ErrProjectConflict
	}
	_, err := sessiontree.ReparentSubtree(tree, sessiontree.KeyOf(*node), &next, time.Now())
	if errors.Is(err, sessiontree.ErrMaxDepthExceeded) || errors.Is(err, sessiontree.ErrCycleDetected) {
		return false, nil
	}
	return err == nil, err
}

func (p *projectSortPass) loadMoveTree(ctx context.Context, root, parent sessiontree.NodeKey) (proto.SessionTreeNode, []proto.SessionTreeNode, error) {
	next, err := p.snapshot.lookup(ctx, parent, false)
	if err != nil || next == nil {
		return proto.SessionTreeNode{}, nil, cmp.Or(err, db.ErrProjectConflict)
	}
	if store, ok := p.service.host.Store().(interface {
		SessionTreeListByRoot(context.Context, string, string) ([]proto.SessionTreeNode, error)
	}); ok {
		tree, err := store.SessionTreeListByRoot(ctx, root.MachineID, root.SessionID)
		return *next, tree, err
	}
	if err := p.snapshot.load(ctx); err != nil {
		return proto.SessionTreeNode{}, nil, err
	}
	return *next, sessiontree.FilterNodesByRoot(p.snapshot.nodes, root.MachineID, root.SessionID), nil
}
