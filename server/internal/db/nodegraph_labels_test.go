package db

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGraphLabelsFromTreeIncludesRuntimeMachine(t *testing.T) {
	n := proto.SessionTreeNode{
		MachineID:      "local",
		SessionID:      "pn_remote",
		Kind:           proto.SessionTreeKindProject,
		RuntimeMachine: "mac",
	}
	labels := graphLabelsFromTree(n, false)
	if got := labels["runtime_machine"]; got != "mac" {
		t.Fatalf("expected runtime_machine=mac, got %q", got)
	}
}
