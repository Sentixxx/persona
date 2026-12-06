package nodegraphwire

import "testing"

func TestNodeIDRoundTrip(t *testing.T) {
	cases := []NodeID{
		SessionNodeID("box", "s-1"),
		ProjectNodeID("work"),
		PoolNodeID("gpu"),
		TodoNodeID("todo-1"),
		MachineNodeID("box"),
		RepoNodeID("box", "/src/app"),
		WorktreeNodeID("box", "/worktrees/w1"),
		InboxItemNodeID("inbox-1"),
		ChannelNodeID("github", "org/repo#1"),
		ExternalNodeID(),
	}
	for _, want := range cases {
		got, err := ParseNodeID(want.String())
		if err != nil {
			t.Fatalf("ParseNodeID(%q): %v", want.String(), err)
		}
		if got != want {
			t.Fatalf("ParseNodeID(%q) = %+v, want %+v", want.String(), got, want)
		}
	}
	for _, bad := range []string{"", "session", "session:box", ":box:s", "session:box:"} {
		if _, err := ParseNodeID(bad); err == nil {
			t.Fatalf("ParseNodeID(%q) unexpectedly succeeded", bad)
		}
	}
	if !(NodeID{}).IsZero() {
		t.Fatal("zero NodeID should report IsZero")
	}
	if SessionNodeID("box", "s").IsZero() {
		t.Fatal("non-zero NodeID should not report IsZero")
	}
}
