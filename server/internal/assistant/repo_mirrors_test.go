package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type repoMirrorTestHub struct {
	*fakeHub
	onCall func(ctx context.Context, machine, method string, params json.RawMessage) (any, error)
}

func (h *repoMirrorTestHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if h.onCall != nil && call.Device != DeviceAll && call.Method != DeviceDevicesList {
		res, err := h.onCall(ctx, call.Device, call.Method, call.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}
	return h.fakeHub.DeviceCall(ctx, call)
}

// memRepoMirrorStore adds in-memory repoMirrorStore persistence on top of containerWorkspaceMemStore.
type memRepoMirrorStore struct {
	*containerWorkspaceMemStore
	*platformtest.MirrorRows
}

func newMemRepoMirrorStore() *memRepoMirrorStore {
	return &memRepoMirrorStore{newContainerWorkspaceMemStore(), platformtest.NewMirrorRows()}
}

func seedMirrorRepo(t *testing.T, st *memRepoMirrorStore, repoID, repoURL string) {
	t.Helper()
	id, err := repository.Parse(repoURL, "")
	if err != nil {
		t.Fatal(err)
	}
	doc := repositoryDocument{
		Revision: 1,
		Repositories: []RepositoryBinding{{
			Identity: id,
			ID:       repoID,
			Name:     repoID,
			CloneURL: repoURL,
		}},
	}
	if err := st.PutSetting(t.Context(), repositoriesKey, doc); err != nil {
		t.Fatal(err)
	}
}

func TestRepoMirrorHTTPRoutesValidationAndLifecycle(t *testing.T) {
	st := newMemRepoMirrorStore()
	seedMirrorRepo(t, st, "repo_web", "https://github.com/example/web")

	baseHub := newFakeHub()
	baseHub.devices = []Device{{ID: "dev1", Name: "Dev 1", Online: true}}
	var ensureCalls, removeCalls int
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	hub := &repoMirrorTestHub{
		fakeHub: baseHub,
		onCall: func(_ context.Context, machine, method string, _ json.RawMessage) (any, error) {
			switch method {
			case repository.MethodRepoMirrorEnsure:
				ensureCalls++
				t0 := now
				return repository.MirrorInfo{
					RepoID:       "repo_web",
					Path:         "/home/example/.persona/repos/repo_web.git",
					Exists:       true,
					CloneURL:     "https://github.com/example/web",
					DefaultRef:   "refs/heads/main",
					HeadCommit:   strings.Repeat("a", 40),
					LastSyncedAt: t0,
					DiskBytes:    4096,
					Fetched:      true,
				}, nil
			case repository.MethodRepoMirrorRemove:
				removeCalls++
				return repository.MirrorRemoveResponse{RepoID: "repo_web", Removed: true, FreedBytes: 4096}, nil
			default:
				return nil, errors.New("unexpected method " + method)
			}
		},
	}

	s := New(Options{Hub: hub, Store: func() Store { return st }})

	// 1. Default unconfigured GET returns enabled=false, auto_sync=false.
	w := placeDo(s, "", http.MethodGet, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", "")
	if w.Code != 200 {
		t.Fatalf("GET default: %d %s", w.Code, w.Body)
	}
	var got struct{ Mirror repository.RepoMirrorRecord }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Mirror.Enabled || got.Mirror.AutoSync ||
		got.Mirror.MachineID != wireids.MachineID("dev1") || got.Mirror.RepoID != repository.RepositoryID("repo_web") {
		t.Fatalf("expected default disabled mirror: %+v (%v)", got, err)
	}

	// 2. Reject auto_sync=true when enabled=false, out-of-range interval, and read-only role.
	if w := placeDo(s, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":false,"auto_sync":true}`); w.Code != 400 {
		t.Fatalf("expected 400 for auto_sync without enabled, got %d %s", w.Code, w.Body)
	}
	if w := placeDo(s, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":true,"sync_interval_minutes":5}`); w.Code != 400 {
		t.Fatalf("expected 400 for interval < 15, got %d %s", w.Code, w.Body)
	}
	if w := placeDo(s, "read", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":false}`); w.Code != 403 {
		t.Fatalf("expected 403 for read-only role, got %d %s", w.Code, w.Body)
	}

	// 3. Enable mirror (auto_sync=false), reject malformed sync payloads, and run explicit sync.
	w = placeDo(s, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":false,"sync_interval_minutes":30}`)
	if w.Code != 200 {
		t.Fatalf("PUT enable: %d %s", w.Code, w.Body)
	}
	for _, badBody := range []string{
		`{"force":true} garbage`,
		`{"force":true}{}`,
		`{"force":true,"extra":1}`,
		`not-json`,
	} {
		if w := placeDo(s, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", badBody); w.Code != 400 || ensureCalls != 0 {
			t.Fatalf("POST sync bad body %q: code=%d calls=%d body=%s", badBody, w.Code, ensureCalls, w.Body)
		}
	}
	// Empty body is valid and triggers a normal TTL sync.
	if w := placeDo(s, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", ""); w.Code != 200 || ensureCalls != 1 {
		t.Fatalf("POST sync empty body: %d calls=%d %s", w.Code, ensureCalls, w.Body)
	}
	w = placeDo(s, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", `{"force":true}`)
	if w.Code != 200 || ensureCalls != 2 {
		t.Fatalf("POST sync: %d calls=%d %s", w.Code, ensureCalls, w.Body)
	}
	var synced struct {
		Mirror repository.RepoMirrorRecord
		Live   repository.MirrorInfo
	}
	if err := json.Unmarshal(w.Body.Bytes(), &synced); err != nil || synced.Mirror.LastHeadCommit != strings.Repeat("a", 40) || synced.Mirror.DiskBytes != 4096 {
		t.Fatalf("unexpected sync payload: %+v (%v)", synced, err)
	}

	// 4. List mirrors returns the configured row.
	w = placeDo(s, "", http.MethodGet, "/api/v1/assistant/repositories/mirrors?machine_id=dev1", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "repo_web") {
		t.Fatalf("GET list: %d %s", w.Code, w.Body)
	}

	// 5. Delete removes on Node and clears Manager persistence.
	w = placeDo(s, "", http.MethodDelete, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", "")
	if w.Code != 200 || removeCalls != 1 {
		t.Fatalf("DELETE: %d removeCalls=%d %s", w.Code, removeCalls, w.Body)
	}
	rec, _ := st.RepoMirror(t.Context(), "dev1", "repo_web")
	if rec != nil {
		t.Fatalf("expected persisted mirror deleted, got %+v", rec)
	}
}

func TestRepoMirrorExplicitSyncRespectsEnrollmentPolicy(t *testing.T) {
	store := newMemRepoMirrorStore()
	seedMirrorRepo(t, store, "repo_web", "https://github.com/example/web")
	calls := 0
	hub := &repoMirrorTestHub{fakeHub: newFakeHub(), onCall: func(_ context.Context, machine, method string, _ json.RawMessage) (any, error) {
		if machine != "dev1" || method != repository.MethodRepoMirrorEnsure {
			t.Fatalf("unexpected call to %s on %s", method, machine)
		}
		calls++
		return repository.MirrorInfo{RepoID: "repo_web", Exists: true, Fetched: true}, nil
	}}
	hub.devices = []Device{{ID: "dev1", Online: true}, {ID: "dev2"}}
	service := New(Options{Hub: hub, Store: func() Store { return store }})
	const path = "/api/v1/assistant/repositories/repo_web/mirrors/dev1"
	check := func(method, route, body string, status, wantCalls int) {
		t.Helper()
		response := placeDo(service, "", method, route, body)
		if response.Code != status || calls != wantCalls {
			t.Fatalf("%s %s: %d %s, calls=%d", method, route, response.Code, response.Body, calls)
		}
	}
	check(http.MethodPut, assistantwire.RepoMirrorDefaultsPath, `{"mode":"off"}`, 200, 0)
	check(http.MethodPost, path+"/sync", "", 404, 0)
	check(http.MethodPut, assistantwire.RepoMirrorDefaultsPath, `{"mode":"on_demand"}`, 200, 0)
	check(http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev2/sync", "", 503, 0)
	if rows, err := store.ListRepoMirrors(t.Context(), "", ""); err != nil || len(rows) != 0 {
		t.Fatalf("enrolled without permission or offline: %+v, %v", rows, err)
	}
	check(http.MethodPost, path+"/sync", "", 200, 1)
	check(http.MethodPut, path, `{"enabled":false}`, 200, 1)
	check(http.MethodPost, path+"/sync", `{"force":true}`, 404, 1)
	check(http.MethodPut, path, `{"enabled":true,"manual_only":true}`, 200, 1)
	check(http.MethodPost, path+"/sync", `{"force":true}`, 200, 2)
}

func TestPrepareBackendWorkspaceUsesEnabledMirrorAndFallsBackCleanly(t *testing.T) {
	setup := func(t *testing.T, enabled *bool, ensureErr, enrollmentErr error) (ensureCalls int, prepareMirrorRepos []string, config *repository.RepoMirrorRecord) {
		t.Helper()
		st := newMemRepoMirrorStore()
		st.EnrollmentErr = enrollmentErr
		seedMirrorRepo(t, st, "repo_web", "https://github.com/example/web")
		id, _ := repository.Parse("https://github.com/example/web", "")
		now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

		if enabled != nil {
			if _, err := st.UpsertRepoMirrorConfig(t.Context(), repository.RepoMirrorRecord{
				MachineID:           "dev1",
				RepoID:              "repo_web",
				Enabled:             *enabled,
				AutoSync:            false,
				SyncIntervalMinutes: 30,
				UpdatedAt:           now,
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Save todo, repository binding, and workspace naming plan.
		st.todos["todo_1"] = db.TodoRow{ID: "todo_1", Title: "Mirror test", CreatedAt: now, UpdatedAt: now}
		st.memRepoStore.sets["todo_1"] = repository.TaskSet{
			SchemaVersion: 1,
			TodoID:        "todo_1",
			Revision:      1,
			Repositories: []repository.TaskRepository{{
				RepoID:       "repo_web",
				RequestedRef: repository.RequestedRef{Kind: "default"},
				SourceSnapshot: repository.SourceSnapshot{
					Identity:        id,
					CloneURL:        "https://github.com/example/web",
					TransportOrigin: "canonical_default",
					CatalogRevision: 1,
				},
			}},
		}
		snap, err := repository.Snapshot("assistant", "todo_1", 1, st.memRepoStore.sets["todo_1"].Repositories, []string{"repo_web"})
		if err != nil {
			t.Fatal(err)
		}
		src := workspacenaming.Source{
			Manager:      "assistant",
			TodoID:       "todo_1",
			Title:        "Mirror test",
			MachineID:    "dev1",
			PlannedAt:    now,
			Timezone:     "UTC",
			Rules:        workspacenaming.Defaults(),
			Layout:       repository.LayoutRoot,
			Repositories: snap,
		}
		preview := workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: "/home/example"})
		if preview.Plan == nil {
			t.Fatal(preview)
		}
		if _, err := st.SaveWorkspaceNamingPlan(t.Context(), "todo_1", "op_mirror_1", 0, *preview.Plan); err != nil {
			t.Fatal(err)
		}

		baseHub := newFakeHub()
		baseHub.devices = []Device{{ID: "dev1", Name: "Dev 1", Online: true}}
		hub := &repoMirrorTestHub{
			fakeHub: baseHub,
			onCall: func(ctx context.Context, _ string, method string, raw json.RawMessage) (any, error) {
				switch method {
				case "task.workspace.capabilities":
					return map[string]any{"capability": taskworkspace.Capability, "start": true}, nil
				case repository.MethodRepoMirrorEnsure:
					ensureCalls++
					deadline, ok := ctx.Deadline()
					remaining := time.Until(deadline)
					if !ok || remaining <= repository.MirrorColdFetchTimeout || remaining > repositorywire.MirrorEnsureTimeout {
						t.Errorf("mirror RPC has %v remaining, want the cold fetch budget plus time for the reply", remaining)
					}
					var req repository.MirrorEnsureRequest
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					if req.TTLSeconds != repository.DefaultMirrorFetchTTLSeconds || req.Force {
						t.Errorf("expected on-demand ensure with default TTL: %+v", req)
					}
					if ensureErr != nil {
						return nil, ensureErr
					}
					t0 := now
					return repository.MirrorInfo{
						RepoID:       "repo_web",
						Exists:       true,
						HeadCommit:   strings.Repeat("c", 40),
						DefaultRef:   "refs/heads/main",
						LastSyncedAt: t0,
						DiskBytes:    2048,
						Fetched:      true,
					}, nil
				case "task.workspace.prepare":
					var req taskworkspace.Request
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					prepareMirrorRepos = slices.Clone(req.MirrorRepos)
					return taskworkspace.Record{
						SchemaVersion:   1,
						WorkspaceID:     req.WorkspaceID,
						OperationID:     req.OperationID,
						NodeOperationID: req.OperationID,
						Plan:            req.Plan,
						InputDigest:     taskworkspace.InputKey(req.Plan),
						State:           "ready",
						Repositories: []taskworkspace.Instance{{
							RepoID:         "repo_web",
							Input:          req.Plan.Source.Repositories.Repositories[0],
							RelativePath:   req.Plan.Repositories[0].RelativePath,
							Path:           req.Plan.Repositories[0].AbsolutePath,
							CommonDir:      "/home/example/.persona/task-workspaces/x/git/repo_web.git",
							TaskBranch:     req.Plan.Repositories[0].TaskBranch,
							ResolvedRef:    "refs/heads/main",
							ResolvedCommit: strings.Repeat("c", 40),
							State:          "ready",
						}},
						Uses: []string{},
					}, nil
				default:
					return nil, errors.New("unexpected method " + method)
				}
			},
		}

		s := New(Options{Hub: hub, Store: func() Store { return st }})

		rec, err := s.PrepareBackendWorkspace(t.Context(), "todo_1", "op_mirror_1")
		if err != nil || rec == nil || rec.State != "ready" {
			t.Fatalf("PrepareBackendWorkspace did not return a ready workspace: %+v, %v", rec, err)
		}
		config, err = st.RepoMirror(t.Context(), "dev1", "repo_web")
		if err != nil {
			t.Fatal(err)
		}
		return ensureCalls, prepareMirrorRepos, config
	}

	t.Run("missing mirror config enrolls on demand", func(t *testing.T) {
		calls, mirrorRepos, config := setup(t, nil, nil, nil)
		if calls != 1 || !slices.Equal(mirrorRepos, []string{"repo_web"}) {
			t.Fatalf("expected one mirror ensure and a mirror hint: calls=%d repos=%v", calls, mirrorRepos)
		}
		if config == nil || !config.Enabled || config.AutoSync || !config.NextSyncAt.IsZero() ||
			config.SyncIntervalMinutes != repository.DefaultMirrorSyncIntervalMinutes || config.LastSyncedAt.IsZero() {
			t.Fatalf("expected a synced on-demand mirror with periodic sync off: %+v", config)
		}
	})

	t.Run("explicit opt-out skips mirror ensure and use", func(t *testing.T) {
		calls, mirrorRepos, config := setup(t, new(false), nil, nil)
		if calls != 0 || len(mirrorRepos) != 0 || config == nil || config.Enabled {
			t.Fatalf("expected disabled config and no mirror work: calls=%d repos=%v config=%+v", calls, mirrorRepos, config)
		}
	})

	t.Run("mirror enabled refreshes and passes MirrorRepos", func(t *testing.T) {
		calls, mirrorRepos, _ := setup(t, new(true), nil, nil)
		if calls != 1 || !slices.Equal(mirrorRepos, []string{"repo_web"}) {
			t.Fatalf("expected one mirror ensure and a mirror hint: calls=%d repos=%v", calls, mirrorRepos)
		}
	})

	t.Run("mirror ensure failure falls back cleanly", func(t *testing.T) {
		calls, mirrorRepos, _ := setup(t, nil, errors.New("transient error"), nil)
		if calls != 1 || len(mirrorRepos) != 0 {
			t.Fatalf("expected clean fallback on ensure error: calls=%d repos=%v", calls, mirrorRepos)
		}
	})

	t.Run("older node without repo.mirror.ensure falls back cleanly", func(t *testing.T) {
		calls, mirrorRepos, _ := setup(t, nil, errors.New("unknown method repo.mirror.ensure"), nil)
		if calls != 1 || len(mirrorRepos) != 0 {
			t.Fatalf("expected clean fallback on older node: calls=%d repos=%v", calls, mirrorRepos)
		}
	})

	t.Run("mirror store failure falls back cleanly", func(t *testing.T) {
		calls, mirrorRepos, config := setup(t, nil, nil, errors.New("mirror store unavailable"))
		if calls != 0 || len(mirrorRepos) != 0 || config != nil {
			t.Fatalf("expected direct prepare when enrollment fails: calls=%d repos=%v config=%+v", calls, mirrorRepos, config)
		}
	})
}

func (s *Service) prepareEnabledMirrorsForWorkspace(ctx context.Context, record *taskworkspace.Record) []string {
	var ready []string
	_, _ = s.repoMirrors().PrepareWorkspace(ctx, record.Request(), false, func(_ context.Context, req taskworkspace.Request) (taskworkspace.Record, error) {
		ready = req.MirrorRepos
		return taskworkspace.Record{}, nil
	})
	return ready
}

func TestPrepareWorkspaceDoesNotEnrollLocalOrLinkOnlyRepositories(t *testing.T) {
	st := newMemRepoMirrorStore()
	hub := &repoMirrorTestHub{
		fakeHub: newFakeHub(),
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (any, error) {
			t.Fatalf("unexpected mirror RPC %s", method)
			return nil, nil
		},
	}
	s := New(Options{Hub: hub, Store: func() Store { return st }})
	r := &taskworkspace.Record{Plan: workspacenaming.Plan{Source: workspacenaming.Source{
		MachineID: "dev1",
		Repositories: repository.PreparationSnapshot{Repositories: []repository.PreparationRepository{
			{RepoID: "local", Local: &repositorywire.LocalCheckout{}},
			{RepoID: "linked_example"},
			{RepoID: "invalid/id", SourceSnapshot: repository.SourceSnapshot{CatalogRevision: 1}},
		}},
	}}}
	if ready := s.prepareEnabledMirrorsForWorkspace(t.Context(), r); len(ready) != 0 {
		t.Fatalf("unexpected mirror hints: %v", ready)
	}
	if mirrors, err := st.ListRepoMirrors(t.Context(), "dev1", ""); err != nil || len(mirrors) != 0 {
		t.Fatalf("unexpected saved mirrors: %+v, %v", mirrors, err)
	}
}

func TestTaskPlanContainerUsesOnDemandRepoMirror(t *testing.T) {
	h := newWorkspaceTestHarness(t, newMemRepoMirrorStore())
	h.f.nodes[repository.MethodRepoMirrorEnsure] = func(string, json.RawMessage) (any, error) {
		return repository.MirrorInfo{RepoID: "repo_web", Exists: true, Fetched: true}, nil
	}

	ctx := t.Context()
	args := `{"tasks":[{"title":"Prepare workspace","prompt":"Update the example repository","role":"worker","machine":"box","permission":"bypassPermissions","done_when":["Tests pass"],"workspace":{"container":{"selected_repo_ids":["repo_web"]}}}]}`
	if _, err := h.s.toolTaskPlan(ctx, "mirror-chat", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	p := readonlyFeedPlan(t, h.s, "mirror-chat")
	if _, err := h.s.startPlan(ctx, p.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "workspace agent link", func() bool {
		todo, ok := h.s.todoNow(p.Tasks[0].ReservedTodoID)
		return ok && len(todo.Agents) == 1
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.lastPrepare.MirrorRepos, []string{"repo_web"}) {
		t.Fatalf("workspace did not use the enrolled mirror: %v", h.lastPrepare.MirrorRepos)
	}
}

func TestTaskPlanColdMirrorTimeoutFallsBackAndLaunches(t *testing.T) {
	testTaskColdMirrorTimeoutFallsBackAndLaunches(t, 2, func(t *testing.T, h *containerTestHarness) string {
		ctx := t.Context()
		args := `{"tasks":[{"title":"Prepare workspace","prompt":"Update the example repositories","role":"worker","machine":"box","permission":"bypassPermissions","done_when":["Tests pass"],"workspace":{"container":{"selected_repo_ids":["repo_web","repo_api"]}}}]}`
		if _, err := h.s.toolTaskPlan(ctx, "mirror-chat", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
		p := readonlyFeedPlan(t, h.s, "mirror-chat")
		if _, err := h.s.startPlan(ctx, p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		return p.Tasks[0].ReservedTodoID
	})
}

func TestSavedBackendTaskColdMirrorTimeoutFallsBackAndLaunches(t *testing.T) {
	testTaskColdMirrorTimeoutFallsBackAndLaunches(t, 1, func(t *testing.T, h *containerTestHarness) string {
		ctx := t.Context()
		const planID, operationID, conversation = "plan_backend", "op_saved_backend", "mirror-chat"
		repos := []string{"repo_web"}
		todo, err := h.s.createTaskTodoWithRepositories(ctx, "todo_backend", "Prepare workspace", "Update the example repository", conversation, planID, "", "", repos)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.s.ensureBackendWorkspacePlan(ctx, todo.ID, namingRequest{
			OperationID: operationID, MachineID: "box", Layout: repository.LayoutRoot, SelectedRepoIDs: repos,
		}); err != nil {
			t.Fatal(err)
		}
		// The saved operation can be admitted even if the task plan has no workspace preview.
		task := PlanTask{TodoID: todo.ID, Machine: "box", Title: todo.Title, Prompt: todo.Notes, Role: "worker",
			Workspace: &TaskWorkspace{Mode: workspaceBackend, Backend: &BackendWorkspaceSelection{OperationID: operationID}}}
		now := time.Now().UTC()
		plan := &TaskPlan{ID: planID, Conversation: conversation, Tasks: []PlanTask{task}, State: planStarted, CreatedAt: now, UpdatedAt: now}
		if err := h.s.savePlan(ctx, plan); err != nil {
			t.Fatal(err)
		}
		if err := h.s.failTodo(ctx, todo.ID, "Previous start was interrupted."); err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.retryTask(ctx, todo.ID); err != nil {
			t.Fatal(err)
		}
		return todo.ID
	})
}

func testTaskColdMirrorTimeoutFallsBackAndLaunches(t *testing.T, repositories int, start func(*testing.T, *containerTestHarness) string) {
	t.Helper()
	// Keep the harness's local model listener outside the virtual clock.
	h := newWorkspaceTestHarness(t, newMemRepoMirrorStore())
	// Disable the Agent's background tab naming so it cannot open a real network connection in the bubble.
	h.f.mu.Lock()
	h.f.hello.Models.AI = ai.Config{}
	h.f.mu.Unlock()
	synctest.Test(t, func(t *testing.T) {
		prepareTimeout := taskworkspace.RPCTimeout + time.Duration(repositories)*(taskworkspace.GitTimeout+taskworkspace.ColdFetchTimeout)
		timeouts := map[string]time.Duration{
			taskworkspace.MethodPrefix + "prepare": prepareTimeout,
			taskworkspace.MethodPrefix + "acquire": taskworkspace.RPCTimeout,
			devicewire.MethodStartBackendSession:   taskStartTimeout,
		}
		var mirrorWaits []time.Duration
		launched := make(chan struct{}, 1)
		setHub(h.s, &firstToolsTimingHub{Hub: h.f, beforeCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method == repository.MethodRepoMirrorEnsure {
				started := time.Now()
				<-ctx.Done()
				mirrorWaits = append(mirrorWaits, time.Since(started))
				return nil, ctx.Err()
			}
			if timeout, ok := timeouts[call.Method]; ok {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != timeout {
					t.Errorf("%s deadline leaves %v, want %v", call.Method, time.Until(deadline), timeout)
				}
				// Use almost all of each RPC budget after the mirrors have timed out.
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(timeout - time.Second):
				}
			}
			out, err := h.f.DeviceCall(ctx, call)
			if call.Method == devicewire.MethodStartBackendSession && err == nil {
				launched <- struct{}{}
			}
			return out, err
		}})

		todoID := start(t, h)
		launchWait := time.Duration(repositories)*repositorywire.MirrorEnsureTimeout + prepareTimeout + taskworkspace.RPCTimeout + taskStartTimeout + time.Minute
		select {
		case <-launched:
		case <-time.After(launchWait):
			t.Errorf("agent did not launch after a direct workspace prepare")
		}
		synctest.Wait()
		if want := slices.Repeat([]time.Duration{repositorywire.MirrorEnsureTimeout}, repositories); !slices.Equal(mirrorWaits, want) {
			t.Errorf("mirror attempts waited %v, want %v", mirrorWaits, want)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.prepareCalls != 1 || len(h.lastPrepare.MirrorRepos) != 0 {
			t.Errorf("workspace prepare calls = %d, supplied mirrors = %v, want one direct prepare", h.prepareCalls, h.lastPrepare.MirrorRepos)
		}
		if todo, ok := h.s.todoNow(todoID); !ok || len(todo.Agents) != 1 {
			t.Errorf("expected one agent linked to the task, found %d (%s)", len(todo.Agents), todo.StartError)
		}
	})
}

func TestPrepareWorkspaceMirrorsStopsOnCallerCancellation(t *testing.T) {
	st := newMemRepoMirrorStore()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	hub := &repoMirrorTestHub{fakeHub: newFakeHub(), onCall: func(context.Context, string, string, json.RawMessage) (any, error) {
		calls++
		cancel()
		return nil, context.Canceled
	}}
	s := New(Options{Hub: hub, Store: func() Store { return st }})
	r := &taskworkspace.Record{}
	r.Plan.Source.MachineID = "dev1"
	for _, repoID := range []string{"repo_web", "repo_api"} {
		url := "https://github.com/example/" + repoID
		seedMirrorRepo(t, st, repoID, url)
		id, _ := repository.Parse(url, "")
		r.Plan.Source.Repositories.Repositories = append(r.Plan.Source.Repositories.Repositories, repository.PreparationRepository{
			RepoID:         repoID,
			SourceSnapshot: repository.SourceSnapshot{Identity: id, CloneURL: url, CatalogRevision: 1},
		})
	}
	if ready := s.prepareEnabledMirrorsForWorkspace(ctx, r); len(ready) != 0 || calls != 1 {
		t.Fatalf("after cancellation: ready = %v, RPCs = %d, want no mirror and one RPC", ready, calls)
	}
	if rec, err := st.RepoMirror(t.Context(), "dev1", "repo_api"); err != nil || rec != nil {
		t.Fatalf("enrolled the second repository after cancellation: %+v (%v)", rec, err)
	}
}

func TestTaskPlanContainerUsesOnDemandRepoMirrors(t *testing.T) {
	t.Run("inline refresh", func(t *testing.T) {
		testTaskPlanContainerMirrorPrepare(t, true)
	})
	t.Run("legacy pre-ensure", func(t *testing.T) {
		testTaskPlanContainerMirrorPrepare(t, false)
	})
}

func testTaskPlanContainerMirrorPrepare(t *testing.T, inline bool) {
	t.Helper()
	store := repositorystore.New(taskRecoveryDatabase(t))
	if err := store.PutSetting(t.Context(), "assistant.repo_mirror_defaults", repositorywire.RepoMirrorDefaultPolicy{Mode: repositorywire.RepoMirrorAutoSync, SyncIntervalMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	h := newWorkspaceTestHarness(t, store)
	h.f.nodes[taskworkspace.MethodPrefix+"capabilities"] = func(string, json.RawMessage) (any, error) {
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, MirrorCacheOnly: inline}, nil
	}
	prepareMethod := taskworkspace.MethodPrefix + "prepare"
	prepare := h.f.nodes[prepareMethod]
	syncedAt := time.Now().UTC().Truncate(time.Microsecond)
	webMirror := repositorywire.MirrorInfo{
		RepoID: "repo_web", Exists: true, Fetched: true, HeadCommit: strings.Repeat("a", 40),
		DefaultRef: "refs/heads/main", LastSyncedAt: syncedAt,
	}
	h.f.nodes[repositorywire.MethodRepoMirrorEnsure] = func(_ string, raw json.RawMessage) (any, error) {
		var req repositorywire.MirrorEnsureRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.RepoID == webMirror.RepoID {
			return webMirror, nil
		}
		return nil, context.DeadlineExceeded
	}
	h.f.nodes[prepareMethod] = func(machine string, raw json.RawMessage) (any, error) {
		out, err := prepare(machine, raw)
		if err != nil || !inline {
			return out, err
		}
		result := out.(taskworkspace.Record)
		result.MirrorSyncResults = []repositorywire.MirrorInfo{
			webMirror,
			{RepoID: "repo_api", Error: "mirror sync failed before direct fallback"},
		}
		return result, nil
	}
	setHub(h.s, workspaceCallDeadlineHub{Hub: h.f, observe: func(ctx context.Context, call DeviceCall) {
		if inline && call.Method == repositorywire.MethodRepoMirrorEnsure {
			t.Error("workspace dispatch sent a standalone mirror ensure")
		}
		if call.Method == prepareMethod {
			deadline, ok := ctx.Deadline()
			want := taskworkspace.PrepareTimeout(2)
			if inline {
				want += 2 * repositorywire.MirrorEnsureTimeout
			}
			if !ok || time.Until(deadline) > want || time.Until(deadline) < want-time.Second {
				t.Errorf("prepare deadline leaves %v, want %v for refresh plus fallback", time.Until(deadline), want)
			}
		}
	}})

	ctx := t.Context()
	args := `{"tasks":[{"title":"Prepare workspace","prompt":"Update the repositories","role":"worker","machine":"box","permission":"bypassPermissions","done_when":["Tests pass"],"workspace":{"container":{"selected_repo_ids":["repo_web","repo_api"]}}}]}`
	if _, err := h.s.toolTaskPlan(ctx, "mirror-chat", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	plan := readonlyFeedPlan(t, h.s, "mirror-chat")
	if _, err := h.s.startPlan(ctx, plan.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "workspace agent link", func() bool {
		todo, ok := h.s.todoNow(plan.Tasks[0].ReservedTodoID)
		return ok && len(todo.Agents) == 1
	})
	h.mu.Lock()
	hints, count, sentInline := slices.Clone(h.lastPrepare.MirrorRepos), h.prepareCalls, h.lastPrepare.InlineMirrorRefresh
	h.mu.Unlock()
	slices.Sort(hints)
	wantHints := []string{"repo_web"}
	if inline {
		wantHints = []string{"repo_api", "repo_web"}
	}
	if count != 1 || sentInline != inline || !slices.Equal(hints, wantHints) {
		t.Fatalf("prepare calls = %d, inline = %v, mirror hints = %v", count, sentInline, hints)
	}
	web, err := store.RepoMirror(ctx, "box", "repo_web")
	if err != nil || web == nil || !web.AutoSync || !web.NextSyncAt.After(syncedAt) ||
		!web.LastSyncedAt.Equal(syncedAt) || web.LastHeadCommit != strings.Repeat("a", 40) {
		t.Fatalf("mirror refresh result = %+v, %v", web, err)
	}
	api, err := store.RepoMirror(ctx, "box", "repo_api")
	if err != nil || api == nil || api.LastError == "" || !api.LastSyncedAt.IsZero() {
		t.Fatalf("mirror fallback result = %+v, %v", api, err)
	}
}
