package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func TestOrcaBackendWorkspaceLaunchCwd(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mismatch      bool
		confirmClose  bool
		rootContainer bool
	}{
		{name: "foreground directory"},
		{name: "confirmed close allows retry", mismatch: true, confirmClose: true},
		{name: "unconfirmed close blocks retry", mismatch: true, rootContainer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, o, procs, home := orcaNode(t)
			home = resolved(t, home)
			n.home, n.dir = home, filepath.Join(home, ".persona")
			n.shellSettled, n.readyPoll = true, time.Millisecond
			n.claudeStart, n.claudeReady = 5*time.Second, 5*time.Second
			h := n.hosts.Get(host.Orca).(*orcaHost)
			req := taskworkspace.Request{WorkspaceID: "ws_orca", OperationID: "op_orca", UseID: "launch_orca",
				Plan: workspacePlan(t, home, repository.LayoutContainer)}
			root := req.Plan.RootPath
			if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
				t.Fatal(ready.Error, ready.State)
			}
			if record := workspaceCall(t, n, "acquire", req); record.Error != nil {
				t.Fatal(record.Error)
			}

			container := mkdir(t, filepath.Join(home, "orca-container"))
			if tc.rootContainer {
				container = root
			}
			other := mkdir(t, filepath.Join(home, "other-directory"))
			const tree, tab, leaf, handle = "wt-orca", "tab-orca", "leaf-orca", "handle-orca"
			const pane = tab + ":" + leaf
			const retryID = "0e000000-0000-4000-8000-000000000021"
			o.SetWorktrees(orcarttest.Worktree(tree, container, "refs/heads/main", orcarttest.Agent(pane, "claude", "done")))
			o.SetScreen(handle, screenFixture(t, "claude-2.1.312-empty-162.txt"))
			writeClaudePID(t, home, 4242, startID)
			writeClaudePID(t, home, 4343, retryID)
			o.Handle("terminal.create", func(map[string]any) any {
				term := orcarttest.Terminal(handle, tab, leaf, tree, container, "refs/heads/main", "Agent", "")
				o.SetTerminals(term)
				cwd, pid := root, 4242
				if o.Count("terminal.create") > 1 {
					pid = 4343
				} else if tc.mismatch {
					cwd = other
				}
				procs.set(pane, orcaProc{pid: pid, agent: "claude", cwd: cwd})
				h.mu.Lock()
				h.procsAt = time.Time{}
				h.mu.Unlock()
				return map[string]any{"terminal": term}
			})
			o.Handle("terminal.close", func(map[string]any) any {
				if tc.confirmClose {
					o.SetTerminals()
					procs.set(pane)
				}
				return map[string]any{"close": map[string]any{"handle": handle, "ptyKilled": tc.confirmClose}}
			})
			start := func(id string) map[string]any {
				t.Helper()
				out, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
					"backend_workspace": req, "cwd": root, "session_id": id,
				})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			assertSession := func(out map[string]any, id string) {
				t.Helper()
				session, _ := out["session"].(map[string]any)
				if session["session_id"] != id || session["cwd"] != root || session["workspace_id"] != tree {
					t.Fatalf("want session %s in checkout %q and Orca worktree %q, got %v", id, root, tree, out)
				}
			}
			assertProblem := func(out map[string]any, code string) {
				t.Helper()
				problem, _ := out["error"].(map[string]any)
				if problem["code"] != code {
					t.Fatalf("want %s, got %v", code, out)
				}
			}
			first := start(startID)
			if !tc.mismatch {
				assertSession(first, startID)
				a, err := h.Agent(t.Context(), host.PaneRef{Kind: host.Orca, ID: pane})
				if err != nil || a.Cwd != container || a.ForegroundCwd != root {
					t.Fatalf("Orca attribution: %+v, %v", a, err)
				}
				if got := n.sessionFor(retryID, *a); got.Cwd != container {
					t.Fatalf("ordinary Orca session reports %q, want %q", got.Cwd, container)
				}
				st, _ := n.state.get(startID)
				st.OrcaBackendWorkspace = false // the hub carries no copy of the marker
				restored := map[string]sessionState{startID: st, retryID: st}
				n.restoreBackendOrcaStarts(restored)
				if !restored[startID].OrcaBackendWorkspace || restored[retryID].OrcaBackendWorkspace {
					t.Fatalf("restored Orca directory scope: %v", restored)
				}
				assertSession(start(retryID), startID)
				if o.Count("terminal.create") != 1 || o.Count("terminal.close") != 0 {
					t.Fatalf("live retry changed terminal: %v", o.Trace("terminal.create", "terminal.close"))
				}
				return
			}
			assertProblem(first, "result_mismatch")
			if o.Count("terminal.close") != 1 {
				t.Fatalf("expected one close attempt, got %v", o.Trace("terminal.close"))
			}
			receipt := workspaceCall(t, n, "inspect", req)
			if tc.confirmClose {
				if receipt.Launch != nil {
					t.Fatalf("closed mismatch kept a launch receipt: %+v", receipt.Launch)
				}
				if _, lock, err := n.pinBackendSession(t.Context(), startID, root, true); err == nil {
					if lock != nil {
						lock.Close()
					}
					t.Fatal("old session can reopen the released launch")
				}
				assertSession(start(retryID), retryID)
				if o.Count("terminal.create") != 2 {
					t.Fatal("confirmed close did not allow a fresh start")
				}
			} else {
				if receipt.Launch == nil || receipt.Launch.SessionID != startID {
					t.Fatalf("unconfirmed close lost its session receipt: %+v", receipt.Launch)
				}
				assertProblem(start(retryID), "operation_unknown")
				if o.Count("terminal.create") != 1 {
					t.Fatal("unconfirmed close authorized a duplicate start")
				}
			}
		})
	}
}

func TestBackendWorkspaceLaunchAndRepositoryRouting(t *testing.T) {
	for _, tc := range []struct {
		name     string
		layout   repository.Layout
		branches []string
		local    bool
	}{
		{name: "root", layout: repository.LayoutRoot, branches: []string{"trunk"}},
		{name: "container", layout: repository.LayoutContainer, branches: []string{"trunk", "develop"}},
		{name: "no repositories", layout: repository.LayoutContainer},
		{name: "local dispatch", layout: repository.LayoutRoot, local: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home, runtimeHost := piHerdrNode(t)
			// A workspace root may not pass through a symlink (workspaceNoLinks), and macOS keeps t.TempDir() behind
			// /var: take the home resolved, as workspaceTemp does for the other backend workspace tests.
			home = resolved(t, home)
			n.home, n.dir = home, filepath.Join(home, ".persona")
			var urls []string
			for _, branch := range tc.branches {
				urls = append(urls, workspaceRemote(t, branch))
			}
			var plan workspacenaming.Plan
			if tc.local {
				source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
				plan = localWorkspacePlan(t, n, source, "")
			} else {
				plan = workspacePlan(t, home, tc.layout, urls...)
			}
			req := taskworkspace.Request{WorkspaceID: "ws_example", OperationID: "op_example", UseID: "launch_example", Plan: plan, TaskDispatch: tc.local}
			root := req.Plan.RootPath
			ready := workspaceCall(t, n, "prepare", req)
			if ready.State != "ready" {
				t.Fatal(ready.Error, ready.State)
			}
			params := map[string]any{"backend_workspace": req, "cwd": root, "session_id": startID}
			if tc.local {
				params["task_id"], params["workspace_label"] = "todo_example", "Example task"
			}
			start := func() map[string]any {
				t.Helper()
				out, err := request(t, n, devicewire.MethodStartBackendSession, params)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			if got := start(); got["error"] == nil {
				t.Fatalf("unclaimed start: %v", got)
			}
			if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
				t.Fatal(r.Error)
			}
			params["cwd"] = home
			if got := start(); got["error"] == nil {
				t.Fatalf("accepted another cwd: %v", got)
			}
			params["cwd"] = root
			params["host"] = "missing-engine"
			if _, err := request(t, n, devicewire.MethodStartBackendSession, params); err == nil {
				t.Fatal("unknown engine accepted")
			}
			if failed := workspaceCall(t, n, "inspect", req); failed.State != "ready" || failed.Launch != nil {
				t.Fatal("pre-dispatch failure changed ready workspace", failed.State, failed.Launch)
			}
			delete(params, "host")
			f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w-task", "label": "Example"}, "tab": map[string]any{"tab_id": "w-task:t1"}, "root_pane": map[string]any{"pane_id": "w-task:p1"}})
			startHerdr(f, "w-task:p1", proto.StatusIdle)
			f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": proto.StatusIdle, "pane_id": "w-task:p1", "tab_id": "w-task:t1", "workspace_id": "w-task", "cwd": root}})
			f.setScreen("w-task:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
			got := start()
			session, ok := got["session"].(map[string]any)
			if !ok || session["cwd"] != root || session["session_id"] != startID {
				t.Fatalf("unexpected start: %v", got)
			}
			if tc.local {
				space, ok := got["task_workspace"].(map[string]any)
				if !ok || space["workspace_id"] != "w-task" || space["task_id"] != "todo_example" {
					t.Fatal("local dispatch lost leader terminal placement", got)
				}
			}
			creates := f.trace("workspace.create")
			if len(creates) != 1 || !strings.Contains(creates[0], root) || len(f.trace("worktree.create")) != 0 {
				t.Fatalf("native placement: %v", creates)
			}
			receipt := workspaceCall(t, n, "inspect", req)
			if receipt.Launch == nil || receipt.Launch.SessionID != startID || receipt.Launch.UseID != req.UseID {
				t.Fatalf("wrong receipt: %v", receipt.Launch)
			}
			start()
			if len(f.trace("workspace.create")) != 1 {
				t.Fatal("duplicate engine launch")
			}
			if r := workspaceCall(t, n, "release", req); r.Error == nil {
				t.Fatal("released without evidence of stop")
			}
			if r := workspaceCall(t, n, "cleanup", req); r.State != "ready" || r.Error == nil || r.Error.Code != "worktree_in_use" {
				t.Fatal("cleanup did not preserve the active workspace", r.State, r.Error)
			}
			if err := n.guardBackendDeletion(root); err == nil {
				t.Fatal("native cleanup can remove the backend root")
			}
			for _, repo := range ready.Repositories {
				workspaceGit(t, repo.Path, "config", "user.name", "Example")
				workspaceGit(t, repo.Path, "config", "user.email", "me@example.com")
				name := repo.RepoID + ".txt"
				if err := os.WriteFile(filepath.Join(repo.Path, name), []byte("local work"), 0600); err != nil {
					t.Fatal(err)
				}
				target := map[string]any{"backend_workspace_id": req.WorkspaceID, "repo_id": repo.RepoID, "paths": []string{name}, "message": "Update " + repo.RepoID}
				for _, verb := range []string{"stage", "commit"} {
					if got, err := request(t, n, "git.backend."+verb, target); err != nil || got["ok"] == false {
						t.Fatal(verb, got, err)
					}
				}
				if msg := strings.TrimSpace(workspaceGit(t, repo.Path, "log", "-1", "--format=%s")); msg != "Update "+repo.RepoID {
					t.Fatal(msg)
				}
			}
			if _, err := request(t, n, "git.backend.status", map[string]any{"backend_workspace_id": req.WorkspaceID, "repo_id": "absent", "cwd": root}); err == nil {
				t.Fatal("fell back to first repository")
			}
			n.state.stopped(startID, proto.StopTaskCompleted)
			if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil {
				t.Fatal("confirmed stop did not release", r.Error, r.Launch)
			}
			if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": startID, "cwd": root}); err == nil {
				t.Fatal("retired session reopened a released checkout")
			}
			if len(ready.Repositories) == 0 {
				if r := workspaceCall(t, n, "cleanup", req); r.State != "removed" || r.Error != nil {
					t.Fatal("stopped workspace was not removed", r.State, r.Error)
				}
				return
			}
			req.UseID = "launch_next"
			if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
				t.Fatal("could not reuse ready checkout", r.Error)
			}
			if err := n.useEngine(t.Context(), proto.EnginePaseo); err != nil {
				t.Fatal(err)
			}
			hello := paseoEngineHello()
			hello["caps"].(map[string]any)["backend_workspace_root"] = !tc.local
			rt := dialRuntimeAt(t, runtimeHost.path, hello)
			rt.mu.Lock()
			rt.answer = func(method string, raw json.RawMessage) (any, error) {
				if method == "session.start" {
					var input struct {
						Cwd  string `json:"cwd"`
						Root bool   `json:"backend_workspace_root"`
					}
					if err := json.Unmarshal(raw, &input); err != nil || input.Root == tc.local || input.Cwd != root {
						return nil, os.ErrInvalid
					}
				}
				return map[string]any{"session": map[string]any{"session_id": "paseo-next", "status": "idle", "cwd": root}}, nil
			}
			rt.mu.Unlock()
			params["backend_workspace"], params["host"], params["launcher"] = req, "paseo", "paseo-claude"
			delete(params, "session_id")
			switched := start()
			actual, ok := switched["session"].(map[string]any)
			if !ok || actual["session_id"] != "paseo-next" || actual["cwd"] != root || len(rt.got("session.start")) != 1 {
				t.Fatal("switch failed", switched)
			}
			for _, repo := range ready.Repositories {
				if msg := strings.TrimSpace(workspaceGit(t, repo.Path, "log", "-1", "--format=%s")); msg != "Update "+repo.RepoID {
					t.Fatal("switch reset repository", msg)
				}
			}
		})
	}
}
