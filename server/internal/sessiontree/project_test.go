package sessiontree_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestNearestProject(t *testing.T) {
	outer := sessiontree.NodeKey{MachineID: "box", SessionID: "outer"}
	inner := sessiontree.NodeKey{MachineID: "box", SessionID: "inner"}
	worker := sessiontree.NodeKey{MachineID: "box", SessionID: "worker"}
	child := sessiontree.NodeKey{MachineID: "other", SessionID: "child"}
	parents := map[sessiontree.NodeKey]sessiontree.NodeKey{child: worker, worker: inner, inner: outer}
	projects := map[sessiontree.NodeKey]bool{outer: true, inner: true}
	if project, held := sessiontree.NearestProject(child, parents, projects, nil); held || project != inner {
		t.Fatalf("nearest project = %+v, held out = %v", project, held)
	}
	if project, held := sessiontree.NearestProject(child, parents, projects, map[sessiontree.NodeKey]bool{worker: true}); !held || project.SessionID != "" {
		t.Fatalf("walk crossed hold-out: project %+v, held out = %v", project, held)
	}
}
