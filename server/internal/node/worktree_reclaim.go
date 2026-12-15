package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

func init() { nodeRPC("worktree.reclaim", (*Node).worktreeReclaimRPC) }

type worktreeReclaimParams struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

func (*Node) worktreeReclaimRPC(context.Context, worktreeReclaimParams) (proto.WorktreeReclaimed, error) {
	return proto.WorktreeReclaimed{}, refusal("unsupported", "worktree.reclaim is no longer supported. Upgrade the Manager.", nil)
}
