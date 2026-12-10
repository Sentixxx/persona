package projection

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProjectAttachment retains the two existing stored placement fields.
type ProjectAttachment struct{ project, direction string }

func Attachment(project, direction string) ProjectAttachment {
	return ProjectAttachment{project, direction}
}

// ProjectTree is one read's topology and catalog, indexed by durable node keys.
type ProjectTree struct {
	nodes      map[proto.EntityRef]proto.SessionTreeNode
	projects   map[proto.EntityRef]assistantwire.ProjectID
	directions map[string]assistantwire.ProjectID
}

func Projects(nodes []proto.SessionTreeNode, catalog []assistantwire.ProjectRecord) ProjectTree {
	t := ProjectTree{nodes: map[proto.EntityRef]proto.SessionTreeNode{}, projects: map[proto.EntityRef]assistantwire.ProjectID{}, directions: map[string]assistantwire.ProjectID{}}
	for _, n := range nodes {
		t.nodes[n.EntityRef()] = n
	}
	for _, p := range catalog {
		t.projects[proto.EntityRef(p.NodeKey)] = p.ID
		if p.MasterDirectionID != "" {
			t.directions[p.MasterDirectionID.String()] = p.ID
		}
	}
	return t
}

// EffectiveProject chooses the nearest catalog project common to every bound
// node's ancestry (including the bound node). Sibling subprojects use their
// shared project; unrelated/unscoped bindings fall back to the stored attachment.
// Project and direction fields are read only; no placement is rewritten.
func EffectiveProject(todo ProjectAttachment, boundNodes []proto.SessionTreeNode, tree ProjectTree) assistantwire.ProjectID {
	var candidates []assistantwire.ProjectID
	for i, node := range boundNodes {
		path := []assistantwire.ProjectID{}
		seen := map[proto.EntityRef]bool{}
		for {
			ref := node.EntityRef()
			if seen[ref] {
				break
			}
			seen[ref] = true
			if id := tree.projects[ref]; node.Kind == proto.SessionTreeKindProject && id != "" {
				path = append(path, id)
			}
			parent, ok := tree.nodes[node.ParentEntityRef()]
			if !ok {
				break
			}
			node = parent
		}
		if i == 0 {
			candidates = path
			continue
		}
		common := map[assistantwire.ProjectID]bool{}
		for _, id := range path {
			common[id] = true
		}
		kept := candidates[:0]
		for _, id := range candidates {
			if common[id] {
				kept = append(kept, id)
			}
		}
		candidates = kept
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	if p := strings.TrimSpace(todo.project); p != "" {
		return assistantwire.ProjectID(p)
	}
	d := strings.TrimSpace(todo.direction)
	if p := tree.directions[d]; p != "" {
		return p
	}
	return assistantwire.ProjectID(d)
}
