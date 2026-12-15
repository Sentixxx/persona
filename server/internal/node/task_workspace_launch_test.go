package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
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
			// A workspace root may not pass through a symlink (managedworkspace.NoLinks), and macOS keeps t.TempDir() behind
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

func TestBackendWorkspaceCodexStartupFailureRecoveryAndFailClosed(t *testing.T) {
	t.Run("unprepared codex confirmed close clears launch and allows launcher switch retry", func(t *testing.T) {
		n, f, home, runtimeHost := piHerdrNode(t)
		home = resolved(t, home)
		n.home, n.dir = home, filepath.Join(home, ".persona")
		n.shellSettled, n.readyPoll = true, time.Millisecond
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})

		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_codex_unprep",
			OperationID:  "op_codex_unprep",
			UseID:        "launch_codex_unprep",
			Plan:         plan,
			TaskDispatch: true,
		}
		root := req.Plan.RootPath
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}

		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-codex", "label": "Codex"},
			"tab":       map[string]any{"tab_id": "w-codex:t1"},
			"root_pane": map[string]any{"pane_id": "w-codex:p1"},
		})
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w-codex:p1" {
				f.setScreen("w-codex:p1", codexStartError+" codex not found in PATH\n$ ")
			}
		})

		_, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_unprep",
			"workspace_label":   "Codex unprepared",
		})
		if err == nil || !strings.Contains(err.Error(), "codex not found in PATH") {
			t.Fatalf("want codex startup error, got %v", err)
		}
		if len(f.trace("tab.close")) != 1 {
			t.Fatalf("expected failed codex tab to close once, got %v", f.trace("tab.close"))
		}
		if insp := workspaceCall(t, n, "inspect", req); insp.Launch != nil {
			t.Fatalf("confirmed closed codex failure kept Launch receipt: %+v", insp.Launch)
		}
		emptyIndex := filepath.Join(n.dir, "task-workspaces", "sessions", taskworkspace.Hash("")+".json")
		if _, statErr := os.Stat(emptyIndex); !os.IsNotExist(statErr) {
			t.Fatalf("empty session ID was written to session index: %v", statErr)
		}

		// Immediate same-use retry switching launchers (e.g. codex -> agy) succeeds cleanly.
		hello := map[string]any{
			"runtime":   "agy",
			"label":     "Antigravity",
			"agent":     "agy",
			"launchers": []map[string]any{{"name": "agy", "agent": "agy"}},
			"caps":      map[string]any{"start": true, "backend_workspace_root": true},
		}
		rt := dialRuntimeAt(t, runtimeHost.path, hello)
		t.Cleanup(func() { _ = rt.conn.Close() })
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": map[string]any{"session_id": "agy-retry-1", "status": "working", "cwd": root}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rt.mu.Unlock()

		retried, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "agy",
			"host":              "agy",
			"prompt":            "investigate",
			"task_id":           "todo_codex_unprep",
			"workspace_label":   "Codex unprepared",
		})
		if err != nil {
			t.Fatalf("immediate retry after confirmed close failed: %v", err)
		}
		sess, ok := retried["session"].(map[string]any)
		if !ok || sess["session_id"] != "agy-retry-1" {
			t.Fatalf("unexpected retry result: %v", retried)
		}
	})

	t.Run("unprepared codex failed close stays fail-closed with operation_unknown", func(t *testing.T) {
		n, f, home, _ := piHerdrNode(t)
		home = resolved(t, home)
		n.home, n.dir = home, filepath.Join(home, ".persona")
		n.shellSettled, n.readyPoll = true, time.Millisecond
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})

		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_codex_failclosed",
			OperationID:  "op_codex_failclosed",
			UseID:        "launch_codex_failclosed",
			Plan:         plan,
			TaskDispatch: true,
		}
		root := req.Plan.RootPath
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}

		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-codex-fc", "label": "Codex"},
			"tab":       map[string]any{"tab_id": "w-codex-fc:t1"},
			"root_pane": map[string]any{"pane_id": "w-codex-fc:p1"},
		})
		f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w-codex-fc:p1" {
				f.setScreen("w-codex-fc:p1", codexStartError+" codex not found in PATH\n$ ")
			}
		})

		first, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_fc",
			"workspace_label":   "Codex failclosed",
		})
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		errObj, _ := first["error"].(map[string]any)
		reason, _ := errObj["reason"].(string)
		if errObj["code"] != "operation_unknown" || !strings.HasPrefix(reason, proto.CodeAgentStartStalled+":") || !strings.Contains(reason, "terminal unavailable") {
			t.Fatalf("expected fail-closed operation_unknown with stalled reason, got %v", first)
		}
		if insp := workspaceCall(t, n, "inspect", req); insp.Launch == nil {
			t.Fatal("failed close cleared Launch receipt")
		}
		second, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_fc",
			"workspace_label":   "Codex failclosed",
		})
		if err != nil {
			t.Fatalf("unexpected rpc err on retry: %v", err)
		}
		if errObj2, _ := second["error"].(map[string]any); errObj2["code"] != "operation_unknown" {
			t.Fatalf("retry after failed close must fail closed with operation_unknown, got %v", second)
		}
		if len(f.trace("workspace.create")) != 1 {
			t.Fatalf("failed close authorized duplicate workspace creation: %v", f.trace("workspace.create"))
		}
	})

	t.Run("rejectLaunch empty ID skips session index and pinned resume stays intact", func(t *testing.T) {
		n, _, home, _ := piHerdrNode(t)
		home = resolved(t, home)
		n.home, n.dir = home, filepath.Join(home, ".persona")
		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_reject_empty",
			OperationID:  "op_reject_empty",
			UseID:        "launch_reject_empty",
			Plan:         plan,
			TaskDispatch: true,
		}
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}
		e, lock, err := n.lockBackendReceipt(req.WorkspaceID, "start", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()

		b := &backendLaunch{executor: e, use: req.UseID, taskDispatch: true}
		if err := b.beforeDispatch(""); err != nil {
			t.Fatal(err)
		}
		// Unclosed rejection with empty ID leaves Launch intact and writes no empty index.
		if err := e.rejectLaunch("", false); err != nil {
			t.Fatal(err)
		}
		if e.journal.Launch == nil {
			t.Fatal("unclosed rejectLaunch cleared Launch")
		}
		// Confirmed close with empty ID clears Launch and writes no empty index.
		if err := b.clearConfirmedClosedLaunch(""); err != nil {
			t.Fatal(err)
		}
		if e.journal.Launch != nil {
			t.Fatalf("confirmed close kept Launch: %+v", e.journal.Launch)
		}
		emptyIndex := filepath.Join(n.dir, "task-workspaces", "sessions", taskworkspace.Hash("")+".json")
		if _, statErr := os.Stat(emptyIndex); !os.IsNotExist(statErr) {
			t.Fatalf("empty session ID was indexed: %v", statErr)
		}

		// Pinned resume must never clear an existing committed Launch receipt.
		if err := b.beforeDispatch(startID); err != nil {
			t.Fatal(err)
		}
		if err := e.recordLaunchSession(startID); err != nil {
			t.Fatal(err)
		}
		pinned := &backendLaunch{executor: e, use: req.UseID, taskDispatch: true, pinned: true}
		if err := pinned.clearConfirmedClosedLaunch(startID); err != nil {
			t.Fatal(err)
		}
		if e.journal.Launch == nil || e.journal.Launch.SessionID != startID {
			t.Fatalf("pinned resume cleared committed launch: %+v", e.journal.Launch)
		}
	})
}

func TestBackendWorkspaceOccupancyReason(t *testing.T) {
	root := t.TempDir()
	workingDir := filepath.Join(root, "repo")
	if err := os.Mkdir(workingDir, 0700); err != nil {
		t.Fatal(err)
	}
	executor := workspaceExecutor{n: &Node{agents: map[string]host.Agent{
		"active-session": {Cwd: filepath.Dir(root), ForegroundCwd: workingDir, AgentStatus: proto.StatusWorking},
	}}}
	executor.journal.Plan.RootPath = root
	problem := executor.cleanup(t.Context(), taskworkspace.Request{}).Error
	if problem == nil || problem.Code != "worktree_in_use" || !strings.Contains(problem.Reason, "active-session") || !strings.Contains(problem.Reason, workingDir) {
		t.Fatalf("cleanup should identify the occupying session and path: %+v", problem)
	}
	executor.journal.Uses = []string{"launch_held"}
	problem = executor.cleanup(t.Context(), taskworkspace.Request{}).Error
	if problem == nil || problem.Code != "worktree_in_use" || !strings.Contains(problem.Reason, "launch_held") || !strings.Contains(problem.Reason, root) {
		t.Fatalf("cleanup should identify the occupying launch and path: %+v", problem)
	}
}

func TestBackendWorkspaceClosedRuntimeLaunchRecovery(t *testing.T) {
	setupWorkspace := func(t *testing.T, wsID, opID, useID string) (*Node, *fakeHerdr, *RuntimeHost, taskworkspace.Request) {
		t.Helper()
		n, f, home, rh := piHerdrNode(t)
		home = resolved(t, home)
		n.home, n.dir = home, filepath.Join(home, ".persona")
		plan := workspacePlan(t, home, repository.LayoutContainer)
		req := taskworkspace.Request{
			WorkspaceID:  wsID,
			OperationID:  opID,
			UseID:        useID,
			Plan:         plan,
			TaskDispatch: true,
		}
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}
		return n, f, rh, req
	}

	writeLaunch := func(t *testing.T, n *Node, req taskworkspace.Request, launch *taskworkspace.Launch) {
		t.Helper()
		path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var journal workspaceJournal
		if err := json.Unmarshal(raw, &journal); err != nil {
			t.Fatal(err)
		}
		journal.Launch = launch
		if err := workspaceWrite(path, &journal); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("observedLaunch ignores other todo creation_id", func(t *testing.T) {
		node, fake, runtimeHost, req := setupWorkspace(t, "ws_obs_cid", "op_obs_cid", "launch_obs_cid")
		fake.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		writeLaunch(t, node, req, &taskworkspace.Launch{UseID: req.UseID, TaskDispatch: true})
		runtime := dialRuntimeAt(t, runtimeHost.path, map[string]any{
			"runtime": "agy", "name": "Antigravity", "agent": "agy", "version": "test",
			"caps": map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		other := map[string]any{
			"session_id": "agy-other-todo", "cwd": req.Plan.RootPath, "status": "done",
			"agent": "agy", "launcher": "agy", "started_by_persona": true,
			"source_kind": "runtime", "creation_id": "todo_other_task",
		}
		if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{other}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "other todo runtime session listed", func() bool {
			for _, session := range node.sessionList(t.Context(), false) {
				if session.SessionID == "agy-other-todo" {
					return true
				}
			}
			return false
		})
		executor, lock, err := node.lockBackendReceipt(req.WorkspaceID, "inspect", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if got := executor.observedLaunch(t.Context()); got != nil {
			t.Fatalf("observedLaunch adopted another to-do's session: %+v", got)
		}
		executor.journal.Launch.ExpectedSessionID = "agy-other-todo"
		if got := executor.observedLaunch(t.Context()); got != nil {
			t.Fatalf("a matching session ID overrode the conflicting task identity: %+v", got)
		}
	})

	t.Run("direct session.close on runtime releases launch lease immediately and across pre-close snapshot race", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_rt_close", "op_rt_close", "launch_rt_close")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const sid = "agy-c-c5265163-568d-43dc-8f57-820e6674f5fb"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
		n.state.put(sid, sessionState{Launcher: "agy-c", Cwd: req.Plan.RootPath, StartedAt: time.Now().Add(-10 * time.Minute).UTC()})

		rt := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy-c",
			"name":    "Antigravity C",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				// Simulate an older companion or preserved brain directory returning items without closed:true.
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rt.mu.Unlock()
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusDone,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "runtime lists done session", func() bool {
			h, _, known := n.runtimes.belongs(sid)
			if !known || h == nil {
				return false
			}
			_, ok := h.row(sid)
			return ok
		})

		// While the accepted task's runtime session is still open (Terminal cleanup: skipped), release must fail closed.
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("open done runtime session released checkout: %+v", r)
		}

		// Continuation handoff invokes direct session.close; runtime does not push an updated runtime.sessions yet.
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("session.close failed: %v", err)
		}
		if got := n.stopCause(sid); got != proto.StopUser {
			t.Fatalf("stopCause after direct session.close = %q, want %q", got, proto.StopUser)
		}
		h, _, known := n.runtimes.belongs(sid)
		if !known || h == nil {
			t.Fatal("runtime ownership lost after session.close")
		}
		if _, stillListed := h.row(sid); stillListed {
			t.Fatal("stale row remained listed immediately after session.close")
		}

		// Even if an in-flight pre-close runtime.sessions snapshot arrives reporting StatusDone, release must still succeed.
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusDone,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "pre-close snapshot re-inserted done row", func() bool {
			_, ok := h.row(sid)
			return ok
		})
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("release after direct session.close with pre-close snapshot failed: %+v", r)
		}

		// Re-acquire and verify a later StatusWorking push clears closed/stop state and restores fail-closed protection.
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatal(acq.Error)
		}
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusWorking,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "working row cleared closed state", func() bool {
			row, ok := h.row(sid)
			return ok && row.Status == proto.StatusWorking && !h.isClosed(sid)
		})
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("resumed working runtime session released checkout: %+v", r)
		}

		// Close again and verify immediate release without waiting for runtime.sessions.
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("second session.close failed: %v", err)
		}
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("immediate release after direct session.close failed: %+v", r)
		}
		// A post-close empty list retires the transitional mark, but the successful
		// close's stop provenance still releases an older companion's readable history.
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatal(acq.Error)
		}
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatal(err)
		}
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "post-close empty snapshot", func() bool { return !h.isClosed(sid) })
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("post-close empty snapshot lost confirmed stop provenance: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after direct session.close failed: %+v", r)
		}
	})

	t.Run("post-restart closed runtime session with preserved transcript releases via closed items flag", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_rt_closed_restart", "op_rt_closed_restart", "launch_rt_closed_restart")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const sid = "agy-c-11111111-2222-4333-8444-555555555555"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})

		// Both agy (prefix of agy-c-) and agy-c connect after restart with empty listed sessions.
		rtBase := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rtBase.mu.Lock()
		rtBase.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return nil, &rpc.Error{Code: codeNotFound, Message: "session not found"}
			}
			return map[string]any{"ok": true}, nil
		}
		rtBase.mu.Unlock()
		if err := rtBase.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}

		rtC := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy-c",
			"name":    "Antigravity C",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		var itemsClosed atomic.Bool
		rtC.mu.Lock()
		rtC.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				if itemsClosed.Load() {
					return map[string]any{"items": []any{}, "closed": true}, nil
				}
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rtC.mu.Unlock()
		if err := rtC.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "both prefix runtimes listed", func() bool { return len(n.runtimes.listedByPrefix(sid)) == 2 })

		// Aged-out open session (items returned without closed:true) must stay fail-closed.
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("aged-out open agy-c session released checkout: %+v", r)
		}

		// Closed session with preserved transcript (items returned with closed:true) releases cleanly.
		itemsClosed.Store(true)
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("post-restart closed agy-c session did not release: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after post-restart closed agy-c release failed: %+v", r)
		}

		// Local presence lock must still veto release even when session.items reports closed:true.
		n2, f2, rh2, req2 := setupWorkspace(t, "ws_rt_closed_lock", "op_rt_closed_lock", "launch_rt_closed_lock")
		f2.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const agySID = "agy-22222222-3333-4444-8555-666666666666"
		writeLaunch(t, n2, req2, &taskworkspace.Launch{UseID: req2.UseID, SessionID: agySID, TaskDispatch: true})
		prevProbe := agyPresenceLockProbe
		agyPresenceLockProbe = func(string) agyLockState { return agyLockHeld }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })
		rtLock := dialRuntimeAt(t, rh2.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rtLock.mu.Lock()
		rtLock.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return map[string]any{"items": []any{}, "closed": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rtLock.mu.Unlock()
		if err := rtLock.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "agy listed sessions", func() bool { return n2.runtimes.hasListedRuntimePrefix(agySID) })
		if r := workspaceCall(t, n2, "release", req2); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("locally held presence lock released checkout on closed:true items: %+v", r)
		}
	})
}

// The close/list race is a registry invariant and needs no listening socket.
func TestRuntimeCloseRegistryKeepsHistoryAndClearsOnWork(t *testing.T) {
	const id = "toy-session"
	b := newRuntimeRegistry()
	h := &runtimeConn{serial: 1, ready: true, hello: runtimeHello{Runtime: "toy"}, stopCauses: map[string]proto.StopCause{id: proto.StopUser}}
	b.conns[1] = h
	b.known[id] = knownSession{runtime: "toy"}
	received := []proto.Session{{SessionID: id, Status: proto.StatusDone}}
	b.setSessions(h, received)
	b.markClosed(h, id)
	if received[0].SessionID != id || received[0].Status != proto.StatusDone {
		t.Fatal("close mutated the runtime notification's input snapshot")
	}
	if _, listed := h.row(id); listed || !h.isClosed(id) {
		t.Fatal("successful close retained its stale row or lost its close evidence")
	}
	if owner, _, known := b.belongs(id); !known || owner != h {
		t.Fatal("successful close lost readable history routing")
	}
	b.setSessions(h, []proto.Session{{SessionID: id, Status: proto.StatusDone}})
	if !h.isClosed(id) {
		t.Fatal("an in-flight pre-close snapshot erased the close evidence")
	}
	b.setSessions(h, []proto.Session{{SessionID: id, Status: proto.StatusWorking}})
	if h.isClosed(id) {
		t.Fatal("new work retained stale close evidence")
	}
	if _, stopped := h.stopCause(id); stopped {
		t.Fatal("new work retained a stale stop cause")
	}
	b.markClosed(h, id)
	h.setStopCause(id, proto.StopUser)
	b.setSessions(h, nil)
	if h.isClosed(id) {
		t.Fatal("a post-close removal retained the transitional close mark")
	}
	if cause, stopped := h.stopCause(id); !stopped || cause != proto.StopUser {
		t.Fatal("a post-close removal erased the confirmed stop provenance")
	}
}

func TestWorkspaceRuntimeStopProbeRequiresPositiveEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   any
		err     error
		stopped bool
	}{
		{name: "closed", reply: map[string]any{"closed": true}, stopped: true},
		{name: "open", reply: map[string]any{"items": []any{}}},
		{name: "missing", err: &rpc.Error{Code: codeNotFound, Message: "session not found"}, stopped: true},
		{name: "unavailable", err: &rpc.Error{Code: "unavailable", Message: "runtime unavailable"}},
		{name: "malformed close flag", reply: map[string]any{"closed": "true"}},
		{name: "malformed items with close flag", reply: map[string]any{"closed": true, "items": "not an array"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeRuntimeConn(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				var args struct {
					SessionID string `json:"session_id"`
					Limit     int    `json:"limit"`
				}
				if json.Unmarshal(raw, &args) != nil || method != "session.items" || args.SessionID != "toy-session" || args.Limit != 1 {
					t.Errorf("unexpected close probe: %s %s", method, raw)
				}
				return tc.reply, tc.err
			})
			if got := (&workspaceExecutor{}).runtimeConfirmsStopped(t.Context(), h, "toy-session"); got != tc.stopped {
				t.Fatalf("stopped = %v, want %v", got, tc.stopped)
			}
		})
	}
}
