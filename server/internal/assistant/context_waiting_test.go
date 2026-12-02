package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The count the apps say while a message waits ("{n} 件在等你") is what the snapshot itself holds for the owner:
// agents stopped on them, work waiting for their nod and unanswered questions; nothing made up, nothing else.
func TestWaitingOnOwnerCountsOnlyOwnerCalls(t *testing.T) {
	if got := waitingOnOwner(prompts.Snapshot{}); got != 0 {
		t.Fatalf("empty snapshot = %d", got)
	}
	snap := prompts.Snapshot{
		Needs:     make([]prompts.SnapshotAgent, 2),
		Awaiting:  make([]prompts.SnapshotAgent, 1),
		Approvals: make([]prompts.SnapshotApproval, 1),
		Asked:     make([]prompts.SnapshotAsked, 1),
		// not the owner's call: working, done, unread, waiting in the background
		Working: make([]prompts.SnapshotAgent, 4),
		Done:    make([]prompts.SnapshotAgent, 3),
		Unread:  []prompts.SnapshotAgent{{AsksUser: true}, {}, {}},
		Waiting: make([]prompts.SnapshotAgent, 5),
	}
	if got := waitingOnOwner(snap); got != 6 {
		t.Fatalf("waitingOnOwner = %d, want 6", got)
	}
}
