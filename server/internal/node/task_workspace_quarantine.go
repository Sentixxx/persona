package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/node/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const reclaimQuarantined = "reclaim_quarantined"

func (n *Node) recoverWorkspaceQuarantines(ctx context.Context) {
	if !n.safeWorkspaceReclaim() || n.dir == "" {
		return
	}
	control, err := n.workspaceControlDir("task-workspaces")
	if err != nil {
		return
	}
	dir, err := os.Open(control)
	if err != nil {
		return
	}
	defer dir.Close()
	for ctx.Err() == nil {
		entries, err := dir.ReadDir(64)
		for _, entry := range entries {
			if !entry.IsDir() || !repository.StorageResourceID(entry.Name()).Valid() || ctx.Err() != nil {
				continue
			}
			journal, ok := storageReceipt(filepath.Join(control, entry.Name(), "receipt.json"))
			if ok && journal.ReclaimQuarantine != "" && taskworkspace.Hash(journal.WorkspaceID) == entry.Name() {
				n.retryQuarantine(ctx, journal)
			}
		}
		if err != nil {
			return
		}
	}
}

func (n *Node) retryQuarantine(ctx context.Context, journal workspaceJournal) {
	_, lock, err := n.lockBackendReceiptContext(ctx, journal.WorkspaceID, "recover", journal.ReclaimRepoID)
	if err != nil {
		n.logf("workspace reclaim: recovery pending for %s: %v", journal.WorkspaceID, err)
		return
	}
	lock.Close()
}

func (e *workspaceExecutor) recoverQuarantine(ctx context.Context, stage string) *taskworkspace.Problem {
	journal := &e.journal
	kept := taskworkspace.Failure(reclaimQuarantined, stage, journal.OperationID, journal.ReclaimRepoID, journal.ReclaimQuarantine)
	if !e.n.safeWorkspaceReclaim() || !workspaceLockSurvivesCommand || !taskworkspace.ValidRequest(journal.Request()) ||
		journal.OperationID != journal.NodeOperationID || journal.InputDigest != taskworkspace.InputKey(journal.Plan) ||
		taskworkspace.ValidateCleanup(journal.Record) != nil || len(journal.Uses) != 0 || journal.Launch != nil {
		return kept
	}
	preview := e.n.resolveRequestedWorkspacePlan(journal.Plan)
	if preview.Plan == nil || preview.Plan.Digest != journal.Plan.Digest || e.n.workspacePlanPathProblem(preview.Plan) != nil {
		return kept
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	held := len(e.locks)
	defer func() {
		for _, lock := range e.locks[held:] {
			lock.Close()
		}
		e.locks = e.locks[:held]
	}()
	if e.lockReclaimStores(ctx, nil) != nil {
		return kept
	}
	journal.InFlight = false
	member := journal.quarantinedMember()
	if member == nil || !e.restoreQuarantinedCheckout(ctx, member) {
		return kept
	}
	if err := e.save(); err != nil {
		return taskworkspace.Failure("persistence_failed", stage, journal.OperationID, member.RepoID, member.Path)
	}
	return nil
}

func (journal *workspaceJournal) quarantinedMember() *taskworkspace.Instance {
	moved := journal.ReclaimQuarantine
	dir := filepath.Dir(moved)
	if filepath.Base(moved) != "checkout" || !strings.HasPrefix(filepath.Base(dir), ".persona-reclaim-") ||
		managedworkspace.NoLinks(moved) != nil {
		return nil
	}
	var found *taskworkspace.Instance
	for index := range journal.Repositories {
		member := &journal.Repositories[index]
		if member.Removed || filepath.Dir(member.Path) != filepath.Dir(dir) {
			continue
		}
		if journal.ReclaimRepoID != "" {
			if member.RepoID != journal.ReclaimRepoID {
				continue
			}
		} else {
			path := moved
			if storagePathMissing(path) {
				path = member.Path
			}
			if id, err := workspaceFileID(path); err != nil || id != journal.Identities[member.Path] {
				continue
			}
		}
		if found != nil {
			return nil
		}
		found = member
	}
	return found
}

func (e *workspaceExecutor) quarantineRegistration(ctx context.Context, member *taskworkspace.Instance, path string) bool {
	journal := &e.journal
	if member.Path != journal.Plan.RootPath && !e.owned(journal.Plan.RootPath) || !e.sameGitDir(member) ||
		managedworkspace.NoLinks(filepath.Join(path, ".git")) != nil {
		return false
	}
	id, err := workspaceFileID(path)
	if err != nil || id != journal.Identities[member.Path] ||
		managedworkspace.CheckRegistration(ctx, path, member.CommonDir, member.Input.Local == nil) != "" {
		return false
	}
	admin, err := managedworkspace.ReadGit(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil || managedworkspace.NoLinks(admin) != nil || journal.ReclaimAdminPath != "" && admin != journal.ReclaimAdminPath {
		return false
	}
	adminID, err := workspaceFileID(admin)
	return err == nil && (journal.ReclaimAdminID == "" || adminID == journal.ReclaimAdminID)
}

func (e *workspaceExecutor) restoreQuarantinedCheckout(ctx context.Context, member *taskworkspace.Instance) bool {
	journal := &e.journal
	moved := journal.ReclaimQuarantine
	dir := filepath.Dir(moved)
	if !storagePathMissing(moved) {
		dirID, err := workspaceFileID(dir)
		if err != nil || journal.ReclaimDirID != "" && dirID != journal.ReclaimDirID {
			return false
		}
		if !storagePathMissing(member.Path) || !e.quarantineRegistration(ctx, member, moved) {
			return false
		}
		list, err := managedworkspace.WorktreeList(ctx, member.CommonDir)
		if err != nil || managedworkspace.Listed(list, member.Path) || !storagePathMissing(member.Path) {
			return false
		}
		journal.ReclaimDirID = dirID
		journal.ReclaimRepoID = member.RepoID
		if _, err := e.git(ctx, member.CommonDir, "worktree", "move", "--", moved, member.Path); err != nil {
			return false
		}
	}
	if !storagePathMissing(moved) || !e.quarantineRegistration(ctx, member, member.Path) {
		return false
	}
	if journal.State == "ready" && !slices.ContainsFunc(journal.Repositories, func(repo taskworkspace.Instance) bool { return repo.Removed }) {
		journal.Cleanup = nil
	}
	e.clearQuarantine()
	return true
}

func (e *workspaceExecutor) clearQuarantine() {
	journal := &e.journal
	dir := filepath.Dir(journal.ReclaimQuarantine)
	if id, err := workspaceFileID(dir); err == nil && id == journal.ReclaimDirID && managedworkspace.NoLinks(dir) == nil {
		_ = syscall.Rmdir(dir)
	}
	journal.ReclaimQuarantine, journal.ReclaimRepoID, journal.ReclaimDirID = "", "", ""
	journal.ReclaimAdminPath, journal.ReclaimAdminID = "", ""
}
