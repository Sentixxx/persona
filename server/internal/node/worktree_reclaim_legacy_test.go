package node

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskBranchPrefix is the branch prefix of a task's own worktree (the manager's "task/<to-do id>").
const taskBranchPrefix = "task/"

// The refusals of worktree.reclaim; not_our_worktree and reclaim_branch never change for the folder, the others may.
const (
	reclaimNotOurs     = "not_our_worktree"
	reclaimBranch      = "reclaim_branch"
	reclaimDirty       = "reclaim_dirty"
	reclaimOperation   = "reclaim_operation"
	reclaimLocked      = "reclaim_locked"
	reclaimUnpushed    = "reclaim_unpushed"
	reclaimInUse       = "reclaim_in_use"
	reclaimBusyProcess = "reclaim_busy_process"
	reclaimFailed      = "reclaim_failed"
)

func (n *Node) worktreeReclaim(ctx context.Context, path, branch string) (proto.WorktreeReclaimed, error) {
	res, err := n.reclaimWorktree(ctx, path, branch)
	if err != nil {
		n.logf("worktree %s: kept, not reclaimed: %v", path, err)
	} else {
		n.logf("worktree %s: reclaimed for its closed task (branch %s kept)", res.Path, res.Branch)
	}
	return res, err
}

func (n *Node) reclaimWorktree(ctx context.Context, path, branch string) (proto.WorktreeReclaimed, error) {
	var res proto.WorktreeReclaimed
	p := proto.ExpandHome(strings.TrimSpace(path), n.home)
	branch = strings.TrimSpace(branch)
	if p == "" || !filepath.IsAbs(p) {
		return res, refusal(reclaimNotOurs, "this folder is not a worktree Persona made", nil)
	}
	if err := n.guardBackendDeletion(p); err != nil {
		return res, err
	}
	if !strings.HasPrefix(branch, taskBranchPrefix) || len(branch) == len(taskBranchPrefix) {
		return res, refusal(reclaimBranch, "only a task's own branch (task/…) is reclaimed", map[string]any{"branch": branch})
	}
	st, err := n.worktreeStatusOn(ctx, "", p, nil, false)
	if err != nil {
		return res, refusal(reclaimFailed, err.Error(), nil)
	}
	if !st.Worktree || !st.Ours || st.Root == "" || realPath(filepath.Clean(p)) != realPath(st.Path) {
		return res, refusal(reclaimNotOurs, "this folder is not a worktree Persona made", nil)
	}
	if st.Branch != branch {
		return res, refusal(reclaimBranch, "the worktree is on another branch", map[string]any{"branch": st.Branch, "want": branch})
	}
	res.Path, res.Branch = st.Path, st.Branch
	common, err := absGit(ctx, st.Path, "--git-common-dir")
	if err != nil || managedworkspace.NoLinks(st.Path) != nil || managedworkspace.CheckRegistration(ctx, st.Path, common, false) != "" {
		return res, refusal(reclaimNotOurs, "the worktree registration could not be verified", nil)
	}
	if code := managedworkspace.ReclaimProblem(ctx, st.Path, common); code != "" {
		switch code {
		case "git_operation_in_progress":
			return res, refusal(reclaimOperation, "a git operation is under way in the worktree", nil)
		case "worktree_locked":
			return res, refusal(reclaimLocked, "the worktree is locked", nil)
		case "worktree_dirty", "worktree_ignored_files", "worktree_index_unverified":
			return res, refusal(reclaimDirty, "the worktree has changes or local files", nil)
		default:
			return res, refusal(reclaimFailed, "the worktree could not be inspected", nil)
		}
	}
	head, err := managedworkspace.ReadGit(ctx, st.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return res, refusal(reclaimFailed, "the worktree commit could not be inspected", nil)
	}
	listing, err := gitTimed(ctx, common, time.Minute, "ls-remote", "--symref", "--", "origin", "HEAD", "refs/heads/*")
	if err != nil || managedworkspace.VerifyUpstreamHead(ctx, common, head, listing, nil) != "" {
		return res, refusal(reclaimUnpushed, "the worktree commit could not be verified on origin", nil)
	}
	if n.agentRunsIn(st.Path) || n.workspaceTerminalIn(st.Path) {
		return res, refusal(reclaimInUse, "an agent still runs in this worktree", nil)
	}
	if busy, err := processCwdsIn(ctx, st.Path); err != nil || busy {
		data := map[string]any{}
		if err != nil {
			data["error"] = err.Error()
		}
		return res, refusal(reclaimBusyProcess, "a process still works in this worktree, or the node could not tell", data)
	}
	if current, err := managedworkspace.ReadGit(ctx, st.Path, "rev-parse", "--verify", "HEAD^{commit}"); err != nil || current != head || managedworkspace.ReclaimProblem(ctx, st.Path, common) != "" {
		return res, refusal(reclaimDirty, "the worktree changed during verification", nil)
	}
	removed, err := n.worktreeRemove(ctx, "", st.Path, false, false)
	if err != nil {
		return res, err
	}
	if !removed.Removed {
		return res, refusal(reclaimFailed, "the worktree was not removed", nil)
	}
	res.Removed = true
	if _, err := git(ctx, st.Root, "worktree", "prune"); err != nil {
		n.logf("worktree %s: removed, but git worktree prune failed: %s", st.Path, gitFailure(err))
	}
	return res, nil
}
