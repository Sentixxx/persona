package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// profileTaskStore adds only the plan operations needed by task dispatch to the existing settings fake.
type profileTaskStore struct {
	*memStore
	planMu sync.Mutex
	plans  map[string]db.TaskPlanRow
}

func (st *profileTaskStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}

func (st *profileTaskStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}

func (st *profileTaskStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = to, slices.Clone(tasks), at
	st.plans[id] = p
	return true, nil
}

func (*profileTaskStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func profileMCPCall(t *testing.T, s *Service, session, name string, args any, assistant, guest bool) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"session_id": session, "name": name, "args": args, "assistant": assistant, "guest": guest})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := s.NodeRequest(context.Background(), "server", "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("%s: handled=%v err=%v", name, handled, err)
	}
	return out.(proto.ToolResult)
}

func requireProfileMCP(t *testing.T, s *Service, name string, args any, out any) {
	t.Helper()
	res := profileMCPCall(t, s, "main", name, args, true, false)
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("%s: %+v", name, res)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(res.Content[0].Text), out); err != nil {
			t.Fatalf("%s: %v: %s", name, err, res.Content[0].Text)
		}
	}
}

func profileToolsDevices(s *Service) *fleetDevs {
	d := newFleetDevs()
	d.add("server", "Server")
	d.setSessions("server", []proto.Session{{SessionID: "main", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "ordinary", Cwd: "/code/app", PaneID: "pane-1"}})
	s.devs = d
	return d
}

func newProfileTaskService(t *testing.T) (*Service, *fakeHub, *profileTaskStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.ownModels = true
	f.settings = &Settings{MachineID: "server", Timezone: "UTC"}
	st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	s := newServiceOn(t, f, st)
	d := profileToolsDevices(s)
	d.add("box", "Box")
	ps := modelProfiles{Revision: 1, Profiles: []ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: map[string]ModelTier{"standard": {Launcher: "claude", Model: "test-economy", Effort: "low"}}},
		{ID: "performance", Name: "Performance", Tiers: map[string]ModelTier{"standard": {Launcher: "codex", Model: "test-performance", Effort: "high"}}},
		{ID: "empty", Name: "Empty"},
	}}
	if err := st.PutSetting(context.Background(), modelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "economy"}, nil)
	return s, f, st
}

func dispatchProfilePlan(t *testing.T, s *Service, st *profileTaskStore, task PlanTask) *TaskPlan {
	t.Helper()
	res := profileMCPCall(t, s, "main", "task_plan", map[string]any{"tasks": []PlanTask{task}}, true, false)
	if res.IsError {
		t.Fatalf("task_plan: %+v", res)
	}
	st.planMu.Lock()
	var id string
	for key := range st.plans {
		id = key
	}
	n := len(st.plans)
	st.planMu.Unlock()
	if n != 1 {
		t.Fatalf("task_plan stored %d plans", n)
	}
	p, err := s.loadPlan(context.Background(), id)
	if err != nil || p.State != planOpen || len(p.Tasks) != 1 {
		t.Fatalf("task_plan: %+v err=%v", p, err)
	}
	return p
}

func profilePlanTask() PlanTask {
	return PlanTask{Title: "Fix the login crash", Prompt: "Fix the login crash and verify the change", Role: "worker", Machine: "box", Cwd: "/code/app", Tier: "standard", Permission: "bypassPermissions"}
}

func profileNodeStarts(f *fakeHub) []DeviceCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []DeviceCall
	for _, call := range f.calls {
		if call.Method == DeviceSessionStart {
			calls = append(calls, call)
		}
	}
	return calls
}

func TestTaskPlanDispatchUsesCurrentProfileAndOverrides(t *testing.T) {
	tests := []struct {
		name, launcher, model, effort string
		override                      PlanTask
	}{
		{name: "tier", launcher: "codex", model: "test-performance", effort: "high"},
		{name: "launcher", override: PlanTask{Launcher: "other"}, launcher: "other"},
		{name: "same launcher", override: PlanTask{Launcher: "codex"}, launcher: "codex", model: "test-performance", effort: "high"},
		{name: "model", override: PlanTask{Model: "test-custom"}, launcher: "codex", model: "test-custom"},
		{name: "effort", override: PlanTask{Effort: "low"}, launcher: "codex", model: "test-performance", effort: "low"},
		{name: "all fields", override: PlanTask{Launcher: "other", Model: "test-custom", Effort: "medium"}, launcher: "other", model: "test-custom", effort: "medium"},
	}
	for _, when := range []string{"plan", "start"} {
		for _, tt := range tests {
			t.Run(when+"/"+tt.name, func(t *testing.T) {
				s, f, st := newProfileTaskService(t)
				task := profilePlanTask()
				if when == "plan" {
					task.Launcher, task.Model, task.Effort = tt.override.Launcher, tt.override.Model, tt.override.Effort
				}
				p := dispatchProfilePlan(t, s, st, task)
				if got := p.Tasks[0]; got.Tier != task.Tier || got.Launcher != task.Launcher || got.Model != task.Model || got.Effort != task.Effort {
					t.Fatalf("plan pinned tier fields before dispatch: %+v", got)
				}
				if calls := profileNodeStarts(f); len(calls) != 0 {
					t.Fatalf("pending plan started %d agents", len(calls))
				}
				requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "performance"}, nil)
				body := ""
				if when == "start" {
					raw, err := json.Marshal(map[string]any{"tasks": []PlanTask{tt.override}})
					if err != nil {
						t.Fatal(err)
					}
					body = string(raw)
				}
				if w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", body); w.Code != http.StatusOK {
					t.Fatalf("start: %d %s", w.Code, w.Body)
				}
				waitFor(t, "the task dispatch", func() bool {
					todo := onlyTodo(s)
					return len(todo.Agents) != 0 || todo.StartError != ""
				})
				if todo := onlyTodo(s); len(todo.Agents) != 1 || todo.StartError != "" {
					t.Fatalf("task failed: %+v", todo)
				}
				calls := profileNodeStarts(f)
				if len(calls) != 1 || calls[0].Device != "box" {
					t.Fatalf("session.start calls: %+v", calls)
				}
				var params map[string]any
				if err := json.Unmarshal(calls[0].Params, &params); err != nil {
					t.Fatal(err)
				}
				for key, want := range map[string]string{"launcher": tt.launcher, "model": tt.model, "effort": tt.effort} {
					if got, _ := params[key].(string); got != want {
						t.Errorf("session.start %s=%q want %q", key, got, want)
					}
				}
				if _, ok := params["tier"]; ok {
					t.Fatal("tier leaked to session.start")
				}
			})
		}
	}
}

func TestTaskPlanDispatchRejectsUnknownTier(t *testing.T) {
	for _, when := range []string{"plan", "profile switch", "start edit"} {
		t.Run(when, func(t *testing.T) {
			s, f, st := newProfileTaskService(t)
			task := profilePlanTask()
			if when == "plan" {
				before, puts := profileStoreSnapshot(st.memStore)
				task.Tier, task.Readonly = "missing", true
				res := profileMCPCall(t, s, "main", "task_plan", map[string]any{"tasks": []PlanTask{task}}, true, false)
				if !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, "missing") {
					t.Fatalf("unknown tier: %+v", res)
				}
				requireProfileStoreUnchanged(t, st.memStore, before, puts)
				st.planMu.Lock()
				n := len(st.plans)
				st.planMu.Unlock()
				if n != 0 || onlyTodo(s).ID != "" {
					t.Fatal("unknown tier created a plan or todo")
				}
			} else {
				p := dispatchProfilePlan(t, s, st, task)
				body := ""
				missing := "standard"
				if when == "profile switch" {
					requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "empty"}, nil)
				} else {
					body = `{"tasks":[{"tier":"missing"}]}`
					missing = "missing"
				}
				if w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", body); w.Code != http.StatusOK {
					t.Fatalf("start: %d %s", w.Code, w.Body)
				}
				waitFor(t, "the failed plan", func() bool {
					current, err := s.loadPlan(context.Background(), p.ID)
					return err == nil && current.Tasks[0].Error != ""
				})
				current, err := s.loadPlan(context.Background(), p.ID)
				if err != nil || !strings.Contains(current.Tasks[0].Error, "no tier "+missing) {
					t.Fatalf("unknown tier plan error: %+v err=%v", current, err)
				}
				if todo := onlyTodo(s); todo.DoneAt == nil || !strings.Contains(todo.StartError, "no tier "+missing) || len(todo.Agents) != 0 {
					t.Fatalf("unknown tier not recorded as a failed task: %+v", todo)
				}
			}
			if calls := profileNodeStarts(f); len(calls) != 0 {
				t.Fatalf("unknown tier sent %d session.start calls", len(calls))
			}
		})
	}
}

func TestModelProfileMCPDispatch(t *testing.T) {
	s, _, st := modelService(t)
	profileToolsDevices(s)
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "test-original"}})
	storeProfiles(t, st, ModelProfile{ID: "economy", Name: "Economy", Launchers: map[string]LauncherModels{"gw": {Model: profileValue("test-economy")}},
		Tiers: map[string]ModelTier{"standard": {Launcher: "gw", Model: "test-economy", Effort: "low"}}})
	var v ModelProfilesView
	before, puts := profileStoreSnapshot(st.memStore)
	requireProfileMCP(t, s, "model_profiles_list", map[string]any{}, &v)
	if v.Active != "" || len(v.Profiles) != 1 || v.Profiles[0].ID != "economy" || !slices.Contains(v.Profiles[0].Changes, "gw.model") {
		t.Fatalf("list: %+v", v)
	}
	var p ModelProfileView
	requireProfileMCP(t, s, "model_profile_get", map[string]any{"id": "economy"}, &p)
	// The seeded strength name reads back under its kind-of-work name, the old one kept as an alias (#14700).
	if p.ID != "economy" || p.Active || p.Tiers["dev"].Model != "test-economy" || !slices.Equal(p.Tiers["dev"].Aliases, []string{"standard"}) {
		t.Fatalf("get: %+v", p)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	for _, name := range []string{"model_profile_get", "model_profile_switch"} {
		res := profileMCPCall(t, s, "main", name, map[string]any{"id": "missing"}, true, false)
		if !res.IsError {
			t.Fatalf("%s accepted a missing profile: %+v", name, res)
		}
	}
	if res := profileMCPCall(t, s, "main", "model_profile_switch", map[string]any{}, true, false); !res.IsError {
		t.Fatal("switch accepted an empty id")
	}
	if res := profileMCPCall(t, s, "main", "model_profile_rollback", map[string]any{}, true, false); !res.IsError {
		t.Fatal("rollback without a previous image succeeded")
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "economy"}, &v)
	if v.Active != "economy" || v.By == nil || *v.By != (ProfileActor{Kind: "assistant"}) || v.Rollback == nil || len(v.Events) != 1 || v.Events[0].Action != "switch" {
		t.Fatalf("switch: %+v", v)
	}
	if got := s.storedLaunchers(context.Background())[0].Model; got != "test-economy" {
		t.Fatalf("switch launcher model=%q", got)
	}
	requireProfileMCP(t, s, "model_profile_get", map[string]any{"id": "economy"}, &p)
	if !p.Active || len(p.Changes) != 0 {
		t.Fatalf("get after switch: %+v", p)
	}
	// Decode into a fresh view so omitted JSON fields cannot retain the previous result.
	v = ModelProfilesView{}
	requireProfileMCP(t, s, "model_profile_rollback", map[string]any{}, &v)
	if v.Active != "" || v.Rollback == nil || v.Rollback.To != "economy" || len(v.Events) != 2 || v.Events[0].Action != "rollback" || v.Events[0].By != (ProfileActor{Kind: "assistant"}) {
		t.Fatalf("rollback: %+v", v)
	}
	if got := s.storedLaunchers(context.Background())[0].Model; got != "test-original" {
		t.Fatalf("rollback launcher model=%q", got)
	}
	v = ModelProfilesView{}
	requireProfileMCP(t, s, "model_profile_rollback", map[string]any{}, &v)
	if v.Active != "economy" || len(v.Events) != 3 || v.Events[0].Action != "rollback" || s.storedLaunchers(context.Background())[0].Model != "test-economy" {
		t.Fatalf("redo: %+v", v)
	}
}

func TestModelProfileMCPSharedRestrictions(t *testing.T) {
	s, _, st := modelService(t)
	profileToolsDevices(s)
	storeProfiles(t, st, ModelProfile{ID: "economy", Name: "Economy"})
	requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "economy"}, nil)
	if err := s.guestSet(context.Background(), "server", "guest", []string{"connector_reply"}); err != nil {
		t.Fatal(err)
	}
	before, puts := profileStoreSnapshot(st.memStore)
	tools := []string{"model_profiles_list", "model_profile_get", "model_profile_switch", "model_profile_rollback",
		"model_profile_capture", "model_profile_deactivate", "model_profile_clear"}
	for _, tt := range []struct {
		name, session    string
		assistant, guest bool
	}{
		{"ordinary agent", "ordinary", false, false},
		{"forged assistant", "ordinary", true, false},
		{"guest", "guest", true, true},
		{"guest omits hint", "guest", true, false},
		{"unknown guest", "unknown", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"session_id": tt.session, "assistant": tt.assistant, "guest": tt.guest})
			out, handled, err := s.NodeRequest(context.Background(), "server", "mcp.tools", raw)
			if err != nil || !handled {
				t.Fatalf("mcp.tools: handled=%v err=%v", handled, err)
			}
			for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
				if slices.Contains(tools, tool.Name) {
					t.Fatalf("restricted caller discovered %s", tool.Name)
				}
			}
			for _, name := range tools {
				res := profileMCPCall(t, s, tt.session, name, map[string]any{"id": "economy"}, tt.assistant, tt.guest)
				if !res.IsError {
					t.Fatalf("restricted caller ran %s: %+v", name, res)
				}
			}
			requireProfileStoreUnchanged(t, st.memStore, before, puts)
		})
	}
	// The shared filter still exposes the tools to the configured assistant.
	names := privacyTools(t, s, "server", "main", true)
	for _, name := range tools {
		if !slices.Contains(names, name) {
			t.Fatalf("assistant cannot discover %s", name)
		}
	}
}

func TestStartTierOverrideAndUnknown(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	ps := modelProfiles{Revision: 1, Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: map[string]ModelTier{"standard": {Launcher: "codex", Model: "test-standard", Effort: "high"}}}}}
	if err := st.PutSetting(ctx, modelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, modelProfileStateKey, modelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                    string
		params                  map[string]any
		launcher, model, effort string
	}{
		{"default", map[string]any{"tier": "standard"}, "codex", "test-standard", "high"},
		{"other launcher", map[string]any{"tier": "standard", "launcher": "other"}, "other", "", ""},
		{"other model", map[string]any{"tier": "standard", "model": "test-custom"}, "codex", "test-custom", ""},
		{"explicit effort", map[string]any{"tier": "standard", "effort": "low"}, "codex", "test-standard", "low"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := s.applyStartTier(ctx, tt.params); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"launcher": tt.launcher, "model": tt.model, "effort": tt.effort} {
				got, _ := tt.params[key].(string)
				if got != want {
					t.Fatalf("%s=%q want %q", key, got, want)
				}
			}
			if _, ok := tt.params["tier"]; ok {
				t.Fatal("tier leaked to node")
			}
		})
	}
	if err := s.applyStartTier(ctx, map[string]any{"tier": "missing"}); err == nil {
		t.Fatal("unknown tier accepted")
	}
}

// A tier's concrete model is explicit for the start, so a managed gateway node does not swap a Claude ID the tier
// names for its non-Claude dispatch fallback (deepseek-chat).
func TestStartTierModelIsExplicit(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	ps := modelProfiles{Revision: 1, Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: map[string]ModelTier{
		"dev":    {Launcher: "claude", Model: "claude-opus-5-5"},
		"plain":  {Launcher: "claude"},
		"native": {Launcher: "codex", Model: "test-standard"},
	}}}}
	if err := st.PutSetting(ctx, modelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, modelProfileStateKey, modelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		params   map[string]any
		explicit string
	}{
		{"tier model", map[string]any{"tier": "dev"}, "claude-opus-5-5"},
		{"other tier model", map[string]any{"tier": "native"}, "test-standard"},
		{"tier without model", map[string]any{"tier": "plain"}, ""},
		{"caller model kept", map[string]any{"tier": "dev", "model": "claude-haiku-5-5", "explicit_model": "claude-haiku-5-5"}, "claude-haiku-5-5"},
		{"other launcher", map[string]any{"tier": "dev", "launcher": "other"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := s.applyStartTier(ctx, tt.params); err != nil {
				t.Fatal(err)
			}
			got, _ := tt.params["explicit_model"].(string)
			if got != tt.explicit {
				t.Fatalf("explicit_model=%q want %q (params %v)", got, tt.explicit, tt.params)
			}
			if model, _ := tt.params["model"].(string); tt.explicit != "" && model != tt.explicit {
				t.Fatalf("model=%q, explicit_model=%q: node would drop the tier's Claude ID", model, tt.explicit)
			}
		})
	}
}

func TestProfileSnapshotResolvesDisplayOnly(t *testing.T) {
	service, _, store := modelService(t)
	ctx := context.Background()
	putLaunchers(t, service, storedLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "fast", Kind: "api", API: "responses", Model: "gpt-6.2-sol", Effort: "high",
	}})
	tier := ModelTier{Launcher: "fast", Candidates: []TierCandidate{
		{Launcher: "fast"}, {Launcher: "fast", Model: "gpt-5", Effort: "low"},
	}}
	profile := ModelProfile{ID: "daily", Name: "Daily", Tiers: map[string]ModelTier{"core": tier}}
	if err := store.PutSetting(ctx, modelProfilesKey, modelProfiles{Revision: 1, Profiles: []ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, modelProfileStateKey, modelProfileState{Active: profile.ID}); err != nil {
		t.Fatal(err)
	}
	snapshot := service.modelProfileContext(ctx)
	if snapshot == nil || len(snapshot.Tiers) != 1 || snapshot.Tiers[0].Model != "gpt-6.2-sol" ||
		snapshot.Tiers[0].Effort != "high" || snapshot.Tiers[0].More != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	resolved := profilesOf(t, service).Profiles[0].TiersResolved["core"]
	if len(resolved.Candidates) != 2 || resolved.Candidates[0].Model != "gpt-6.2-sol" ||
		resolved.Candidates[1].Model != "gpt-5" || resolved.Candidates[1].Effort != "low" {
		t.Fatalf("resolved candidates = %+v", resolved.Candidates)
	}
	active, _, err := service.activeModelProfile(ctx)
	if err != nil || active == nil {
		t.Fatalf("read active profile: %v", err)
	}
	raw := active.Tiers["core"]
	if raw.Model != "" || raw.Effort != "" || len(raw.Candidates) != 2 ||
		raw.Candidates[0].Model != "" || raw.Candidates[0].Effort != "" || raw.Candidates[1].Model != "gpt-5" {
		t.Fatalf("display resolution modified the dispatch binding: %+v", raw)
	}
}

func TestProfileSnapshotFreshOutsideCache(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	ps := modelProfiles{Revision: 1, Profiles: []ModelProfile{{ID: "economy", Name: "Economy"}, {ID: "performance", Name: "Performance"}}}
	if err := st.PutSetting(ctx, modelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	s.live.snap = &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}
	s.live.at = time.Now()
	for _, id := range []string{"economy", "performance", ""} {
		if err := st.PutSetting(ctx, modelProfileStateKey, modelProfileState{Active: id}); err != nil {
			t.Fatal(err)
		}
		got := s.contextSnapshot(ctx, "", false, nil)
		if !strings.Contains(got, "- 模型档位：") {
			t.Fatal("profile line missing")
		}
		if id != "" && !strings.Contains(got, "("+id+")") {
			t.Fatalf("cached profile: %s", got)
		}
		if id == "" && strings.Contains(got, "(performance)") {
			t.Fatal("rollback retained stale profile")
		}
	}
}

type profileQuotaFleet struct {
	*fleetDevs
	usageReads, capacityReads, nodeCalls atomic.Int32
}

func (d *profileQuotaFleet) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	d.usageReads.Add(1)
	return d.fleetDevs.UsageAccounts(ctx)
}

func (d *profileQuotaFleet) CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot {
	d.capacityReads.Add(1)
	return d.fleetDevs.CapacitySnapshot(ctx)
}

func (d *profileQuotaFleet) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.nodeCalls.Add(1)
	return d.fleetDevs.CallNode(ctx, id, method, params)
}

func profileQuotaToolText(t *testing.T, s *Service, name string, args any) string {
	t.Helper()
	res := profileMCPCall(t, s, "main", name, args, true, false)
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("%s: %+v", name, res)
	}
	return res.Content[0].Text
}

func requireProfileQuotaWarnings(t *testing.T, got, want string) {
	t.Helper()
	var profile struct {
		Warnings json.RawMessage `json:"quota_warnings"`
	}
	if err := json.Unmarshal([]byte(got), &profile); err != nil {
		t.Fatalf("decode profile: %v", err)
	}
	if string(profile.Warnings) != want {
		t.Errorf("quota_warnings = %s, want %s", profile.Warnings, want)
	}
}

func TestModelProfileQuotaWarningsStaySilent(t *testing.T) {
	now := time.Now()
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	for _, tc := range []struct {
		name      string
		used      float64
		reset     *time.Time
		stale     bool
		staleAt   *time.Time
		cacheMiss bool
	}{
		{name: "healthy", used: 5, reset: &future},
		{name: "unknown", used: 100},
		{name: "expired window", used: 100, reset: &past},
		{name: "stale sample", used: 100, reset: &future, stale: true},
		{name: "expired sample", used: 100, reset: &future, staleAt: &past},
		{name: "cold or expired cache", cacheMiss: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, st := modelService(t)
			d := &profileQuotaFleet{fleetDevs: profileToolsDevices(s)}
			s.devs = d
			putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "coding", Agent: "codex"}})
			storeProfiles(t, st, ModelProfile{ID: "daily", Name: "Daily", Tiers: map[string]ModelTier{
				"coding": {Launcher: "coding", Model: "test-model"},
			}})
			d.capacity = proto.CapacitySnapshot{Providers: []proto.ProviderCapacity{{Provider: "codex", Accounts: 1}}}
			// The devices cache returns no rows for either a cold or an expired cache.
			if !tc.cacheMiss {
				d.accounts = []proto.UsageAccount{{
					Provider: "codex", Stale: tc.stale, StaleAt: tc.staleAt, MachineIDs: []wireids.MachineID{"server"},
					Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: tc.used, ResetsAt: tc.reset}},
				}}
			}
			view := profilesOf(t, s)
			for _, tool := range []struct {
				name string
				args map[string]string
				want any
			}{
				{"model_profiles_list", map[string]string{}, view},
				{"model_profile_get", map[string]string{"id": "daily"}, view.Profiles[0]},
			} {
				want, err := json.Marshal(tool.want)
				if err != nil {
					t.Fatal(err)
				}
				before := d.usageReads.Load()
				if got := profileQuotaToolText(t, s, tool.name, tool.args); got != string(want) {
					t.Fatalf("%s changed the original JSON:\ngot  %s\nwant %s", tool.name, got, want)
				}
				if got := d.usageReads.Load() - before; got != 1 {
					t.Fatalf("%s read usage %d times, want 1", tool.name, got)
				}
			}
			if capacity, calls := d.capacityReads.Load(), d.nodeCalls.Load(); capacity != 0 || calls != 0 {
				t.Errorf("local subscription read capacity %d times and called nodes %d times, want neither", capacity, calls)
			}
		})
	}
}

func TestModelProfileQuotaWarnings(t *testing.T) {
	ctx := context.Background()
	s, _, st := modelService(t)
	d := &profileQuotaFleet{fleetDevs: profileToolsDevices(s)}
	d.add("other", "Other")
	s.devs = d
	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "agy", Agent: "agy"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "claude", Agent: "claude"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex", Agent: "codex"}},
	)
	ordered := candidatePolicyOrdered
	storeProfiles(t, st,
		ModelProfile{ID: "primary", Name: "Primary", Tiers: map[string]ModelTier{
			"interactive": {Launcher: "agy", Model: "alpha", CandidatePolicy: ordered},
			"backup":      {Launcher: "agy", Model: "beta", CandidatePolicy: ordered},
			"batch": {Candidates: []TierCandidate{
				{Launcher: "agy", Model: "beta"}, {Launcher: "claude"}, {Launcher: "agy", Model: "gamma"},
			}},
		}},
		ModelProfile{ID: "saved", Name: "Saved", Tiers: map[string]ModelTier{
			"weekly": {Launcher: "codex", Model: "test-model", CandidatePolicy: ordered},
		}},
		ModelProfile{ID: "healthy", Name: "Healthy", Tiers: map[string]ModelTier{
			"coding": {Launcher: "agy", Model: "gamma"},
		}},
	)
	if err := st.PutSetting(ctx, modelProfileStateKey, modelProfileState{Active: "primary"}); err != nil {
		t.Fatal(err)
	}
	// Exercise UTC conversion and preserve the precision of the source timestamp.
	now := time.Now().In(time.FixedZone("test", 3*60*60))
	short := now.Truncate(time.Second).Add(4*time.Hour + 123456789*time.Nanosecond)
	long := short.Add(24 * time.Hour)
	d.accounts = []proto.UsageAccount{
		{Provider: "antigravity", MachineIDs: []wireids.MachineID{"server"}, Windows: []proto.UsageWindow{
			{Label: "5h", Model: "alpha", UsedPercent: 86, ResetsAt: &short},
			{Label: "5h", Model: "beta", UsedPercent: 68, ResetsAt: &short},
			{Label: "5h", Model: "gamma", UsedPercent: 5, ResetsAt: &short},
		}},
		{Provider: "claude", MachineIDs: []wireids.MachineID{"server"}, Windows: []proto.UsageWindow{
			{Label: "7d", UsedPercent: 100, ResetsAt: &long},
		}},
		{Provider: "codex", MachineIDs: []wireids.MachineID{"server"}, Windows: []proto.UsageWindow{
			{Label: "7d", UsedPercent: 91, ResetsAt: &long},
		}},
		{Provider: "antigravity", MachineIDs: []wireids.MachineID{"other"}, Windows: []proto.UsageWindow{
			{Label: "5h", UsedPercent: 5, ResetsAt: &short},
		}},
	}
	before, puts := profileStoreSnapshot(st.memStore)
	list := profileQuotaToolText(t, s, "model_profiles_list", struct{}{})
	var result struct {
		Profiles []json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(list), &result); err != nil || len(result.Profiles) != 3 {
		t.Fatalf("list: %s, err=%v", list, err)
	}
	if got := d.usageReads.Load(); got != 1 {
		t.Errorf("list read usage %d times, want 1", got)
	}
	wants := map[string]string{
		"primary": `{"batch":[{"launcher":"agy","model":"beta","percent":0,"recovers_at":"` + short.Add(-time.Hour).UTC().Format(time.RFC3339Nano) +
			`","basis":"pace_headroom","used_percent":68,"remaining_percent":32,"pace_deficit_pp":51},{"launcher":"claude","percent":0,"recovers_at":"` + long.UTC().Format(time.RFC3339Nano) +
			`","basis":"pace_headroom","used_percent":100,"remaining_percent":0,"pace_deficit_pp":25}],"interactive":[{"launcher":"agy","model":"alpha","percent":0,"recovers_at":"` + short.UTC().Format(time.RFC3339Nano) + `","basis":"reserve_headroom","used_percent":86,"remaining_percent":14}]}`,
		"saved": `{"weekly":[{"launcher":"codex","model":"test-model","percent":0,"recovers_at":"` + long.UTC().Format(time.RFC3339Nano) + `","basis":"reserve_headroom","used_percent":91,"remaining_percent":9}]}`,
	}
	for _, raw := range result.Profiles {
		var profile struct {
			ID       string          `json:"id"`
			Warnings json.RawMessage `json:"quota_warnings"`
		}
		if err := json.Unmarshal(raw, &profile); err != nil {
			t.Fatal(err)
		}
		if got, want := string(profile.Warnings), wants[profile.ID]; got != want {
			t.Errorf("%s warnings: got %s, want %s", profile.ID, got, want)
		}
		if got := profileQuotaToolText(t, s, "model_profile_get", map[string]string{"id": profile.ID}); got != string(raw) {
			t.Errorf("get changed the list's %s profile shape:\ngot  %s\nwant %s", profile.ID, got, raw)
		}
	}
	if got := d.usageReads.Load(); got != 4 {
		t.Errorf("list and 3 drill-downs read usage %d times, want 4", got)
	}

	got, err := s.toolModelProfile(ctx, "", "main", "model_profiles_list", json.RawMessage(`{}`))
	if err != nil || got != list {
		t.Errorf("fallback to the configured machine: %s, err=%v", got, err)
	}
	got, err = s.toolModelProfile(ctx, "other", "main", "model_profiles_list", json.RawMessage(`{}`))
	if err != nil || strings.Contains(got, `"quota_warnings"`) {
		t.Errorf("healthy caller saw the default machine's warnings: %s, err=%v", got, err)
	}
	if got := d.usageReads.Load(); got != 6 {
		t.Errorf("tool calls read usage %d times, want 6", got)
	}
	w := request(s, http.MethodGet, "/api/v1/model-profiles", "")
	if w.Code != http.StatusOK || w.Body.String() != got+"\n" || d.usageReads.Load() != 6 {
		t.Errorf("HTTP profile contract changed: %d %s, %d usage reads", w.Code, w.Body, d.usageReads.Load())
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
}

func TestModelProfileQuotaWarningsWithoutCurrentRecovery(t *testing.T) {
	s, _, st := modelService(t)
	d := &profileQuotaFleet{fleetDevs: profileToolsDevices(s)}
	s.devs = d
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "gateway", Agent: "claude", BaseURL: "https://example.com",
	}})
	storeProfiles(t, st, ModelProfile{ID: "daily", Name: "Daily", Tiers: map[string]ModelTier{
		"coding": {Launcher: "gateway"},
	}})
	d.capacity = proto.CapacitySnapshot{Providers: []proto.ProviderCapacity{{Provider: "claude", Accounts: 1}}}
	args := map[string]string{"id": "daily"}
	past := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name string
		at   *time.Time
	}{{"missing", nil}, {"past", &past}} {
		t.Run(tc.name, func(t *testing.T) {
			d.capacity.Providers[0].EarliestRecovery = tc.at
			got := profileQuotaToolText(t, s, "model_profile_get", args)
			requireProfileQuotaWarnings(t, got, `{"coding":[{"launcher":"gateway","percent":0,"basis":"capacity"}]}`)
		})
	}
	if usage, capacity, calls := d.usageReads.Load(), d.capacityReads.Load(), d.nodeCalls.Load(); usage != 2 || capacity != 2 || calls != 0 {
		t.Errorf("custom gateway: usage reads=%d, capacity reads=%d, node calls=%d, want 2, 2, 0", usage, capacity, calls)
	}
}

func TestModelProfileQuotaWarningsFromPoolInventory(t *testing.T) {
	s, _, st := modelService(t)
	d := &profileQuotaFleet{fleetDevs: profileToolsDevices(s)}
	s.devs = d
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gateway", Agent: "claude"}})
	withLauncherGroups(s, LauncherGroup{Name: "shared", Launchers: []string{"gateway"}, Cap: 2,
		QuotaPool: &GatewayQuotaPool{Source: "pool-a", Provider: "claude"}})
	storeProfiles(t, st, ModelProfile{ID: "daily", Name: "Daily", Tiers: map[string]ModelTier{
		"coding": {Launcher: "gateway"},
	}})
	// The inventory alone knows the accounts' availability; neither has usage windows.
	cool := time.Now().In(time.FixedZone("test", 3*60*60)).Truncate(time.Second).Add(time.Hour + 123456789*time.Nanosecond)
	d.gateways = proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		{Source: "pool-a", Provider: "claude", Status: "cooldown", CooldownUntil: &cool},
		{Source: "pool-a", Provider: "claude", Status: "exhausted"},
		{Source: "pool-b", Provider: "claude", Status: "active", Schedulable: true},
	}}
	got := profileQuotaToolText(t, s, "model_profile_get", map[string]string{"id": "daily"})
	requireProfileQuotaWarnings(t, got, `{"coding":[{"launcher":"gateway","percent":0,"recovers_at":"`+
		cool.UTC().Format(time.RFC3339Nano)+`","basis":"capacity"}]}`)
	if usage, capacity, calls := d.usageReads.Load(), d.capacityReads.Load(), d.nodeCalls.Load(); usage != 1 || capacity != 0 || calls != 0 {
		t.Errorf("quota pool: usage reads=%d, capacity reads=%d, node calls=%d, want 1, 0, 0", usage, capacity, calls)
	}
}

func TestModelProfileQuotaWarningsAntigravityFamilies(t *testing.T) {
	s, _, st := modelService(t)
	d := &profileQuotaFleet{fleetDevs: profileToolsDevices(s)}
	s.devs = d
	putRcLaunchers(t, s, map[string][]proto.Launcher{
		"server": {{Name: "agy", Agent: "agy"}},
	})
	storeProfiles(t, st, ModelProfile{ID: "daily", Name: "Daily", Tiers: map[string]ModelTier{
		"coding": {CandidatePolicy: candidatePolicyOrdered, Candidates: []TierCandidate{
			{Launcher: "agy", Model: "gemini-4-neon"}, {Launcher: "agy", Model: "claude-opus-5-5"}, {Launcher: "agy", Model: "gpt-6"},
		}},
	}})
	reset := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	warning := func(model string) string {
		return `{"launcher":"agy","model":"` + model + `","percent":0,"recovers_at":"` + reset.Format(time.RFC3339Nano) + `","basis":"reserve_headroom","used_percent":100,"remaining_percent":0}`
	}
	for _, tc := range []struct {
		name                  string
		geminiUsed, thirdUsed float64
		want                  string
	}{
		{"only third-party exhausted", 10, 100, warning("claude-opus-5-5") + "," + warning("gpt-6")},
		{"only Gemini exhausted", 100, 10, warning("gemini-4-neon")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.accounts = []proto.UsageAccount{{
				Provider: "antigravity", Local: true, Origin: "server/source/runtime:agy", MachineIDs: []wireids.MachineID{"server"},
				Windows: []proto.UsageWindow{
					{Label: "5h", Model: "Gemini models", UsedPercent: tc.geminiUsed, ResetsAt: &reset},
					{Label: "5h", Model: "Third-party", UsedPercent: tc.thirdUsed, ResetsAt: &reset},
				},
			}}
			got := profileQuotaToolText(t, s, "model_profile_get", map[string]string{"id": "daily"})
			requireProfileQuotaWarnings(t, got, `{"coding":[`+tc.want+`]}`)
			// An empty caller machine must still resolve the configured machine's scoped reading.
			fallback, err := s.toolModelProfile(t.Context(), "", "main", "model_profile_get", json.RawMessage(`{"id":"daily"}`))
			if err != nil || fallback != got {
				t.Errorf("fallback to the configured machine: %s, err=%v", fallback, err)
			}
		})
	}
	if calls := d.nodeCalls.Load(); calls != 0 {
		t.Errorf("family lookup called nodes %d times, want none", calls)
	}
}
