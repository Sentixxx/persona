//go:build linux || darwin

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type reclaimHost struct {
	bareHost
	panes []host.Agent
}

func (engine *reclaimHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Panes: slices.Clone(engine.panes)}, nil
}

func reclaimWorkspace(t *testing.T, layout repository.Layout, upstreams ...string) (*Node, *reclaimHost, taskworkspace.Request, taskworkspace.Record) {
	t.Helper()
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	home := workspaceTemp(t)
	engine := &reclaimHost{bareHost: bareHost{kind: host.Herdr}}
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), hosts: host.NewRegistry(engine)}
	plan := workspacePlan(t, resolved(t, home), layout, upstreams...)
	// The Manager sends back the plan the node resolved: it names the node's home as the node spells it and only the
	// workspace paths as they are on disk, which differ where home is under a link (/tmp on macOS).
	if own := n.resolveWorkspacePlan(plan.Source).Plan; own != nil {
		plan = *own
	}
	req := taskworkspace.Request{WorkspaceID: "ws_reclaim", OperationID: "op_reclaim", Plan: plan}
	ready := workspaceCall(t, n, "prepare", req)
	if ready.State != "ready" || ready.Error != nil {
		t.Fatalf("prepare: %+v", ready)
	}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 10}
	return n, engine, req, ready
}

func TestSafeReclaimSquashMergeWithDeletedSource(t *testing.T) {
	for _, extra := range []bool{false, true} {
		name := "merged_head"
		if extra {
			name = "extra_local_commit"
		}
		t.Run(name, func(t *testing.T) {
			upstream := workspaceRemote(t, "trunk")
			n, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, upstream)
			r := ready.Repositories[0]
			workspaceGit(t, r.Path, "config", "user.name", "Example")
			workspaceGit(t, r.Path, "config", "user.email", "me@example.com")
			workspaceGit(t, r.Path, "switch", "-c", "feat/delivery")
			if err := os.WriteFile(filepath.Join(r.Path, "change.txt"), []byte("feature\n"), 0600); err != nil {
				t.Fatal(err)
			}
			workspaceGit(t, r.Path, "add", "change.txt")
			workspaceGit(t, r.Path, "commit", "-m", "Feature work")
			head := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD"))
			workspaceGit(t, r.Path, "push", "origin", "feat/delivery")
			workspaceGit(t, upstream, "merge", "--squash", "feat/delivery")
			workspaceGit(t, upstream, "commit", "-m", "Land feature")
			workspaceGit(t, upstream, "branch", "-D", "feat/delivery")
			result := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
			if head == result {
				t.Fatal("the fixture must have a different squash result SHA")
			}
			if extra {
				workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Local only")
			}
			if withoutProof := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); withoutProof.Error == nil || withoutProof.Error.Code != "worktree_unmerged" {
				t.Fatalf("a stale tracking ref was accepted: %+v", withoutProof)
			}
			id := r.Input.SourceSnapshot.Identity
			req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 11, Merges: []taskworkspace.MergeProof{{
				Repository: id, PRURL: id.CanonicalURL + "/pull/42", HeadOID: repository.CommitOID(head), ResultOID: repository.CommitOID(result), MergedAt: time.Now().UTC(),
			}}}
			got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req)
			if extra {
				if got.Error == nil || got.Error.Code != "worktree_unmerged" || got.Repositories[0].Removed {
					t.Fatalf("cleanup accepted a post-merge commit: %+v", got)
				}
				if _, err := os.Stat(r.Path); err != nil {
					t.Fatal(err)
				}
				return
			}
			if got.Error != nil || got.State != "removed" || got.Cleanup == nil || !got.Repositories[0].Removed ||
				!slices.Contains(got.Cleanup.RetainedPaths, r.CommonDir) || got.Cleanup.ReleasedBytes == nil || *got.Cleanup.ReleasedBytes < 0 {
				t.Fatalf("reclaim result: %+v", got)
			}
			if _, err := os.Stat(r.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("checkout survived: %v", err)
			}
			branch := strings.TrimSpace(workspaceGit(t, r.CommonDir, "rev-parse", "refs/heads/feat/delivery"))
			if branch != head {
				t.Fatalf("feature branch changed: %s, want %s", branch, head)
			}
		})
	}
}

func TestSafeReclaimFromFreshUpstreamTip(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, upstream)
	r := ready.Repositories[0]
	workspaceGit(t, r.Path, "config", "user.name", "Example")
	workspaceGit(t, r.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, r.Path, "switch", "-c", "fix/release")
	workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Delivered work")
	workspaceGit(t, r.Path, "push", "origin", "fix/release")
	if got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); got.Error == nil || got.Error.Code != "worktree_unmerged" {
		t.Fatalf("a pushed but unmerged feature branch authorized removal: %+v", got)
	}
	req.Reclaim.Attempt++
	workspaceGit(t, upstream, "merge", "--ff-only", "fix/release")
	workspaceGit(t, upstream, "branch", "-d", "fix/release")
	workspaceGit(t, upstream, "commit", "--allow-empty", "-m", "Later upstream work")
	localTrackingTip := workspaceGit(t, r.CommonDir, "rev-parse", "refs/remotes/origin/trunk")
	if got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); got.Error != nil || got.State != "removed" {
		t.Fatalf("fresh upstream did not prove ancestry: %+v", got)
	}
	if got := workspaceGit(t, r.CommonDir, "rev-parse", "refs/remotes/origin/trunk"); got != localTrackingTip {
		t.Fatalf("verification changed origin/trunk: %q, want %q", got, localTrackingTip)
	}
}

func TestSafeReclaimRequiresPhysicalOperationInJournal(t *testing.T) {
	node, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer)
	targets := previewNodeStorage(t, node, req, gitStorageReport(t, node).ManagedWorktrees[0].StorageTarget)
	path, journal := workspaceJournalAt(t, node, req.WorkspaceID)
	for _, operation := range []string{"", "previous"} {
		journal.NodeOperationID = operation
		if err := workspaceWrite(path, &journal); err != nil {
			t.Fatal(err)
		}
		if seen := workspaceCall(t, node, "inspect", req); seen.NodeOperationID == req.OperationID {
			t.Fatal("inspection invented a missing physical operation")
		}
		for _, method := range []string{taskworkspace.ReclaimMethod, taskworkspace.ReclaimPreviewMethod, taskworkspace.ReclaimSelectedMethod} {
			req.Reclaim.Targets = nil
			if method != taskworkspace.ReclaimMethod {
				req.Reclaim.Targets = targets
			}
			got := workspaceCall(t, node, method, req)
			if got.Error == nil || got.Error.Code != "identity_mismatch" || storagePathMissing(ready.Plan.RootPath) {
				t.Fatalf("%s accepted a missing or unrelated physical operation: %+v", method, got)
			}
		}
	}
}

func TestSafeReclaimRechecksAfterProcessScan(t *testing.T) {
	for _, change := range []string{"ignored", "branch", "container"} {
		t.Run(change, func(t *testing.T) {
			node, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer, workspaceRemote(t, "trunk"))
			checkout := ready.Repositories[0]
			if err := os.MkdirAll(filepath.Join(checkout.CommonDir, "info"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(checkout.CommonDir, "info", "exclude"), []byte(".env\n"), 0600); err != nil {
				t.Fatal(err)
			}
			observed := 0
			stubProcesses(t, func(context.Context, string) (bool, error) {
				observed++
				if change == "container" {
					return storagePathMissing(checkout.Path), nil
				}
				if observed == 2 {
					if change == "branch" {
						workspaceGit(t, checkout.Path, "switch", "-c", "feature/late")
					} else if err := os.WriteFile(filepath.Join(checkout.Path, ".env"), []byte("local\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return false, nil
			})
			got := workspaceCall(t, node, taskworkspace.ReclaimMethod, req)
			want := map[string]string{"ignored": "worktree_ignored_files", "branch": "workspace_drift", "container": "worktree_busy_process"}[change]
			if got.Error == nil || got.Error.Code != want || storagePathMissing(ready.Plan.RootPath) ||
				change != "container" && storagePathMissing(checkout.Path) {
				t.Fatalf("lost workspace after %s changed: %+v", change, got)
			}
		})
	}
}

func TestSafeReclaimQuarantineRechecksAndRestores(t *testing.T) {
	for _, change := range []string{"ignored", "untracked", "ref", "busy", "occupied"} {
		t.Run(change, func(t *testing.T) {
			node, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, workspaceRemote(t, "trunk"))
			checkout := ready.Repositories[0]
			workspaceGit(t, checkout.Path, "config", "status.showUntrackedFiles", "no")
			if err := os.MkdirAll(filepath.Join(checkout.CommonDir, "info"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(checkout.CommonDir, "info", "exclude"), []byte("ignored\n"), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(checkout.Path)
			if err != nil {
				t.Fatal(err)
			}
			var isolated string
			stubProcesses(t, func(_ context.Context, path string) (bool, error) {
				if path == checkout.Path {
					return false, nil
				}
				isolated = path
				info, err := os.Lstat(path)
				if err != nil || !os.SameFile(before, info) || !storagePathMissing(checkout.Path) {
					t.Fatalf("checkout was not renamed into isolation: %v", err)
				}
				switch change {
				case "ref":
					workspaceGit(t, path, "update-ref", "refs/worktree/private", "HEAD")
				case "busy":
					return true, nil
				case "occupied":
					if err := os.Mkdir(checkout.Path, 0700); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.WriteFile(filepath.Join(path, change), []byte("keep me"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return false, nil
			})
			got := workspaceCall(t, node, taskworkspace.ReclaimMethod, req)
			want := map[string]string{"ignored": "worktree_ignored_files", "untracked": "worktree_dirty", "ref": "retained_refs", "busy": "worktree_busy_process", "occupied": "workspace_drift"}
			if isolated == "" || got.Error == nil || got.Error.Code != want[change] || got.Repositories[0].Removed {
				t.Fatalf("expected refusal %s, got %+v", want[change], got.Error)
			}
			if change == "occupied" {
				if entries, err := os.ReadDir(checkout.Path); err != nil || len(entries) != 0 || storagePathMissing(filepath.Join(isolated, "file.txt")) {
					t.Fatal("overwrote a replacement or lost the isolated checkout")
				}
				req.Reclaim.Attempt++
				if retry := workspaceCall(t, node, taskworkspace.ReclaimMethod, req); retry.Error == nil || storagePathMissing(isolated) {
					t.Fatal("retry treated the quarantined checkout as removed")
				}
				return
			}
			after, err := os.Stat(checkout.Path)
			if err != nil || !os.SameFile(before, after) || !storagePathMissing(filepath.Dir(isolated)) {
				t.Fatalf("checkout not restored: %v", err)
			}
			if change == "ref" {
				workspaceGit(t, checkout.Path, "show-ref", "--verify", "refs/worktree/private")
			}
			if change == "ignored" || change == "untracked" {
				if data, err := os.ReadFile(filepath.Join(checkout.Path, change)); err != nil || string(data) != "keep me" {
					t.Fatal("lost a file created during removal")
				}
			}
		})
	}
}

func TestSafeReclaimBlocksWorktreeRefsBeforeMove(t *testing.T) {
	node, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer, workspaceRemote(t, "trunk"))
	checkout := ready.Repositories[0]
	target := checkoutStorageTarget(&workspaceJournal{Record: ready}, &checkout)
	selected := previewNodeStorage(t, node, req, target)
	workspaceGit(t, checkout.Path, "update-ref", "refs/worktree/private", "HEAD")
	got := workspaceCall(t, node, taskworkspace.ReclaimMethod, req)
	if got.Error == nil || got.Error.Code != "retained_refs" || got.Cleanup != nil {
		t.Fatalf("automatic cleanup accepted a local ref: %+v", got.Error)
	}
	req.Reclaim.Attempt++
	req.Reclaim.Targets = selected
	got = workspaceCall(t, node, taskworkspace.ReclaimSelectedMethod, req)
	if len(got.StorageRemovals) != 1 || got.StorageRemovals[0].SkipReason != "retained_refs" || got.StorageRemovals[0].Removed {
		t.Fatalf("manual cleanup accepted a local ref: %+v", got.StorageRemovals)
	}
	workspaceGit(t, checkout.Path, "show-ref", "--verify", "refs/worktree/private")
}

func interruptedQuarantine(t *testing.T, layout repository.Layout, legacy bool) (*Node, taskworkspace.Request, taskworkspace.Instance, string) {
	t.Helper()
	node, _, req, ready := reclaimWorkspace(t, layout, workspaceRemote(t, "trunk"))
	member := ready.Repositories[0]
	path, journal := workspaceJournalAt(t, node, req.WorkspaceID)
	dir, err := os.MkdirTemp(filepath.Dir(member.Path), ".persona-reclaim-")
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dir, "checkout")
	journal.ReclaimQuarantine, journal.InFlight = moved, true
	journal.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{member.CommonDir}}
	if !legacy {
		journal.ReclaimRepoID = member.RepoID
		journal.ReclaimDirID, err = workspaceFileID(dir)
		if err != nil {
			t.Fatal(err)
		}
		admin := strings.TrimSpace(workspaceGit(t, member.Path, "rev-parse", "--absolute-git-dir"))
		journal.ReclaimAdminPath = admin
		journal.ReclaimAdminID, err = workspaceFileID(admin)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := workspaceWrite(path, &journal); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, member.CommonDir, "worktree", "move", "--", member.Path, moved)
	if err := os.WriteFile(filepath.Join(moved, "local.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	return node, req, member, moved
}

func TestSafeReclaimRecoversInterruptedMove(t *testing.T) {
	for _, stage := range []string{"startup", "inspect", "inventory", "backend", "already_restored"} {
		t.Run(stage, func(t *testing.T) {
			layout := repository.LayoutContainer
			if stage == "startup" || stage == "backend" {
				layout = repository.LayoutRoot
			}
			node, req, member, moved := interruptedQuarantine(t, layout, stage == "inspect")
			switch stage {
			case "startup":
				node.recoverWorkspaceQuarantines(t.Context())
			case "inventory":
				items := gitStorageReport(t, node).ManagedWorktrees
				if len(items) != 1 || items[0].Path != member.Path || items[0].SkipReason != "" {
					t.Fatalf("recovered inventory: %+v", items)
				}
			case "backend":
				status, err := request(t, node, "git.backend.status", map[string]any{
					"backend_workspace_id": req.WorkspaceID, "repo_id": member.RepoID,
				})
				if err != nil || status["is_repo"] != true || status["root"] != member.Path {
					t.Fatalf("backend did not use the recovered checkout: %+v, %v", status, err)
				}
			default:
				if stage == "already_restored" {
					workspaceGit(t, member.CommonDir, "worktree", "move", "--", moved, member.Path)
				}
				if got := workspaceCall(t, node, "inspect", req); got.Error != nil || !got.Repositories[0].Dirty {
					t.Fatalf("inspection: %+v", got)
				}
			}
			_, journal := workspaceJournalAt(t, node, req.WorkspaceID)
			if journal.InFlight || journal.ReclaimQuarantine != "" || journal.Cleanup != nil || !storagePathMissing(filepath.Dir(moved)) {
				t.Fatalf("incomplete recovery: %+v", journal)
			}
			if data, err := os.ReadFile(filepath.Join(member.Path, "local.txt")); err != nil || string(data) != "keep" {
				t.Fatalf("local file missing: %q, %v", data, err)
			}
			node.recoverWorkspaceQuarantines(t.Context())
			req.UseID = "resumed"
			if got := workspaceCall(t, node, "acquire", req); got.Error != nil || !slices.Contains(got.Uses, req.UseID) {
				t.Fatalf("recovered checkout cannot be acquired: %+v", got)
			}
		})
	}
}

func TestSafeReclaimReportsBlockedQuarantine(t *testing.T) {
	for _, change := range []string{"occupied", "identity", "admin", "registration", "store", "container", "quarantine"} {
		t.Run(change, func(t *testing.T) {
			node, req, member, moved := interruptedQuarantine(t, repository.LayoutContainer, false)
			path, journal := workspaceJournalAt(t, node, req.WorkspaceID)
			switch change {
			case "occupied":
				if err := os.Mkdir(member.Path, 0700); err != nil {
					t.Fatal(err)
				}
			case "identity":
				journal.Identities[member.Path] = "different"
			case "admin":
				journal.ReclaimAdminID = "different"
			case "registration":
				admin := strings.TrimSpace(workspaceGit(t, moved, "rev-parse", "--absolute-git-dir"))
				if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(member.Path, ".git")+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "store":
				journal.SharedGitIdentities[member.RepoID] = "different"
			case "container":
				journal.Identities[req.Plan.RootPath] = "different"
			case "quarantine":
				journal.ReclaimDirID = "different"
			}
			if err := workspaceWrite(path, &journal); err != nil {
				t.Fatal(err)
			}
			node.recoverWorkspaceQuarantines(t.Context())
			for _, method := range []string{"inspect", taskworkspace.ReclaimMethod} {
				got := workspaceCall(t, node, method, req)
				if got.Error == nil || got.Error.Code != reclaimQuarantined || got.Error.Path != moved || got.Repositories[0].Removed {
					t.Fatalf("%s hid quarantine: %+v", method, got)
				}
			}
			items := gitStorageReport(t, node).ManagedWorktrees
			if len(items) != 1 || items[0].Path != moved || items[0].SkipReason != reclaimQuarantined || items[0].CanReclaim || items[0].PhysicalIdentity != "" {
				t.Fatalf("quarantined inventory: %+v", items)
			}
			_, retained := workspaceJournalAt(t, node, req.WorkspaceID)
			if retained.ReclaimQuarantine != moved || storagePathMissing(filepath.Join(moved, "local.txt")) || node.guardBackendDeletion(moved) == nil {
				t.Fatal("quarantined checkout lost its protection")
			}
			if change == "occupied" {
				if entries, err := os.ReadDir(member.Path); err != nil || len(entries) != 0 {
					t.Fatal("nested the checkout inside a replacement directory")
				}
				if err := os.Remove(member.Path); err != nil {
					t.Fatal(err)
				}
				if got := workspaceCall(t, node, "inspect", req); got.Error != nil || storagePathMissing(filepath.Join(member.Path, "local.txt")) {
					t.Fatalf("could not retry after collision cleared: %+v", got)
				}
			}
		})
	}
}

func TestSafeReclaimRejectsExpiredLease(t *testing.T) {
	node, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer, workspaceRemote(t, "trunk"))
	checkout := ready.Repositories[0]
	target := checkoutStorageTarget(&workspaceJournal{Record: ready}, &checkout)
	selected := previewNodeStorage(t, node, req, target)
	req.Reclaim.ExpiresAt = time.Now().Add(-time.Minute)
	for _, method := range []string{taskworkspace.ReclaimMethod, taskworkspace.ReclaimSelectedMethod} {
		if method == taskworkspace.ReclaimSelectedMethod {
			req.Reclaim.Targets = selected
		}
		got := workspaceCall(t, node, method, req)
		if got.Error == nil || got.Error.Code != "reclaim_cancelled" || storagePathMissing(checkout.Path) {
			t.Fatalf("%s accepted an expired attempt: %+v", method, got.Error)
		}
	}
}

func TestSafeReclaimRetainsContainerOnUnsafeRepository(t *testing.T) {
	n, engine, req, ready := reclaimWorkspace(t, repository.LayoutContainer, workspaceRemote(t, "trunk"), workspaceRemote(t, "main"))
	first, second := ready.Repositories[0], ready.Repositories[1]
	put := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("local data\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	skip := func(code string) {
		t.Helper()
		got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req)
		if got.Error == nil || got.Error.Code != code || got.Cleanup != nil || got.ReclaimAttempt != req.Reclaim.Attempt {
			t.Fatalf("reclaim = %+v, want %s", got, code)
		}
		for _, r := range ready.Repositories {
			if _, err := os.Stat(r.Path); err != nil {
				t.Fatalf("checkout %s did not survive: %v", r.RepoID, err)
			}
		}
		req.Reclaim.Attempt++
	}
	workspaceGit(t, second.Path, "config", "user.name", "Example")
	workspaceGit(t, second.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, second.Path, "commit", "--allow-empty", "-m", "Local only in the second repository")
	local := strings.TrimSpace(workspaceGit(t, second.Path, "rev-parse", "HEAD"))
	id := first.Input.SourceSnapshot.Identity
	req.Reclaim.Merges = []taskworkspace.MergeProof{{Repository: id, PRURL: id.CanonicalURL + "/pull/7",
		HeadOID: repository.CommitOID(local), ResultOID: repository.CommitOID(first.ResolvedCommit), MergedAt: time.Now().UTC()}}
	skip("worktree_unmerged")
	conflict := req.Reclaim.Merges[0]
	conflict.HeadOID = repository.CommitOID(first.ResolvedCommit)
	req.Reclaim.Merges = append(req.Reclaim.Merges, conflict)
	skip("identity_mismatch")
	req.Reclaim.Merges = nil
	workspaceGit(t, second.Path, "reset", "--hard", second.ResolvedCommit)
	file := filepath.Join(second.Path, "file.txt")
	put(file)
	skip("worktree_dirty")
	workspaceGit(t, second.Path, "restore", "file.txt")
	file = filepath.Join(second.Path, "local.txt")
	put(file)
	skip("worktree_dirty")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(second.CommonDir, "info"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second.CommonDir, "info", "exclude"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(second.Path, ".env")
	put(file)
	skip("worktree_ignored_files")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	admin := strings.TrimSpace(workspaceGit(t, second.Path, "rev-parse", "--absolute-git-dir"))
	for _, tc := range []struct{ file, code string }{{"index.lock", "worktree_locked"}, {"MERGE_HEAD", "git_operation_in_progress"}} {
		file = filepath.Join(admin, tc.file)
		put(file)
		skip(tc.code)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	file = filepath.Join(req.Plan.RootPath, "outside.txt")
	put(file)
	skip("worktree_dirty")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	engine.panes = []host.Agent{{PaneID: "w1:p1", Cwd: first.Path}}
	skip("worktree_terminal_open")
	engine.panes = nil
	shell := exec.CommandContext(t.Context(), "sh", "-c", "exec sleep 30")
	shell.Dir = first.Path
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = shell.Process.Kill()
		_ = shell.Wait()
	})
	stubProcesses(t, processCwdInside)
	skip("worktree_busy_process")
	if err := shell.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = shell.Wait()
	// A lost response replay must never rerun a refused attempt after conditions change.
	req.Reclaim.Attempt--
	if replay := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); replay.Error == nil || replay.Error.Code != "worktree_busy_process" {
		t.Fatalf("replay ran again: %+v", replay)
	}
	req.Reclaim.Attempt++
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, errors.New("unavailable process inventory") })
	skip("worktree_process_unobservable")
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	if got := workspaceCall(t, n, taskworkspace.ReclaimMethod, req); got.Error != nil || got.State != "removed" || len(got.Cleanup.RetainedPaths) != 2 {
		t.Fatalf("clean retry: %+v", got)
	}
}
