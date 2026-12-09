package supervisionadapt_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTreeSupervisorResolvesDurableAndRuntimeAliases(t *testing.T) {
	nodes := []supervisionwire.NodeRecord{
		{SessionTreeNode: proto.SessionTreeNode{MachineID: "hub", SessionID: "main"}, Assistant: true, Supervisor: "main"},
		{SessionTreeNode: proto.SessionTreeNode{MachineID: "assistant", SessionID: "project:one", ParentMachineID: "hub", ParentSessionID: "main", RuntimeMachine: "computer", ResumeHandle: "manager-resume"}, Assistant: true, Supervisor: "project:one"},
		{SessionTreeNode: proto.SessionTreeNode{MachineID: "computer", SessionID: "durable-worker", ParentMachineID: "assistant", ParentSessionID: "project:one", ResumeHandle: "worker-resume"}},
	}
	nodes[2].SupervisorAliases = []string{"computer/retired-worker"}
	for _, bound := range [][2]string{{"computer", "durable-worker"}, {"computer", "worker-resume"}, {"computer", "retired-worker"}} {
		got, err := supervisionadapt.TreeSupervisor(supervisionadapt.Record{Nodes: nodes, Bound: [][2]string{bound}})
		if err != nil || got.Supervisor != "project:one" || got.Machine != "assistant" || got.Session != "project:one" {
			t.Fatalf("alias changed persistent owner: %+v %v", got, err)
		}
	}
	before := append([]supervisionwire.NodeRecord(nil), nodes...)
	// A resumed parent may also occur in imported topology; it resolves through
	// the same unique alias index, across runtime machines.
	nodes[2].ParentMachineID, nodes[2].ParentSessionID = "computer", "manager-resume"
	got, err := supervisionadapt.TreeSupervisor(supervisionadapt.Record{Nodes: nodes, Bound: [][2]string{{"computer", "worker-resume"}}})
	if err != nil || got.Supervisor != "project:one" {
		t.Fatalf("parent alias: %+v %v", got, err)
	}
	nodes[2] = before[2]
	if !reflect.DeepEqual(before, nodes) {
		t.Fatal("resolver mutated topology")
	}
	duplicate := nodes[2]
	duplicate.SessionID = "another-worker"
	nodes = append(nodes, duplicate)
	got, err = supervisionadapt.TreeSupervisor(supervisionadapt.Record{Nodes: nodes, Bound: [][2]string{{"computer", "worker-resume"}}})
	if err != nil || got.Status != "broken_tree" || got.Supervisor != "" {
		t.Fatalf("ambiguous alias selected a node: %+v %v", got, err)
	}
}
