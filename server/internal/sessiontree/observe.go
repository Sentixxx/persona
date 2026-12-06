package sessiontree

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// PlanObservedSession adds a session that already exists outside the tree's
// runtime scheduler. Execution depth and capacity limit launches. The observed
// topology is bounded by the hard depth limit.
func PlanObservedSession(parent proto.SessionTreeNode, row proto.Session, now time.Time) (proto.SessionTreeNode, error) {
	policy, err := AttenuatePolicy(parent.Policy, nil)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	title := strings.TrimSpace(row.Title)
	if proto.IsShellPromptTitle(title) {
		title = ""
	}
	node, err := ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: row.MachineID, SessionID: row.SessionID, Title: title, Repo: row.RepoRoot, Policy: &policy,
	}, now)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if parent.Depth >= HardMaxDepth {
		return proto.SessionTreeNode{}, ErrMaxDepthExceeded
	}
	node.Observed = true
	node.ObservedActivityAt = row.UpdatedAt.UTC()
	if row.Archived {
		node.State = proto.SessionTreeStateArchived
	} else {
		node.State = liveSessionToTreeState(row)
	}
	node.ParentMachineID, node.ParentSessionID = parent.MachineID, parent.SessionID
	node.RootMachineID, node.RootSessionID = parent.RootMachineID, parent.RootSessionID
	node.Depth = parent.Depth + 1
	node.Workspace.BaseCWD = cmp.Or(row.Cwd, row.WorkspaceCwd)
	if started := row.StartedAt(); !started.IsZero() {
		node.CreatedAt = started.UTC()
	}
	return node, nil
}
