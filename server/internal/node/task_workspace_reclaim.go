package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/node/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func (n *Node) safeWorkspaceReclaim() bool {
	return n.sessionScope == nil && (runtime.GOOS == "linux" || runtime.GOOS == "darwin")
}

func (e *workspaceExecutor) reclaim(ctx context.Context, req taskworkspace.ReclaimRequest) (taskworkspace.Record, error) {
	j := &e.journal
	if req.Attempt > j.ReclaimAttempt {
		j.StorageRemovals = nil
		switch {
		case j.State == "removed":
			j.ReclaimError = nil
		case req.Abort:
			j.ReclaimError = e.reclaimProblem("reclaim_cancelled", "", j.Plan.RootPath)
		default:
			j.ReclaimError = e.reclaimCheckouts(ctx, req.Merges)
		}
		if !j.InFlight {
			j.ReclaimAttempt = req.Attempt
		}
		if err := e.save(); err != nil {
			return taskworkspace.Record{}, err
		}
	}
	result := j.Record
	result.Error = j.ReclaimError
	return result, nil
}

func (e *workspaceExecutor) reclaimProblem(code, repo, path string) *taskworkspace.Problem {
	return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, e.journal.OperationID, repo, path)
}

// The workspace and root locks are already held. Keep every shared-store
// lock through preflight and removal, in a stable order across containers.
func (e *workspaceExecutor) reclaimCheckouts(ctx context.Context, merges []taskworkspace.MergeProof) *taskworkspace.Problem {
	j := &e.journal
	root := j.Plan.RootPath
	if (taskworkspace.Record{DeliveryMerges: merges}).ConflictingDeliveryMerges() {
		return e.reclaimProblem("identity_mismatch", "", root)
	}
	if len(j.Uses) != 0 || j.Launch != nil {
		return e.reclaimProblem("worktree_in_use", "", root)
	}
	if problem := e.lockReclaimStores(ctx, nil); problem != nil {
		return problem
	}
	if err := taskworkspace.ValidateCleanup(j.Record); err != nil {
		return e.reclaimProblem("identity_mismatch", "", root)
	}
	_, rootErr := os.Lstat(root)
	missingRoot := errors.Is(rootErr, os.ErrNotExist) && j.Cleanup != nil
	if !missingRoot {
		if code := e.ownershipProblem(root); code != "" {
			return e.reclaimProblem(code, "", root)
		}
	}
	if problem := e.inspectWorkspaceOccupancy(ctx); problem != nil {
		return e.reclaimProblem(problem.Code, "", root)
	}
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if !e.sameGitDir(r) || r.WorkspaceOrigin() == repository.WorkspaceOriginBorrowedLocal {
			return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
		}
		if j.Cleanup != nil && !r.Removed {
			if _, err := os.Lstat(r.Path); errors.Is(err, os.ErrNotExist) {
				fields, err := managedworkspace.WorktreeList(ctx, r.CommonDir)
				if err == nil && !managedworkspace.Listed(fields, r.Path) {
					r.Removed = true // removal finished before its progress write
					j.Cleanup.ReleasedBytes = nil
				}
			}
		}
		if r.Removed {
			if _, err := os.Lstat(r.Path); !errors.Is(err, os.ErrNotExist) {
				return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
			}
			continue
		}
		if code := e.checkReclaimCheckout(ctx, r); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if code := e.proveReclaimHead(ctx, r, merges, true); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
	}
	if !missingRoot {
		if problem := e.inspectWorkspaceContainer(); problem != nil {
			return e.reclaimProblem(problem.Code, "", root)
		}
	}
	if code := e.reclaimOccupant(ctx, root); code != "" {
		return e.reclaimProblem(code, "", root)
	}
	if j.Cleanup == nil {
		j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
	}
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if !slices.Contains(j.Cleanup.RetainedPaths, r.CommonDir) {
			j.Cleanup.RetainedPaths = append(j.Cleanup.RetainedPaths, r.CommonDir)
		}
		if r.Removed {
			continue
		}
		// A network check or removal of a sibling may have taken time. Git's
		// own final check will also refuse a dirty or locked worktree.
		head, branch := r.CurrentHead, r.CurrentBranch
		if code := e.reclaimOccupant(ctx, root); code != "" {
			return e.reclaimProblem(code, "", root)
		}
		if !e.sameGitDir(r) {
			return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
		}
		if code := e.checkReclaimCheckout(ctx, r); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if r.CurrentHead != head || r.CurrentBranch != branch {
			return e.reclaimProblem("workspace_drift", r.RepoID, r.Path)
		}
		if _, code := e.removeReclaimCheckout(ctx, r); code != "" {
			if j.ReclaimQuarantine != "" {
				return e.reclaimProblem(code, r.RepoID, j.ReclaimQuarantine)
			}
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if err := e.save(); err != nil {
			return e.reclaimProblem("persistence_failed", r.RepoID, r.Path)
		}
	}
	problem, _ := e.finishReclaimRoot(ctx)
	return problem
}

func (e *workspaceExecutor) lockReclaimStores(ctx context.Context, selected []repository.StorageTarget) *taskworkspace.Problem {
	var stores []string
	for _, r := range e.journal.Repositories {
		if r.WorkspaceOrigin() == repository.WorkspaceOriginSharedStore &&
			(selected == nil || slices.ContainsFunc(selected, func(t repository.StorageTarget) bool { return string(t.RepoID) == r.RepoID })) {
			stores = append(stores, r.RepoID)
		}
	}
	slices.Sort(stores)
	for _, repo := range slices.Compact(stores) {
		lock, err := e.n.lockRepository(ctx, repo)
		if err != nil {
			return e.reclaimProblem("operation_busy", repo, e.journal.Plan.RootPath)
		}
		e.locks = append(e.locks, lock)
	}
	return nil
}

func (e *workspaceExecutor) reclaimOccupant(ctx context.Context, root string) string {
	if problem := e.inspectWorkspaceOccupancy(ctx); problem != nil {
		return problem.Code
	}
	if e.n.workspaceTerminalIn(root) {
		return "worktree_terminal_open"
	}
	container := e.journal.Plan.RootPath
	identity := e.journal.Identities[container]
	var private, checkPermissions bool
	if runtime.GOOS == "linux" {
		if root == e.journal.ReclaimQuarantine && !within(root, container) {
			container = root
		}
		if !within(root, container) || slices.ContainsFunc(e.journal.Repositories, func(repo taskworkspace.Instance) bool {
			return repo.Path == e.journal.Plan.RootPath && repo.WorkspaceOrigin() == repository.WorkspaceOriginBorrowedLocal
		}) {
			return "identity_mismatch"
		}
		checkPermissions = !storagePathMissing(container) || e.journal.Cleanup == nil || root != e.journal.Plan.RootPath
		if checkPermissions {
			var err error
			private, err = workspacePrivateDirectory(container, identity, true)
			if err != nil {
				return "worktree_process_unobservable"
			}
			if private {
				ctx = context.WithValue(ctx, privateWorkspaceScan{}, root)
			}
		}
	}
	if busy, err := processCwdsIn(ctx, root); err != nil {
		return "worktree_process_unobservable"
	} else if busy {
		return "worktree_busy_process"
	}
	if checkPermissions {
		if protected, err := workspacePrivateDirectory(container, identity, false); err != nil || private && !protected {
			return "worktree_process_unobservable"
		}
	}
	return ""
}

func (e *workspaceExecutor) removeReclaimCheckout(ctx context.Context, r *taskworkspace.Instance) (*int64, string) {
	j := &e.journal
	if !e.owned(r.Path) || !e.sameGitDir(r) || j.ReclaimQuarantine != "" {
		return nil, "identity_mismatch"
	}
	admin, err := managedworkspace.ReadGit(ctx, r.Path, "rev-parse", "--absolute-git-dir")
	if err != nil || managedworkspace.NoLinks(admin) != nil {
		return nil, "inspection_failed"
	}
	adminID, err := workspaceFileID(admin)
	if err != nil {
		return nil, "inspection_failed"
	}
	dir, err := os.MkdirTemp(filepath.Dir(r.Path), ".persona-reclaim-")
	if err != nil {
		return nil, "cleanup_failed"
	}
	dirID, err := workspaceFileID(dir)
	if err != nil {
		return nil, "inspection_failed"
	}
	moved := filepath.Join(dir, "checkout")
	j.ReclaimQuarantine, j.ReclaimRepoID, j.ReclaimDirID = moved, r.RepoID, dirID
	j.ReclaimAdminPath, j.ReclaimAdminID = admin, adminID
	owned := func() bool {
		id, err := workspaceFileID(moved)
		return err == nil && id == j.Identities[r.Path] && managedworkspace.NoLinks(moved) == nil &&
			managedworkspace.NoLinks(filepath.Join(moved, ".git")) == nil && e.sameGitDir(r)
	}
	defer func() {
		if j.InFlight {
			return
		}
		if r.Removed {
			e.clearQuarantine()
		} else if !e.restoreQuarantinedCheckout(context.WithoutCancel(ctx), r) {
			e.n.logf("workspace reclaim: checkout remains quarantined for %s", j.WorkspaceID)
		}
	}()
	if _, err := e.git(ctx, r.CommonDir, "worktree", "move", "--", r.Path, moved); err != nil {
		return nil, "cleanup_failed"
	}
	if !storagePathMissing(r.Path) || !e.quarantineRegistration(ctx, r, moved) {
		return nil, "identity_mismatch"
	}
	if code := e.reclaimOccupant(ctx, moved); code != "" {
		return nil, code
	}
	if !storagePathMissing(r.Path) || !e.quarantineRegistration(ctx, r, moved) || e.n.workspaceTerminalIn(j.Plan.RootPath) {
		return nil, "workspace_drift"
	}
	branch, err := managedworkspace.ReadGit(ctx, moved, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch != r.CurrentBranch {
		return nil, "workspace_drift"
	}
	head, err := managedworkspace.ReadGit(ctx, moved, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head != r.CurrentHead {
		return nil, "workspace_drift"
	}
	if code := managedworkspace.ReclaimProblem(ctx, moved, r.CommonDir); code != "" {
		return nil, code
	}
	if !owned() || !storagePathMissing(r.Path) {
		return nil, "identity_mismatch"
	}
	if j.Cleanup == nil {
		j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
	}
	if !slices.Contains(j.Cleanup.RetainedPaths, r.CommonDir) {
		j.Cleanup.RetainedPaths = append(j.Cleanup.RetainedPaths, r.CommonDir)
	}
	measure := measureWorkspaceRemoval(r.Path, j.Cleanup)
	if !managedworkspace.RemoveCheckout(ctx, r.CommonDir, moved, false, e.git) {
		return nil, "cleanup_failed"
	}
	r.Removed = true
	return measure(), ""
}

func (e *workspaceExecutor) finishReclaimRoot(ctx context.Context) (*taskworkspace.Problem, *int64) {
	j := &e.journal
	root := j.Plan.RootPath
	var released *int64
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		if code := e.reclaimOccupant(ctx, root); code != "" {
			return e.reclaimProblem(code, "", root), nil
		}
		if !e.owned(root) {
			return e.reclaimProblem("identity_mismatch", "", root), nil
		}
		measure := measureWorkspaceRemoval(root, j.Cleanup)
		if err := syscall.Rmdir(root); err != nil {
			return e.reclaimProblem("cleanup_retained", "", root), nil
		}
		released = measure()
	}
	j.State, j.Cleanup.Removed = "removed", true
	return nil, released
}

func (n *Node) workspaceTerminalIn(root string) bool {
	root = realPath(root)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, layout := range n.layouts {
		for _, pane := range layout.panes {
			if pane.PaneID != "" && (pane.Cwd != "" && within(realPath(pane.Cwd), root) ||
				pane.ForegroundCwd != "" && within(realPath(pane.ForegroundCwd), root)) {
				return true
			}
		}
	}
	return false
}

func (e *workspaceExecutor) checkReclaimCheckout(ctx context.Context, r *taskworkspace.Instance) string {
	if code := e.inspectCheckout(ctx, r); code != "" {
		return code
	}
	code := managedworkspace.ReclaimProblem(ctx, r.Path, r.CommonDir)
	if code == "" {
		r.Dirty, r.Error = false, nil
	}
	return code
}

func (e *workspaceExecutor) proveReclaimHead(ctx context.Context, r *taskworkspace.Instance, merges []taskworkspace.MergeProof, allowFetch bool) string {
	identity := r.Input.SourceSnapshot.Identity
	for _, proof := range merges {
		if proof.Valid() && proof.Repository == identity && string(proof.HeadOID) == r.CurrentHead {
			return ""
		}
	}
	// A local checkout without a frozen remote identity cannot use an
	// arbitrary origin configured after the workspace was prepared.
	upstream := r.Input.SourceSnapshot.CloneURL
	actual, err := managedworkspace.ReadGit(ctx, r.CommonDir, "remote", "get-url", "--all", "origin")
	if err != nil || upstream == "" || actual != upstream {
		return "upstream_unverified"
	}
	listing, err := e.n.remoteFetches.run(ctx, upstream, func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, taskworkspace.GitTimeout)
		defer cancel()
		cmd := e.workspaceGitCommand(ctx, r.CommonDir, "ls-remote", "--symref", "--", "origin", "HEAD", "refs/heads/*")
		var out managedworkspace.GitOutput
		cmd.Stdout = &out
		err := cmd.Run()
		if out.Overflowed() {
			return "", errors.New("upstream advertisement exceeds output limit")
		}
		return strings.TrimSpace(out.String()), err
	})
	if err != nil {
		return "upstream_unavailable"
	}
	var fetch func(...string) (string, error)
	if allowFetch {
		fetch = func(args ...string) (string, error) {
			return e.sourceGit(ctx, upstream, taskworkspace.GitTimeout, r.CommonDir, args...)
		}
	}
	return managedworkspace.VerifyUpstreamHead(ctx, r.CommonDir, r.CurrentHead, listing, fetch)
}

// Account for filesystem blocks observed to become free across a successful
// removal. This is a net measurement, including concurrent filesystem activity.
func measureWorkspaceRemoval(path string, cleanup *taskworkspace.CleanupResult) func() *int64 {
	parent := filepath.Dir(path)
	before, ok := workspaceFreeBytes(parent)
	return func() *int64 {
		released := storageFreedBytes(parent, before, ok)
		if released == nil {
			cleanup.ReleasedBytes = nil
		} else if cleanup.ReleasedBytes != nil {
			*cleanup.ReleasedBytes += *released
		}
		return released
	}
}
