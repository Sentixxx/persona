package assistant

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func savePoolForTest(t *testing.T, s *Service, id, body string) {
	t.Helper()
	if code, raw := launcherCall(t, s, "PUT", "/api/v1/execution/pools/"+id, body); code != 200 {
		t.Fatalf("save pool %s: %d %s", id, code, raw)
	}
}

// A leader on a pool runs the launcher, model and effort of the pool's option on its computer.
func TestLeaderPoolUsesThePoolsLaunch(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "lead", `{"member_mode":"explicit","machines":["m1"],"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)

	p, pin, err := s.leaderStartParams(ctx, assistantwire.LeaderSettings{PoolID: "lead"}, "m1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Launcher != "gw-codex" || p.Model != "m1" || p.Effort != "high" || !p.RequireLauncher {
		t.Fatalf("leader launch = %q %q %q (require %v), want the pool's gw-codex m1 high", p.Launcher, p.Model, p.Effort, p.RequireLauncher)
	}
	if pin == nil || pin.Pool != "lead" || pin.Launcher != "gw-codex" || pin.Machine != "m1" {
		t.Fatalf("pin = %+v", pin)
	}
	// The pool's own computers only: a leader of the pool on another computer is refused, not started elsewhere.
	if _, _, err := s.leaderStartParams(ctx, assistantwire.LeaderSettings{PoolID: "lead"}, "m2", "", nil); err == nil {
		t.Fatal("a leader's own pool ran on a computer outside it")
	}
	// The pool picks the computer for a leader with none.
	if got := s.leaderPoolMachine(ctx, assistantwire.LeaderSettings{PoolID: "lead"}); got != "m1" {
		t.Fatalf("pool machine = %q, want m1", got)
	}
}

// The option a leader conversation was started on stays for every message, however the pool resolves later; a new
// pool for the leader resolves again.
func TestLeaderPoolOptionIsPinnedAcrossMessages(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "lead", `{"launcher":"gw-codex","spec":{"model":"m1"}}`)
	savePoolForTest(t, s, "other", `{"launcher":"gw-claude","spec":{"model":"m1"}}`)
	const lead, sid = "lead-direction", "lead-session"
	s.directions.mu.Lock()
	s.directionsLocked(ctx)
	s.directions.m[lead] = &direction{MachineID: "m1", SessionID: sid}
	s.directions.mu.Unlock()

	settings := assistantwire.LeaderSettings{PoolID: "lead"}
	first := map[string]any{}
	if err := s.applyLeaderSettings(ctx, lead, "m1", sid, settings, first); err != nil {
		t.Fatal(err)
	}
	if first["launcher"] != "gw-codex" {
		t.Fatalf("first message launcher = %v", first["launcher"])
	}
	if pin := s.leaderPin(ctx, lead, sid); pin == nil || pin.Launcher != "gw-codex" {
		t.Fatalf("no pin kept: %+v", pin)
	}

	// The pool now offers another agent kind first: the conversation keeps its own.
	savePoolForTest(t, s, "lead", `{"candidates":[{"launcher":"gw-claude","spec":{"model":"m1"}},{"launcher":"gw-codex","spec":{"model":"m1"}}]}`)
	second := map[string]any{}
	if err := s.applyLeaderSettings(ctx, lead, "m1", sid, settings, second); err != nil {
		t.Fatal(err)
	}
	if second["launcher"] != "gw-codex" {
		t.Fatalf("a re-resolve flipped the pinned conversation to %v", second["launcher"])
	}

	// Another conversation of the leader is not held by this pin.
	if pin := s.leaderPin(ctx, lead, "another-session"); pin != nil {
		t.Fatalf("pin leaked to another conversation: %+v", pin)
	}
	// The owner moved the leader to another pool: resolved anew.
	third := map[string]any{}
	if err := s.applyLeaderSettings(ctx, lead, "m1", sid, assistantwire.LeaderSettings{PoolID: "other"}, third); err != nil {
		t.Fatal(err)
	}
	if third["launcher"] != "gw-claude" {
		t.Fatalf("a changed leader pool kept the old pin: %v", third["launcher"])
	}
}

// What a leader saved before pools still counts: the launcher while no pool applies, the model and effort as the
// pool's override. A save keeps it unless the pool changes, and never writes it.
func TestLeaderLegacyModelFieldsStillHonored(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()

	legacy := assistantwire.LeaderSettings{Launcher: "claude", Model: "claude-opus-5-5", Effort: "low"}
	p, pin, err := s.leaderStartParams(ctx, legacy, "m1", "", nil)
	if err != nil || pin != nil || p.Launcher != "claude" || p.Model != "claude-opus-5-5" || p.Effort != "low" || !p.RequireLauncher {
		t.Fatalf("legacy leader without a pool: %+v pin %+v err %v", p, pin, err)
	}

	savePoolForTest(t, s, "lead", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)
	withPool := assistantwire.LeaderSettings{PoolID: "lead", Effort: "low"}
	p, _, err = s.leaderStartParams(ctx, withPool, "m1", "", nil)
	if err != nil || p.Launcher != "gw-codex" || p.Effort != "low" {
		t.Fatalf("legacy effort is no override of the pool: %+v err %v", p, err)
	}

	// Saves: kept while the pool is as it was, dropped when it changes, never taken from the request.
	next := &assistantwire.LeaderSettings{Cwd: "~/work", Launcher: "codex"}
	projects.CarryLegacyLeaderSettings(next, &legacy)
	if next.Launcher != "claude" || next.Model != "claude-opus-5-5" || next.Effort != "low" || next.Cwd != "~/work" {
		t.Fatalf("an unchanged pool lost the legacy settings: %+v", next)
	}
	next = &assistantwire.LeaderSettings{PoolID: "lead"}
	projects.CarryLegacyLeaderSettings(next, &legacy)
	if next.Launcher != "" || next.Model != "" || next.Effort != "" {
		t.Fatalf("a new pool kept the legacy settings: %+v", next)
	}
	next = &assistantwire.LeaderSettings{Launcher: "claude", Model: "x"}
	projects.CarryLegacyLeaderSettings(next, nil)
	if next.Launcher != "" || next.Model != "" {
		t.Fatalf("a save wrote launch fields: %+v", next)
	}
}

// A purpose stores a pool reference; a start resolves it on the start's computer, and the supervisor follows the main
// chat's pool. With no pool the record runs, and an API pool is refused.
func TestPurposePoolResolvesAtStart(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "chat", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)
	savePoolForTest(t, s, "fast", `{"kind":"api","launcher":"gw-api","spec":{"model":"m1"}}`)
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})

	before := map[string]any{}
	if err := s.applyModel(withPoolMachine(ctx, "m1"), purposeMain, before); err != nil {
		t.Fatal(err)
	}
	if before["launcher"] != "claude" {
		t.Fatalf("without a pool the record runs: %v", before["launcher"])
	}

	rev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"fast"}`, rev)); r.Code != 400 {
		t.Fatalf("an API pool for the main chat = %d %s", r.Code, r.Body)
	}
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"chat"}`, rev)); r.Code != 200 {
		t.Fatalf("set pool = %d %s", r.Code, r.Body)
	}
	got := purposeOf(t, s, purposeMain)
	if got.Pool != "chat" || got.Override.Provider != "launcher.claude" {
		t.Fatalf("pool %q, record %+v: the reference must be stored, the record kept as the fallback", got.Pool, got.Override)
	}

	params := map[string]any{}
	if err := s.applyModel(withPoolMachine(ctx, "m1"), purposeMain, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "gw-codex" || params["model"] != "m1" || params["effort"] != "high" {
		t.Fatalf("main chat start on its pool = %v %v %v", params["launcher"], params["model"], params["effort"])
	}
	if pool := s.purposeLaunchPool(ctx, purposeSupervise); pool != "chat" {
		t.Fatalf("the supervisor follows the main chat's pool: %q", pool)
	}
	if pool := s.purposeLaunchPool(ctx, "agent.new"); pool != "chat" {
		t.Fatalf("default agent follows the main chat's pool: %q", pool)
	}
	if pool := s.purposeLaunchPool(ctx, purposeLarkAgent); pool != "chat" {
		t.Fatalf("lark agent follows default agent -> main chat's pool: %q", pool)
	}
	if pool, own := s.leaderPool(ctx, assistantwire.LeaderSettings{}); pool != "chat" || own {
		t.Fatalf("a leader with no pool follows the assistant's: %q %v", pool, own)
	}

	// A model edit keeps the pool; clearing the pool leaves the record.
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "low"})
	if got := purposeOf(t, s, purposeMain); got.Pool != "chat" {
		t.Fatalf("a model edit dropped the pool: %+v", got)
	}
	rev = purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":null}`, rev)); r.Code != 200 {
		t.Fatalf("clear pool = %d %s", r.Code, r.Body)
	}
	if got := purposeOf(t, s, purposeMain); got.Pool != "" || got.Override.Provider != "launcher.claude" {
		t.Fatalf("cleared pool: %+v", got)
	}
	// A purpose that takes no pool refuses one.
	if r := modelRequest(s, "PATCH", "kb", fmt.Sprintf(`{"revision":%d,"pool":"chat"}`, purposeOf(t, s, "kb").Revision)); r.Code != 400 {
		t.Fatalf("pool on kb = %d %s", r.Code, r.Body)
	}
}

// Sorting and light calls have one pool control, session routing's triage pool, which their purposes show.
func TestTriagePoolIsTheSingleControl(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "fast", `{"kind":"api","launcher":"gw-api","spec":{"model":"m1"}}`)
	if _, err := s.SetSessionRoutingConfig(ctx, projects.SessionRoutingConfig{TriagePoolID: "fast"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"inbox.triage", "agent.triage", "agent.delegate"} {
		if got := purposeOf(t, s, id); got.Pool != "fast" {
			t.Errorf("%s shows pool %q, want the triage pool", id, got.Pool)
		}
	}
	if triagePoolPurpose("kb") || triagePoolPurpose(purposeMain) {
		t.Fatal("the triage pool reaches purposes outside sorting")
	}
	// A pool none of whose candidates can be called leaves the purpose's own model.
	if _, _, ok := s.triagePoolClient(ctx, "inbox.triage", ""); ok {
		t.Fatal("an unusable API pool was taken")
	}
	if c := s.purposeModel("inbox.triage"); c == nil {
		t.Fatal("no fallback client")
	}
}

func TestApplyTaskPoolInheritsRoutedAndTopologyPool(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "work-pool", `{"name":"Work Pool","member_mode":"explicit","machines":["m1"],"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)

	// Topology project route default_pool must work even when session routing is disabled.
	if code, raw := launcherCall(t, s, "PUT", "/api/v1/execution/topology", `{
		"revision":0,
		"project_routes":[{"id":"demo","name":"Demo","match":"/repo/demo","default_pool":"work-pool"}]
	}`); code != 200 {
		t.Fatalf("save topology: %d %s", code, raw)
	}

	// Omitting pool/launcher/model on a task with repo (workspace.new flow) inherits the topology pool.
	task := PlanTask{Repo: "/repo/demo"}
	if err := s.applyTaskPool(ctx, &task); err != nil {
		t.Fatalf("applyTaskPool(repo): %v", err)
	}
	if task.Pool != "work-pool" || task.Machine != "m1" || task.Launcher != "gw-codex" || task.Model != "m1" || task.Effort != "high" {
		t.Fatalf("routed task = pool:%q machine:%q launcher:%q model:%q effort:%q", task.Pool, task.Machine, task.Launcher, task.Model, task.Effort)
	}

	// Explicit tier suppresses implicit routed pool inheritance.
	tiered := PlanTask{Repo: "/repo/demo", Tier: "dev"}
	if err := s.applyTaskPool(ctx, &tiered); err != nil {
		t.Fatalf("applyTaskPool(tier): %v", err)
	}
	if tiered.Pool != "" || tiered.Launcher != "" {
		t.Fatalf("explicit tier should not inherit routed pool: %+v", tiered)
	}

	// Explicit machine outside an implicitly routed pool with no cloneable repository fails closed.
	otherMachine := PlanTask{Machine: "m2", Repo: "/repo/demo"}
	if err := s.applyTaskPool(ctx, &otherMachine); err == nil {
		t.Fatal("implicit routed pool mismatch without cloneable repo must fail")
	}

	// Explicit pool on an incompatible machine still fails closed.
	explicitBad := PlanTask{Pool: "work-pool", Machine: "m2", Cwd: "/repo/demo"}
	if err := s.applyTaskPool(ctx, &explicitBad); err == nil {
		t.Fatal("explicit pool on incompatible machine must fail")
	}

	// When no project route matches, a task without pool/launcher/model/tier inherits the main chat's pool via agent.new.
	rev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"work-pool"}`, rev)); r.Code != 200 {
		t.Fatalf("set main pool = %d %s", r.Code, r.Body)
	}
	unrouted := PlanTask{Cwd: "/repo/other"}
	if err := s.applyTaskPool(ctx, &unrouted); err != nil {
		t.Fatalf("applyTaskPool(main fallback): %v", err)
	}
	if unrouted.Pool != "work-pool" || unrouted.Machine != "m1" {
		t.Fatalf("unrouted task = pool:%q machine:%q, want work-pool on m1", unrouted.Pool, unrouted.Machine)
	}
}

func TestAgentNewPoolInheritanceSummaryAndHelpers(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "coding", `{"name":"Coding Pool","launcher":"gw-codex","spec":{"model":"m1","effort":"medium"}}`)
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})

	rev := purposeOf(t, s, "agent.new").Revision
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"pool":"coding"}`, rev)); r.Code != 200 {
		t.Fatalf("set agent.new pool = %d %s", r.Code, r.Body)
	}

	// Child purposes without own overrides inherit agent.new's pool.
	for _, child := range []string{"inbox.agent", purposeLarkAgent} {
		if got := s.purposeLaunchPool(ctx, child); got != "coding" {
			t.Fatalf("purposeLaunchPool(%s) = %q, want coding", child, got)
		}
	}
	// An explicit override on a child purpose stops pool inheritance.
	setModel(t, s, purposeLarkAgent, ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-5"})
	if got := s.purposeLaunchPool(ctx, purposeLarkAgent); got != "" {
		t.Fatalf("purposeLaunchPool(%s) with explicit override = %q, want empty", purposeLarkAgent, got)
	}

	// Snapshot summary and startLauncher reflect the bound pool rather than the stale fallback record.
	if got := s.defaultCodingAgentSummary(ctx); got != "pool coding (Coding Pool)" {
		t.Fatalf("defaultCodingAgentSummary = %q, want pool coding (Coding Pool)", got)
	}
	if got := s.startLauncher(withPoolMachine(ctx, "m1"), ""); got != "gw-codex" {
		t.Fatalf("startLauncher = %q, want gw-codex", got)
	}
}

func TestMainPoolDoesNotAffectNewConversationDefaults(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "main-only", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"},"permission_mode":"bypassPermissions"}`)
	rev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"main-only"}`, rev)); r.Code != 200 {
		t.Fatalf("set assistant.main pool = %d %s", r.Code, r.Body)
	}
	if got := s.purposeLaunchPool(ctx, "assistant"); got != "" {
		t.Fatalf("assistant inherited assistant.main pool %q, want empty", got)
	}
	params := map[string]any{}
	if err := s.applyModel(withPoolMachine(ctx, "m1"), "assistant", params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] == "gw-codex" || params["permission_mode"] == "bypassPermissions" {
		t.Fatalf("ordinary assistant conversation took main-only pool: %+v", params)
	}
}

func TestLarkAgentApplyCurrentModelPreservesPooledBinding(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "coding-high", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "low"})
	rev := purposeOf(t, s, "agent.new").Revision
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"pool":"coding-high"}`, rev)); r.Code != 200 {
		t.Fatalf("set agent.new pool = %d %s", r.Code, r.Body)
	}

	binding, err := s.resolveModelWithPool(withPoolMachine(ctx, "m1"), purposeLarkAgent)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"model": "stale-model", "effort": "low"}
	if err := s.larkAgentApplyCurrentModel(withPoolMachine(ctx, "m1"), params, binding, "gw-codex", i18n.Lang("en")); err != nil {
		t.Fatalf("larkAgentApplyCurrentModel: %v", err)
	}
	if params["launcher"] != "gw-codex" || params["model"] != "m1" || params["effort"] != "high" {
		t.Fatalf("larkAgentApplyCurrentModel lost pooled binding: %+v", params)
	}
}

func TestRuntimeMainConversationHonorsPoolOnlyConfig(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	savePoolForTest(t, s, "main-pool", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)
	rev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"main-pool"}`, rev)); r.Code != 200 {
		t.Fatalf("set assistant.main pool = %d %s", r.Code, r.Body)
	}
	f := s.hub.(*fakeHub)
	f.hello.Assistant.MachineID = "m1"
	f.hello.Assistant.Machines = []string{"m1", "m2"}
	cfg := s.settings(ctx)
	cfg.Main = "main-runtime"
	cfg.MainMachineID = "m1"
	cfg.MachineID = "m1"
	if err := s.store().PutSetting(ctx, settingsKey, cfg); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	s.prefs.mu.Lock()
	s.prefs.cached = nil
	s.prefs.mu.Unlock()
	// Same-launcher runtime main conversation updates to the pool's model/effort.
	f.sessions["m1"] = append(f.sessions["m1"], proto.Session{
		MachineID:  "m1",
		SessionID:  "main-runtime",
		Assistant:  true,
		Agent:      "codex",
		SourceKind: proto.SourceRuntime,
		Launcher:   "gw-codex",
	})
	params := map[string]any{"is_main": true}
	if err := s.sendModel(ctx, "m1", "main-runtime", params, i18n.Lang("en")); err != nil {
		t.Fatalf("sendModel (same engine): %v", err)
	}
	if params["launcher"] != "gw-codex" || params["model"] != "m1" || params["effort"] != "high" {
		t.Fatalf("runtime main conversation ignored pool-only config: %+v", params)
	}

	// Cross-engine runtime main conversation is still refused by mainDefaultExecution.
	cfg.Main = "main-runtime-claude"
	if err := s.store().PutSetting(ctx, settingsKey, cfg); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	s.prefs.mu.Lock()
	s.prefs.cached = nil
	s.prefs.mu.Unlock()
	f.sessions["m1"] = append(f.sessions["m1"], proto.Session{
		MachineID:  "m1",
		SessionID:  "main-runtime-claude",
		Assistant:  true,
		Agent:      "claude",
		SourceKind: proto.SourceRuntime,
		Launcher:   "claude",
	})
	if err := s.sendModel(ctx, "m1", "main-runtime-claude", map[string]any{"is_main": true}, i18n.Lang("en")); err == nil {
		t.Fatal("cross-engine pool-only main conversation must require an explicit switch")
	}
}

func TestScheduleMeetingRoomAndAPIPurposePools(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()

	savePoolForTest(t, s, "main-pool", `{"launcher":"gw-codex","spec":{"model":"m1","effort":"high"}}`)
	savePoolForTest(t, s, "sched-pool", `{"launcher":"gw-claude","spec":{"model":"m1","effort":"low"}}`)
	savePoolForTest(t, s, "api-pool", `{"kind":"api","candidates":[{"spec":{"channel":"legacy.openai","model":"gpt-4o-mini"}}]}`)

	// Main pool is inherited by schedule, task.<id>, and meeting.room when unset.
	mainRev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"main-pool"}`, mainRev)); r.Code != 200 {
		t.Fatalf("set assistant.main pool = %d %s", r.Code, r.Body)
	}
	if got := s.purposeLaunchPool(ctx, "schedule"); got != "main-pool" {
		t.Fatalf("schedule inherited pool = %q, want main-pool", got)
	}
	if got := s.purposeLaunchPool(ctx, "task.morning"); got != "main-pool" {
		t.Fatalf("task.morning inherited pool = %q, want main-pool", got)
	}
	if got := s.purposeLaunchPool(ctx, purposeMeetingRoom); got != "main-pool" {
		t.Fatalf("meeting.room inherited pool = %q, want main-pool", got)
	}

	// Setting schedule's own node pool overrides main-pool for schedule and task.<id>, while rejecting API pools.
	schedRev := purposeOf(t, s, "schedule").Revision
	if r := modelRequest(s, "PATCH", "schedule", fmt.Sprintf(`{"revision":%d,"pool":"api-pool"}`, schedRev)); r.Code != 400 {
		t.Fatalf("schedule accepted API pool = %d %s", r.Code, r.Body)
	}
	if r := modelRequest(s, "PATCH", "schedule", fmt.Sprintf(`{"revision":%d,"pool":"sched-pool"}`, schedRev)); r.Code != 200 {
		t.Fatalf("set schedule pool = %d %s", r.Code, r.Body)
	}
	if got := s.purposeLaunchPool(ctx, "schedule"); got != "sched-pool" {
		t.Fatalf("schedule pool = %q, want sched-pool", got)
	}
	if got := s.purposeLaunchPool(ctx, "task.morning"); got != "sched-pool" {
		t.Fatalf("task.morning inherited schedule pool = %q, want sched-pool", got)
	}

	// kb and translate accept API pools and reject node pools.
	for _, pid := range []string{"kb", "translate"} {
		rev := purposeOf(t, s, pid).Revision
		if r := modelRequest(s, "PATCH", pid, fmt.Sprintf(`{"revision":%d,"pool":"main-pool"}`, rev)); r.Code != 400 {
			t.Fatalf("%s accepted node pool = %d %s", pid, r.Code, r.Body)
		}
		if r := modelRequest(s, "PATCH", pid, fmt.Sprintf(`{"revision":%d,"pool":"api-pool"}`, rev)); r.Code != 200 {
			t.Fatalf("set %s pool = %d %s", pid, r.Code, r.Body)
		}
		if got := purposeOf(t, s, pid).Pool; got != "api-pool" {
			t.Fatalf("%s GET pool = %q, want api-pool", pid, got)
		}
	}
}
