package projection_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEffectiveProject(t *testing.T) {
	p := proto.SessionTreeNode{MachineID: "assistant", SessionID: "pn_top", Kind: proto.SessionTreeKindProject}
	nested := proto.SessionTreeNode{MachineID: "assistant", SessionID: "pn_nested", Kind: proto.SessionTreeKindProject, ParentMachineID: p.MachineID, ParentSessionID: p.SessionID}
	other := proto.SessionTreeNode{MachineID: "assistant", SessionID: "pn_other", Kind: proto.SessionTreeKindProject}
	worker := func(parent proto.SessionTreeNode, id string) proto.SessionTreeNode {
		return proto.SessionTreeNode{MachineID: "box", SessionID: id, ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID}
	}
	catalog := []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "top", MasterDirectionID: "lead0001"}, NodeKey: string(p.EntityRef())}, {ProjectSpec: assistantwire.ProjectSpec{ID: "nested"}, NodeKey: string(nested.EntityRef())}, {ProjectSpec: assistantwire.ProjectSpec{ID: "other"}, NodeKey: string(other.EntityRef())}}
	tree := projection.Projects([]proto.SessionTreeNode{p, nested, other}, catalog)
	cases := []struct {
		name, own, direction string
		bound                []proto.SessionTreeNode
		want                 assistantwire.ProjectID
	}{
		{"under project", "old", "", []proto.SessionTreeNode{worker(p, "a")}, "top"},
		{"nearest nested", "old", "", []proto.SessionTreeNode{worker(nested, "a")}, "nested"},
		{"bound manager", "", "", []proto.SessionTreeNode{nested}, "nested"},
		{"own attachment", "kb-slug", "", nil, "kb-slug"},
		{"direction attachment", "", "lead0001", nil, "top"},
		{"legacy direction", "", "lead0002", nil, "lead0002"},
		{"no attachment", "", "", nil, ""},
		{"shared ancestor", "old", "", []proto.SessionTreeNode{worker(nested, "a"), worker(p, "b")}, "top"},
		{"different projects", "old", "", []proto.SessionTreeNode{worker(p, "a"), worker(other, "b")}, "old"},
		{"different projects unassigned", "", "", []proto.SessionTreeNode{worker(p, "a"), worker(other, "b")}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := projection.EffectiveProject(projection.Attachment(tc.own, tc.direction), tc.bound, tree); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
