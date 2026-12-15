package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// reclaimFixture is a worktree node whose repository has a pushed main branch (origin, a bare repository), with no
// process found in any folder unless a test says otherwise.
func reclaimFixture(t *testing.T) worktreeFixture {
	t.Helper()
	w := worktreeNode(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	runPullGit(t, w.repo, "init", "--bare", "--initial-branch=main", origin)
	runPullGit(t, w.repo, "remote", "add", "origin", origin)
	runPullGit(t, w.repo, "push", "-q", "origin", "main")
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	return w
}

func stubProcesses(t *testing.T, fn func(context.Context, string) (bool, error)) {
	t.Helper()
	old := processCwdsIn
	processCwdsIn = fn
	t.Cleanup(func() { processCwdsIn = old })
}

// taskWorktree makes the closed task todo's own worktree (task/<todo>) the way a task's new workspace has it.
func taskWorktree(t *testing.T, w worktreeFixture, todo string) proto.WorktreeAdded {
	t.Helper()
	a, err := w.n.worktreeAdd(context.Background(), "", w.repo, "task/"+todo, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func reclaimListedWorktree(t *testing.T, repo, path string) bool {
	t.Helper()
	out := runPullGit(t, repo, "worktree", "list", "--porcelain")
	return strings.Contains(out, "worktree "+resolved(t, filepath.Dir(path))+string(filepath.Separator)+filepath.Base(path)) ||
		strings.Contains(out, "worktree "+path)
}

// Nothing to lose: the worktree goes, its branch stays, and git forgets worktrees whose folders are gone (prune).
func TestWorktreeReclaimRemovesCleanPushedWorktree(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	a := taskWorktree(t, w, "todo_a")
	stale := taskWorktree(t, w, "todo_stale")
	if err := os.RemoveAll(stale.Path); err != nil {
		t.Fatal(err)
	}
	res, err := w.n.worktreeReclaim(ctx, a.Path, "task/todo_a")
	if err != nil || !res.Removed || res.Branch != "task/todo_a" {
		t.Fatalf("reclaim: %+v %v", res, err)
	}
	if _, err := os.Stat(a.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
	if !branchExists(ctx, w.repo, "task/todo_a") {
		t.Fatal("the branch went with the worktree")
	}
	if reclaimListedWorktree(t, w.repo, a.Path) || reclaimListedWorktree(t, w.repo, stale.Path) {
		t.Fatalf("git still lists them:\n%s", runPullGit(t, w.repo, "worktree", "list", "--porcelain"))
	}
}

// Every guard keeps the worktree, with its own code.
func TestWorktreeReclaimGuards(t *testing.T) {
	type guard struct {
		name   string
		branch string // "" is the worktree's own
		path   func(a proto.WorktreeAdded) string
		setup  func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded)
		code   string
	}
	write := func(rel, body string) func(*testing.T, worktreeFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(a.Path, rel), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitDirFile := func(name string) func(*testing.T, worktreeFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			dir := strings.TrimSpace(runPullGit(t, a.Path, "rev-parse", "--absolute-git-dir"))
			if err := os.WriteFile(filepath.Join(dir, name), []byte("0000000000000000000000000000000000000000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []guard{
		{name: "modified", setup: write("app.txt", "changed\n"), code: reclaimDirty},
		{name: "untracked", setup: write("notes.txt", "mine\n"), code: reclaimDirty},
		{name: "ignored", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(w.repo, ".git", "info", "exclude"), []byte(".env\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			write(".env", "local configuration\n")(t, w, a)
		}, code: reclaimDirty},
		{name: "staged", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			write("new.txt", "x\n")(t, w, a)
			runPullGit(t, a.Path, "add", "new.txt")
		}, code: reclaimDirty},
		{name: "merge under way", setup: gitDirFile("MERGE_HEAD"), code: reclaimOperation},
		{name: "cherry-pick under way", setup: gitDirFile("CHERRY_PICK_HEAD"), code: reclaimOperation},
		{name: "bisect under way", setup: gitDirFile("BISECT_LOG"), code: reclaimOperation},
		{name: "locked", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "worktree", "lock", "--reason", "keep", a.Path)
		}, code: reclaimLocked},
		{name: "unpushed commit", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			write("app.txt", "two\n")(t, w, a)
			runPullGit(t, a.Path, "commit", "-qam", "local only")
		}, code: reclaimUnpushed},
		{name: "no remote", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "remote", "remove", "origin")
		}, code: reclaimUnpushed},
		{name: "agent running", setup: func(t *testing.T, w worktreeFixture, a proto.WorktreeAdded) {
			w.n.mu.Lock()
			w.n.agents["live"] = host.Agent{Agent: "claude", Cwd: filepath.Join(a.Path, "sub"), AgentStatus: proto.StatusIdle}
			w.n.mu.Unlock()
		}, code: reclaimInUse},
		{name: "process inside", setup: func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
			stubProcesses(t, func(_ context.Context, dir string) (bool, error) { return realPath(dir) == realPath(a.Path), nil })
		}, code: reclaimBusyProcess},
		{name: "process listing fails", setup: func(t *testing.T, _ worktreeFixture, _ proto.WorktreeAdded) {
			stubProcesses(t, func(context.Context, string) (bool, error) { return false, errors.New("no lsof") })
		}, code: reclaimBusyProcess},
		{name: "another task's branch", branch: "task/todo_other", code: reclaimBranch},
		{name: "not a task branch", branch: "persona/agent", code: reclaimBranch},
		{name: "no branch", branch: "task/", code: reclaimBranch},
		{name: "a folder inside it", path: func(a proto.WorktreeAdded) string { return filepath.Join(a.Path, "sub") },
			setup: func(t *testing.T, _ worktreeFixture, a proto.WorktreeAdded) {
				if err := os.MkdirAll(filepath.Join(a.Path, "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
			}, code: reclaimNotOurs},
		{name: "relative path", path: func(proto.WorktreeAdded) string { return "proj" }, code: reclaimNotOurs},
	} {
		t.Run(g.name, func(t *testing.T) {
			w := reclaimFixture(t)
			a := taskWorktree(t, w, "todo_a")
			if g.setup != nil {
				g.setup(t, w, a)
			}
			branch, path := "task/todo_a", a.Path
			if g.branch != "" {
				branch = g.branch
			}
			if g.path != nil {
				path = g.path(a)
			}
			res, err := w.n.worktreeReclaim(context.Background(), path, branch)
			if codeOf(err) != g.code || res.Removed {
				t.Fatalf("reclaim: %+v %v, want %s", res, err, g.code)
			}
			if _, err := os.Stat(a.Path); err != nil {
				t.Fatalf("the worktree went: %v", err)
			}
		})
	}
}

// Folders that are not one of the task's worktrees: the main checkout, a worktree made outside the node's checkouts
// folder, and a plain folder.
func TestWorktreeReclaimOnlyPersonasWorktrees(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	runPullGit(t, w.repo, "branch", "task/todo_main")
	elsewhere := filepath.Join(t.TempDir(), "mine")
	runPullGit(t, w.repo, "worktree", "add", "-q", "-b", "task/todo_mine", elsewhere)
	for name, c := range map[string][2]string{
		"main checkout":   {w.repo, "task/todo_main"},
		"user's worktree": {elsewhere, "task/todo_mine"},
		"plain folder":    {t.TempDir(), "task/todo_x"},
	} {
		if res, err := w.n.worktreeReclaim(ctx, c[0], c[1]); codeOf(err) != reclaimNotOurs || res.Removed {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatalf("the user's worktree went: %v", err)
	}
}

func TestWorktreeReclaimRPCIsRetired(t *testing.T) {
	repo := workspaceRemote(t, "trunk")
	checkout := filepath.Join(t.TempDir(), "checkout")
	workspaceGit(t, repo, "worktree", "add", "-b", "task/closed", "--", checkout)
	before := workspaceGit(t, repo, "worktree", "list", "--porcelain")
	params, err := json.Marshal(worktreeReclaimParams{Path: checkout, Branch: "task/closed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Node{}).handle(t.Context(), "worktree.reclaim", params); codeOf(err) != "unsupported" || !strings.Contains(err.Error(), "Upgrade the Manager") {
		t.Fatalf("obsolete RPC returned %v", err)
	}
	if after := workspaceGit(t, repo, "worktree", "list", "--porcelain"); before != after {
		t.Fatalf("registration changed: %s", after)
	}
	if _, err := os.Stat(filepath.Join(checkout, "file.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestGitStatusOverridesHiddenUntrackedFiles(t *testing.T) {
	repo := workspaceRemote(t, "trunk")
	workspaceGit(t, repo, "config", "status.showUntrackedFiles", "no")
	if err := os.WriteFile(filepath.Join(repo, "local.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := git(t.Context(), repo, "status", "--porcelain")
	if err != nil || !strings.Contains(got, "?? local.txt") {
		t.Fatalf("untracked file hidden: %q, %v", got, err)
	}
}

func TestParseLsofCwds(t *testing.T) {
	out := []byte("p1\nfcwd\nn/\np42\nfcwd\nn/Users/me/wt\np7\nfcwd\nn/tmp/x y\n")
	got := parseLsofCwds(out, 42)
	if strings.Join(got, "|") != "/|/tmp/x y" {
		t.Fatalf("parsed %q", got)
	}
}

func TestParseLsofCwdsRejectsIncompleteResults(t *testing.T) {
	for _, tail := range []string{"p7\nfcwd\n", "p7\nnpermission denied\n", "pbad\nn/tmp\n", "p7\nn/" + strings.Repeat("a", 1<<20)} {
		if got := parseLsofCwds([]byte("p1\nfcwd\nn/\n"+tail), 42); len(got) != 0 {
			t.Fatalf("incomplete listing retained %d paths", len(got))
		}
	}
}

func TestProcCwdsRequiresVisibilityAcrossUsers(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "99999999")
	if err := os.Mkdir(pid, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pid, "status"), []byte("Name:\tworker\nUid:\t98765\t98766\t98766\t98766\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{os.ErrPermission, os.ErrNotExist} {
		if _, err := readProcCwds(root, func(string) (string, error) { return "", failure }); !errors.Is(err, failure) {
			t.Fatalf("unreadable live process was skipped: %v", err)
		}
	}
	if err := os.Mkdir(filepath.Join(pid, "fd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pid, "fd", "4"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProcCwds(root, func(path string) (string, error) {
		if filepath.Base(path) == "cwd" {
			return root, nil
		}
		return "", os.ErrPermission
	}); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("visible cwd hid unreadable files: %v", err)
	}
	if files, err := processOpenFiles(pid, func(string) (string, error) { return root, nil }); err != nil || len(files) != 1 || files[0] != root {
		t.Fatalf("foreign open file missing from inventory: %v, %v", files, err)
	}
	if _, err := readProcCwds(root, func(string) (string, error) {
		if err := os.Rename(pid, filepath.Join(root, "exited")); err != nil {
			t.Fatal(err)
		}
		return "", os.ErrNotExist
	}); err != nil {
		t.Fatalf("process exited during scan: %v", err)
	}
}

func TestProcCwdsPrivateWorkspaceChecksOwnerFiles(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "99999999")
	if err := os.MkdirAll(filepath.Join(pid, "fd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pid, "fd", "4"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	uid := max(os.Geteuid(), 0)
	owner := strconv.Itoa(uid)
	other := "0"
	if uid == 0 {
		other = "2"
	}
	identities := strings.NewReplacer("100", owner, "200", strconv.Itoa(uid+1), "0", other)
	setOwner := func(ids string) {
		t.Helper()
		ids = identities.Replace(ids)
		if err := os.WriteFile(filepath.Join(pid, "status"), []byte("Name:\tworker\nUid:\t"+ids+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, ids := range []string{"0 0 0 0", "200 200 200 200", "100 200 200 200", "200 200 100 200"} {
		setOwner(ids)
		if _, err := scanProcPaths(root, func(string) (string, error) {
			t.Fatal("inspected a foreign process in a private workspace")
			return "", os.ErrPermission
		}, owner); err != nil {
			t.Fatal(err)
		}
	}
	for _, ids := range []string{"100 100 100 100", "200 100 200 200", "200 200 200 100", "unknown"} {
		setOwner(ids)
		read := func(path string) (string, error) {
			if filepath.Base(path) == "cwd" {
				return "/elsewhere", nil
			}
			return "/workspace/open", nil
		}
		if files, err := scanProcPaths(root, read, owner); err != nil || strings.Join(files, "|") != "/elsewhere|/workspace/open" {
			t.Fatalf("missing cwd or open file for %s: %v, %v", ids, files, err)
		}
		if _, err := scanProcPaths(root, func(string) (string, error) { return "", os.ErrPermission }, owner); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("unreadable process with IDs %s: %v", ids, err)
		}
	}
}

// The real process lookup sees a process whose working directory is inside the folder, and none in another one.
func TestProcessCwdInsideFindsAProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		if _, err := processCwdInside(context.Background(), t.TempDir()); err == nil {
			t.Fatal("no process listing here, yet no error")
		}
		return
	}
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("no lsof")
		}
	}
	busy := t.TempDir()
	sub := filepath.Join(busy, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "30")
	cmd.Dir = sub
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	privateScan := func(dir string) context.Context {
		t.Helper()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return context.WithValue(ctx, privateWorkspaceScan{}, realPath(dir))
	}
	if in, err := processCwdInside(privateScan(busy), busy); err != nil || !in {
		t.Fatalf("a process in %s: %v %v", sub, in, err)
	}
	empty := t.TempDir()
	if in, err := processCwdInside(privateScan(empty), empty); err != nil || in {
		t.Fatalf("an empty folder: %v %v", in, err)
	}
}
