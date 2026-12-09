package supervision_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/agentref/agentrefadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

type resolution struct {
	name string
	ref  agentref.Ref
}

func (r *resolution) VisitResolution(s supervision.Result, ref opt.Option[agentref.Ref]) {
	s.Accept(r)
	ref.Match(func(v agentref.Ref) { r.ref = v }, func() {})
}
func (r *resolution) VisitChosen()           { r.name = "chosen" }
func (r *resolution) VisitUnbound()          { r.name = "unbound" }
func (r *resolution) VisitNoAncestor()       { r.name = "no_ancestor" }
func (r *resolution) VisitNoCommonAncestor() { r.name = "no_common_ancestor" }
func (r *resolution) VisitBrokenTree()       { r.name = "broken_tree" }

func TestTreeSupervisor(t *testing.T) {
	var noRef agentref.Ref
	ref := func(id string) agentref.Ref { return domaintest.Ok(t, agentref.ParseRef("computer", id)) }
	node := func(id, parent string, assistant bool, availability supervision.Availability) supervision.Node {
		p := opt.None[agentref.Ref]()
		if parent != "" {
			p = opt.Some(ref(parent))
		}
		role := supervision.RoleWorker()
		if assistant {
			role = supervision.RoleAssistant()
		}
		return domaintest.Ok(t, supervision.NewNode(ref(id), p, role, availability))
	}
	a := supervision.AvailabilityAvailable()
	main := node("main", "", true, a)
	manager := node("project-manager", "main", true, a)
	leader := node("task-leader", "project-manager", true, a)
	work := node("work", "task-leader", false, a)
	for _, tc := range []struct {
		name         string
		bound        []string
		nodes        []supervision.Node
		want, status string
	}{
		{"project manager", []string{"work"}, []supervision.Node{main, manager, node("work", "project-manager", false, a)}, "project-manager", "chosen"},
		{"task leader", []string{"work"}, []supervision.Node{main, manager, leader, work}, "task-leader", "chosen"},
		{"Main", []string{"work"}, []supervision.Node{main, node("work", "main", false, a)}, "main", "chosen"},
		{"unbound", nil, []supervision.Node{main}, "", "unbound"},
		{"different projects common Main", []string{"work", "other-work"}, []supervision.Node{main, manager, node("other-manager", "main", true, a), node("work", "project-manager", false, a), node("other-work", "other-manager", false, a)}, "main", "chosen"},
		{"different roots", []string{"work", "other-work"}, []supervision.Node{main, node("other-main", "", true, a), node("work", "main", false, a), node("other-work", "other-main", false, a)}, "", "no_common_ancestor"},
		{"hibernated manager", []string{"work"}, []supervision.Node{main, node("project-manager", "main", true, supervision.AvailabilityHibernated()), node("work", "project-manager", false, a)}, "project-manager", "chosen"},
		{"archived manager", []string{"work"}, []supervision.Node{main, node("project-manager", "main", true, supervision.AvailabilityArchived()), node("work", "project-manager", false, a)}, "main", "chosen"},
		{"no eligible ancestor", []string{"work"}, []supervision.Node{node("main", "", true, supervision.AvailabilityArchived()), node("work", "main", false, a)}, "", "no_ancestor"},
		{"duplicate bindings", []string{"work", "work"}, []supervision.Node{main, node("work", "main", false, a)}, "main", "chosen"},
		{"strict ancestor", []string{"project-manager"}, []supervision.Node{main, manager}, "main", "chosen"},
		{"missing node", []string{"missing"}, []supervision.Node{main}, "", "broken_tree"},
		{"missing parent", []string{"work"}, []supervision.Node{node("work", "missing", false, a)}, "", "broken_tree"},
		{"cycle", []string{"work"}, []supervision.Node{node("work", "loop", false, a), node("loop", "work", true, a)}, "", "broken_tree"},
		{"one broken binding cannot be ignored", []string{"work", "missing"}, []supervision.Node{main, node("work", "main", false, a)}, "", "broken_tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := domaintest.Ok(t, supervision.NewTree(tc.nodes))
			for _, reverse := range []bool{false, true} {
				var refs []agentref.Ref
				for i := range tc.bound {
					index := i
					if reverse {
						index = len(tc.bound) - 1 - i
					}
					refs = append(refs, ref(tc.bound[index]))
				}
				bound := domaintest.Ok(t, supervision.NewBoundNodes(refs))
				got := resolution{}
				domaintest.Ok(t, supervision.TreeSupervisor(bound, tree)).Accept(&got)
				if got.name != tc.status {
					t.Fatalf("status=%s, want %s", got.name, tc.status)
				}
				if tc.want == "" {
					if got.ref != noRef {
						t.Fatal("invented a supervisor")
					}
				} else if w := agentrefadapt.Wire(got.ref); w.SessionID != tc.want {
					t.Fatalf("supervisor=%s, want %s", w.SessionID, tc.want)
				}
			}
		})
	}
}

func TestTreeOwnsItsInputs(t *testing.T) {
	main := domaintest.Ok(t, agentref.ParseRef("computer", "main"))
	work := domaintest.Ok(t, agentref.ParseRef("computer", "work"))
	nodes := []supervision.Node{domaintest.Ok(t, supervision.NewNode(main, opt.None[agentref.Ref](), supervision.RoleAssistant(), supervision.AvailabilityAvailable())), domaintest.Ok(t, supervision.NewNode(work, opt.Some(main), supervision.RoleWorker(), supervision.AvailabilityAvailable()))}
	refs := []agentref.Ref{work}
	tree := domaintest.Ok(t, supervision.NewTree(nodes))
	bound := domaintest.Ok(t, supervision.NewBoundNodes(refs))
	var zero supervision.Node
	nodes[0] = zero
	refs[0] = main
	got := resolution{}
	domaintest.Ok(t, supervision.TreeSupervisor(bound, tree)).Accept(&got)
	if got.name != "chosen" || !got.ref.IsSame(main) {
		t.Fatal("caller mutation changed the immutable input")
	}
}
