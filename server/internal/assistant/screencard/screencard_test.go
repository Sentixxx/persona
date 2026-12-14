package screencard

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestCommandApprovalCoverageRequiresTheSamePaneAndCommand(t *testing.T) {
	native := proto.Interaction{MachineID: "mac", SessionID: "child", ToolName: "Bash", Summary: "git status"}
	terminal := proto.Interaction{MachineID: "mac", SessionID: "root"}
	command := &screen.CodexApprovalDialog{Command: "git status"}
	for _, tc := range []struct {
		name, pane, parent, root string
		want                     bool
	}{
		{"same pane", "a", "", "", true},
		{"native child with no pane", "", "root", "root", true},
		{"unlisted intermediate thread", "", "middle", "root", true},
		{"separate child pane", "b", "root", "root", false},
		{"no relationship", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := SessionIndex([]proto.Session{
				{SessionID: "root", Agent: "codex", PaneID: "a"},
				{SessionID: "child", Agent: "codex", PaneID: tc.pane, ParentSessionID: tc.parent, RootSessionID: tc.root},
			})
			if got := CoversApproval(native, terminal, command, rows); got != tc.want {
				t.Fatalf("coverage = %v, want %v", got, tc.want)
			}
			if CoversApproval(native, terminal, nil, rows) ||
				CoversApproval(native, terminal, &screen.CodexApprovalDialog{Command: "git diff"}, rows) {
				t.Fatal("native approval covers an unrelated dialog")
			}
			otherMachine := terminal
			otherMachine.MachineID = "another"
			if CoversApproval(native, otherMachine, command, rows) {
				t.Fatal("native approval covers another machine")
			}
		})
	}
}
