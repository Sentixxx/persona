package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeRoutingModel struct {
	mu     sync.Mutex
	calls  int
	reply  string
	err    error
	lastIn string
}

func (m *fakeRoutingModel) JSON(_ context.Context, _, user string, out any) error {
	m.mu.Lock()
	m.calls++
	m.lastIn = user
	reply, err := m.reply, m.err
	m.mu.Unlock()
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(reply), out)
}

func routingCall(t *testing.T, s *Service, method, path, role, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	s.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestCleanSessionRoutingConfigValidation(t *testing.T) {
	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled: true,
		Rules:   []SessionRouteRule{{MachineID: "*", Pattern: "/", DirectionID: "lead-1", Enabled: true}},
	}); err == nil {
		t.Fatal("expected bare / pattern to be rejected")
	}

	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled: true,
		Rules: []SessionRouteRule{
			{MachineID: "*", Pattern: "/work/persona", DirectionID: "lead-1", Enabled: true},
			{MachineID: "*", Pattern: "/work/persona/", DirectionID: "lead-2", Enabled: true},
		},
	}); err == nil {
		t.Fatal("expected duplicate (machine, pattern) rule to be rejected")
	}

	got, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		AutoTriage:         true,
		Rules: []SessionRouteRule{
			{Pattern: "/work/persona/", DirectionID: "lead-1", Enabled: true, Priority: 10},
		},
	})
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if len(got.Rules) != 1 || got.Rules[0].MachineID != "*" || got.Rules[0].Pattern != "/work/persona" || got.Rules[0].ID == "" {
		t.Fatalf("unexpected cleaned rules: %+v", got.Rules)
	}
}

func TestSessionRoutingPrecedenceAndSpecificity(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Configure main + two active Project Masters (Direction Leads).
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core", "lead-sub"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	s.directions.mu.Lock()
	s.directions.loaded = true
	s.directions.m = map[string]*direction{
		"lead-core": {Name: "Persona Core", Project: "persona"},
		"lead-sub":  {Name: "Submodule", Project: "sub"},
		"lead-old":  {Name: "Ended Lead", EndedAt: &now},
	}
	s.directions.mu.Unlock()

	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev", HomeReal: "/data/home/dev"}}

	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		AutoTriage:         true,
		Rules: []SessionRouteRule{
			{MachineID: "*", Pattern: "~/work", DirectionID: "lead-core", Enabled: true, Priority: 0},
			{MachineID: "*", Pattern: "~/work/sub", DirectionID: "lead-sub", Enabled: true, Priority: 0},
			{MachineID: "box", Pattern: "~/work/ended", DirectionID: "lead-old", Enabled: true, Priority: 5},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// Seed an open supervised Todo owned by main-conv inside ~/work/sub to verify Todo beats directory rules.
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.todos = map[string]*Todo{
		"todo_main": {
			ID:          "todo_main",
			Title:       "Main task in sub",
			Agents:      []TodoAgent{{MachineID: "box", SessionID: "sess-todo-main"}},
			Supervision: &Supervision{Supervisor: "main-conv", SupervisorSource: "plan"},
		},
		"todo_lead": {
			ID:          "todo_lead",
			Title:       "Lead task outside rules",
			Agents:      []TodoAgent{{MachineID: "box", SessionID: "sess-todo-lead"}},
			Supervision: &Supervision{Supervisor: "lead-core", SupervisorSource: "plan"},
		},
	}
	s.todos.activeBySession = map[[2]string]string{
		{"box", "sess-todo-main"}: "todo_main",
		{"box", "sess-todo-lead"}: "todo_lead",
	}
	s.todos.mu.Unlock()

	// Seed an explicit owner standalone filing (Direction == "") inside ~/work.
	s.directionFilings.mu.Lock()
	s.directionFilings.loaded = true
	s.directionFilings.m = map[string]*directionFiling{
		runtimeListID("box", "sess-owner-standalone"): {Direction: "", By: "owner", At: now},
		runtimeListID("box", "sess-owner-filed"):      {Direction: "lead-sub", By: "owner", At: now},
	}
	s.directionFilings.mu.Unlock()

	// Seed a cached Level-1.5 triage fallback for an unmapped bare-$HOME session.
	if err := s.putSessionTriageClassification(ctx, SessionTriageClassification{
		MachineID:   "box",
		SessionID:   "sess-home-triaged",
		DirectionID: "lead-core",
		Category:    TriageCategoryBugfix,
		Topic:       "ci-flaky",
		Urgency:     TriageUrgencyHigh,
		Action:      TriageActionNotifyMaster,
		Summary:     "Investigating flaky CI test",
		Source:      RouteSourceTriage,
		TurnAt:      now,
		At:          now,
	}); err != nil {
		t.Fatalf("putSessionTriageClassification: %v", err)
	}

	cases := []struct {
		name       string
		sess       proto.Session
		wantDir    string
		wantSource string
	}{
		{
			name:       "assistant conversation exempt",
			sess:       proto.Session{SessionID: "lead-core", Assistant: true, Cwd: "/home/dev/work"},
			wantDir:    "",
			wantSource: RouteSourceExempt,
		},
		{
			name:       "todo supervised by main beats directory rule",
			sess:       proto.Session{SessionID: "sess-todo-main", Cwd: "/home/dev/work/sub"},
			wantDir:    "",
			wantSource: RouteSourceTodoMain,
		},
		{
			name:       "todo supervised by leader beats unmatched cwd",
			sess:       proto.Session{SessionID: "sess-todo-lead", Cwd: "/tmp/random"},
			wantDir:    "lead-core",
			wantSource: RouteSourceTodo,
		},
		{
			name:       "explicit owner standalone overrides directory rule",
			sess:       proto.Session{SessionID: "sess-owner-standalone", Cwd: "/home/dev/work/app"},
			wantDir:    "",
			wantSource: RouteSourceOwnerStandalone,
		},
		{
			name:       "explicit owner filing overrides directory rule",
			sess:       proto.Session{SessionID: "sess-owner-filed", Cwd: "/home/dev/work/app"},
			wantDir:    "lead-sub",
			wantSource: RouteSourceOwnerFiling,
		},
		{
			name:       "more specific pattern beats broader parent pattern",
			sess:       proto.Session{SessionID: "sess-sub", Cwd: "/data/home/dev/work/sub/pkg"},
			wantDir:    "lead-sub",
			wantSource: RouteSourceRule,
		},
		{
			name:       "parent pattern matches sibling subdir",
			sess:       proto.Session{SessionID: "sess-core", Cwd: "/home/dev/work/core"},
			wantDir:    "lead-core",
			wantSource: RouteSourceRule,
		},
		{
			name:       "ended leader falls back safely to main",
			sess:       proto.Session{SessionID: "sess-ended", Cwd: "/home/dev/work/ended/app"},
			wantDir:    "",
			wantSource: RouteSourceMain,
		},
		{
			name:       "unmatched bare home uses Level-1.5 triage fallback",
			sess:       proto.Session{SessionID: "sess-home-triaged", Cwd: "/home/dev", UpdatedAt: now},
			wantDir:    "lead-core",
			wantSource: RouteSourceTriage,
		},
		{
			name:       "unmatched session without triage defaults to main",
			sess:       proto.Session{SessionID: "sess-unmatched", Cwd: "/var/tmp/misc"},
			wantDir:    "",
			wantSource: RouteSourceMain,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := s.ResolveSessionRoute(ctx, "box", tc.sess)
			if res.DirectionID != tc.wantDir || res.Source != tc.wantSource {
				t.Fatalf("ResolveSessionRoute(%s) = {dir:%q source:%q}, want {dir:%q source:%q}",
					tc.sess.SessionID, res.DirectionID, res.Source, tc.wantDir, tc.wantSource)
			}
		})
	}
}

func TestClassifySessionRoutingWithGuardrails(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	masters := []routedLeaderSummary{
		{ID: "lead-core", Name: "Persona Core", Project: "persona"},
		{ID: "lead-ended", Name: "Old", Ended: true},
	}
	sess := proto.Session{
		SessionID: "s-ambiguous",
		Title:     "Fix CI race in persona",
		Cwd:       "/home/dev",
		State:     proto.StateUnread,
		LastText:  "Found a race in server/internal/assistant",
		UpdatedAt: now,
	}

	// Level-1.5 picks valid active master + Level-2 assigns category/topic/action.
	m1 := &fakeRoutingModel{
		reply: `{"direction_id":"lead-core","category":"bugfix","topic":"race-condition","urgency":"high","action":"notify_master","summary":"Race found in assistant"}`,
	}
	rec, err := classifySessionRoutingWith(context.Background(), m1, "Chinese", "box", sess, "", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith: %v", err)
	}
	if rec.DirectionID != "lead-core" || rec.Category != TriageCategoryBugfix || rec.Topic != "race-condition" || rec.Action != TriageActionNotifyMaster {
		t.Fatalf("unexpected classification: %+v", rec)
	}

	// Hallucinated or ended direction_id is strictly rejected (falls back to Main "").
	m2 := &fakeRoutingModel{
		reply: `{"direction_id":"lead-ended","category":"bogus","topic":"t","urgency":"bogus","action":"bogus","summary":"ignored"}`,
	}
	rec2, err := classifySessionRoutingWith(context.Background(), m2, "English", "box", sess, "", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith(hallucinated): %v", err)
	}
	if rec2.DirectionID != "" {
		t.Fatalf("expected ended/invalid direction_id to be rejected, got %q", rec2.DirectionID)
	}
	if rec2.Category != TriageCategoryFeature || rec2.Urgency != TriageUrgencyNormal || rec2.Action != TriageActionNotifyMaster {
		t.Fatalf("expected closed-set fallback defaults, got %+v", rec2)
	}

	// Pre-assigned Level-1 master cannot be overwritten by model output.
	m3 := &fakeRoutingModel{
		reply: `{"direction_id":"other","category":"review_ci","topic":"pr-check","urgency":"high","action":"escalate_main","summary":"Needs user release approval"}`,
	}
	rec3, err := classifySessionRoutingWith(context.Background(), m3, "English", "box", sess, "lead-core", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith(preAssigned): %v", err)
	}
	if rec3.DirectionID != "lead-core" || rec3.Action != TriageActionEscalateMain {
		t.Fatalf("expected pre-assigned master preserved and escalate_main kept, got %+v", rec3)
	}
}

func TestProjectMasterSnapshotIsolationAndMainRollup(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core", "lead-wksp"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	s.directions.mu.Lock()
	s.directions.loaded = true
	s.directions.m = map[string]*direction{
		"lead-core": {Name: "Persona Core"},
		"lead-wksp": {Name: "Workspace"},
	}
	s.directions.mu.Unlock()

	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	f.setSessions("box",
		proto.Session{SessionID: "s-core-1", Title: "Core Fix", Cwd: "/home/dev/persona-core", State: proto.StateNeedsYou, UpdatedAt: now},
		proto.Session{SessionID: "s-core-esc", Title: "Core Release Approval", Cwd: "/home/dev/persona-core", State: proto.StateNeedsYou, UpdatedAt: now},
		proto.Session{SessionID: "s-wksp-1", Title: "Wiki Update", Cwd: "/home/dev/wksp", State: proto.StateWorking, UpdatedAt: now},
		proto.Session{SessionID: "s-main-1", Title: "General Chat", Cwd: "/tmp/general", State: proto.StateNeedsYou, UpdatedAt: now},
	)

	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		AutoTriage:         true,
		Rules: []SessionRouteRule{
			{MachineID: "*", Pattern: "~/persona-core", DirectionID: "lead-core", Enabled: true},
			{MachineID: "*", Pattern: "~/wksp", DirectionID: "lead-wksp", Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}
	if err := s.putSessionTriageClassification(ctx, SessionTriageClassification{
		MachineID:   "box",
		SessionID:   "s-core-1",
		DirectionID: "lead-core",
		Category:    TriageCategoryBugfix,
		Topic:       "routing",
		Urgency:     TriageUrgencyNormal,
		Action:      TriageActionNotifyMaster,
		TurnAt:      now,
		At:          now,
	}); err != nil {
		t.Fatalf("putSessionTriageClassification(s-core-1): %v", err)
	}
	if err := s.putSessionTriageClassification(ctx, SessionTriageClassification{
		MachineID:   "box",
		SessionID:   "s-core-esc",
		DirectionID: "lead-core",
		Category:    TriageCategoryOps,
		Topic:       "deploy",
		Urgency:     TriageUrgencyHigh,
		Action:      TriageActionEscalateMain,
		TurnAt:      now,
		At:          now,
	}); err != nil {
		t.Fatalf("putSessionTriageClassification(s-core-esc): %v", err)
	}

	needs, unread, awaiting, waiting, done, muted, working := s.snapshotAgents(ctx, f.devices, "")
	base := prompts.Snapshot{
		Now:      now,
		Zone:     "UTC",
		Machines: []prompts.SnapshotMachine{{ID: "box", Name: "Box", Online: true}},
		Needs:    needs,
		Unread:   unread,
		Awaiting: awaiting,
		Waiting:  waiting,
		Done:     done,
		Muted:    muted,
		Working:  working,
	}

	// 1. Project Master (lead-core) sees ONLY its routed agents (s-core-1, s-core-esc), never wksp or main.
	coreSnap := s.scopeSnapshotAgents(ctx, base, "lead-core", false)
	if len(coreSnap.Needs) != 2 || len(coreSnap.Working) != 0 {
		t.Fatalf("lead-core should see only its 2 needs agents and 0 working, got needs=%+v working=%+v", coreSnap.Needs, coreSnap.Working)
	}
	coreRendered := prompts.RenderSnapshot(coreSnap)
	if !strings.Contains(coreRendered, "〔bugfix/routing〕") {
		t.Fatalf("expected Level-2 category/topic tag in leader snapshot, got:\n%s", coreRendered)
	}
	if strings.Contains(coreRendered, "General Chat") || strings.Contains(coreRendered, "Wiki Update") {
		t.Fatalf("cross-project agents leaked into lead-core snapshot:\n%s", coreRendered)
	}

	// 2. Main conversation hides routine Master-owned sessions (s-core-1, s-wksp-1) behind RoutedMasters rollup,
	//    while keeping Main's own s-main-1 AND the escalated s-core-esc visible!
	mainSnap := s.scopeSnapshotAgents(ctx, base, "", false)
	if len(mainSnap.Needs) != 2 || len(mainSnap.Working) != 0 {
		t.Fatalf("main should keep s-main-1 + s-core-esc in Needs and hide s-wksp-1, got needs=%+v working=%+v", mainSnap.Needs, mainSnap.Working)
	}
	if len(mainSnap.RoutedMasters) != 2 {
		t.Fatalf("expected 2 RoutedMasters in rollup, got %+v", mainSnap.RoutedMasters)
	}
	mainRendered := prompts.RenderSnapshot(mainSnap)
	if !strings.Contains(mainRendered, "已分流给项目主管") || !strings.Contains(mainRendered, "Persona Core") || !strings.Contains(mainRendered, "Workspace") {
		t.Fatalf("expected RoutedMasters rollup in main snapshot, got:\n%s", mainRendered)
	}
	if !strings.Contains(mainRendered, "Core Release Approval") || !strings.Contains(mainRendered, "General Chat") {
		t.Fatalf("expected escalated session and main session in main snapshot, got:\n%s", mainRendered)
	}
	if strings.Contains(mainRendered, "Core Fix") {
		t.Fatalf("routine Master-owned session should be hidden from main flat list:\n%s", mainRendered)
	}
}

func TestNonOwnerCardTargetRoutesStandaloneToProjectMaster(t *testing.T) {
	f := newFakeHub()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	now := time.Now().UTC()

	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	f.setSessions("box",
		proto.Session{SessionID: "s-core", Title: "Core Worker", Cwd: "/home/dev/persona-core", State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "s-other", Title: "Other Worker", Cwd: "/tmp/other", State: proto.StateIdle, UpdatedAt: now},
	)

	// Routing disabled -> standalone goes to Main.
	to, standalone := s.nonOwnerCardTarget(ctx, "box", "s-core")
	if to != "main-conv" || !standalone {
		t.Fatalf("when routing off, expected (main-conv, true), got (%q, %v)", to, standalone)
	}

	// Enable routing -> standalone in ~/persona-core routes to lead-core!
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled: true,
		Rules:   []SessionRouteRule{{MachineID: "*", Pattern: "~/persona-core", DirectionID: "lead-core", Enabled: true}},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	to, standalone = s.nonOwnerCardTarget(ctx, "box", "s-core")
	if to != "lead-core" || !standalone {
		t.Fatalf("when routing on, expected (lead-core, true), got (%q, %v)", to, standalone)
	}
	toOther, standaloneOther := s.nonOwnerCardTarget(ctx, "box", "s-other")
	if toOther != "main-conv" || !standaloneOther {
		t.Fatalf("unmatched standalone should still go to main-conv, got (%q, %v)", toOther, standaloneOther)
	}
	if len(f.started()) != 0 {
		t.Fatalf("looking up a standalone recipient started a process: %v", f.started())
	}
}

func TestSessionRoutingHTTPRoutesAndConcurrency(t *testing.T) {
	f := newFakeHub()
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	ctx := context.Background()
	now := time.Now().UTC()

	_, _ = s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core"}
		return nil
	})
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	f.setSessions("box",
		proto.Session{SessionID: "s-1", Title: "Worker 1", Cwd: "/home/dev/persona-core", State: proto.StateWorking, UpdatedAt: now},
	)

	// GET allowed for read-only; PUT and POST forbidden for read-only.
	code, initial := routingCall(t, s, http.MethodGet, sessionRoutingRoute, "read", "")
	if code != http.StatusOK {
		t.Fatalf("GET %s read-only = %d, want 200", sessionRoutingRoute, code)
	}
	if code, _ := routingCall(t, s, http.MethodPut, sessionRoutingRoute, "read", `{"enabled":true,"rules":[]}`); code != http.StatusForbidden {
		t.Fatalf("PUT %s read-only = %d, want 403", sessionRoutingRoute, code)
	}
	if code, _ := routingCall(t, s, http.MethodPost, sessionRoutingTriagePath, "read", `{"dry_run":true}`); code != http.StatusForbidden {
		t.Fatalf("POST %s read-only = %d, want 403", sessionRoutingTriagePath, code)
	}

	// PUT full access persists config; GET /routing/sessions reflects rule match.
	cfg := initial["config"].(map[string]any)
	code, out := routingCall(t, s, http.MethodPut, sessionRoutingRoute, "full",
		fmt.Sprintf(`{"enabled":true,"hide_routed_from_main":true,"project_tree_revision":%q,"ruleset_revision":%.0f,
  "rules":[{"machine_id":"*","pattern":"~/persona-core","direction_id":"lead-core","enabled":true}]}`,
			cfg["project_tree_revision"], cfg["ruleset_revision"]))
	if code != http.StatusOK {
		t.Fatalf("PUT %s full = %d (%v), want 200", sessionRoutingRoute, code, out)
	}
	code, sessOut := routingCall(t, s, http.MethodGet, sessionRoutingSessRoute, "read", "")
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", sessionRoutingSessRoute, code)
	}
	list, _ := sessOut["sessions"].([]any)
	if len(list) != 1 {
		t.Fatalf("expected 1 routed session, got %+v", sessOut)
	}
	row := list[0].(map[string]any)
	if row["direction_id"] != "lead-core" || row["source"] != RouteSourceRule || row["hidden_from_main"] != true {
		t.Fatalf("unexpected routed session row: %+v", row)
	}

	// Race test concurrent reads, writes, resolutions, and triage cache updates.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "s-1", Cwd: "/home/dev/persona-core"})
				if n%2 == 0 {
					_, _ = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
						Enabled:            true,
						HideRoutedFromMain: j%2 == 0,
						Rules:              []SessionRouteRule{{MachineID: "*", Pattern: "~/persona-core", DirectionID: "lead-core", Enabled: true}},
					})
				} else {
					_ = s.putSessionTriageClassification(ctx, SessionTriageClassification{
						MachineID: "box", SessionID: "s-1", DirectionID: "lead-core",
						Category: TriageCategoryFeature, Topic: "concurrency", Urgency: TriageUrgencyNormal,
						Action: TriageActionNotifyMaster, Source: RouteSourceTriage, TurnAt: now, At: time.Now().UTC(),
					})
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestSessionRoutingExecutionPoolIntegration(t *testing.T) {
	s, f := newTaskService(t)
	st := &memStore{}
	s.setStore(func() Store { return st })
	ctx := context.Background()

	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}

	// Seed one saved Node Execution Pool ("pool-core") and one API Execution Pool ("pool-triage-api").
	if err := s.store().PutSetting(ctx, execpoolhost.PoolsSettingKey, []proto.ExecutionPoolConfig{
		{
			ID:         "pool-core",
			Name:       "Core Coding Pool",
			Kind:       proto.ExecutionPoolNode,
			MemberMode: proto.PoolMembersExplicit,
			Machines:   []string{"box"},
			Launcher:   "claude",
			Spec:       proto.ExecutionSpec{Runtime: "claude", Model: "claude-sonnet-4-6"},
		},
		{
			ID:       "pool-triage-api",
			Name:     "Fast Triage API Pool",
			Kind:     proto.ExecutionPoolAPI,
			Launcher: "magpie-api",
			Spec:     proto.ExecutionSpec{Model: "seed-lite"},
		},
	}); err != nil {
		t.Fatalf("seed execution pools: %v", err)
	}

	// Reject invalid pool_id / triage_pool_id values.
	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled:      true,
		TriagePoolID: "INVALID POOL!",
	}); err == nil {
		t.Fatal("expected invalid triage_pool_id to be rejected")
	}
	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled: true,
		Rules:   []SessionRouteRule{{MachineID: "*", Pattern: "~/persona-core", DirectionID: "lead-core", PoolID: "resolve", Enabled: true}},
	}); err == nil {
		t.Fatal("expected reserved pool_id to be rejected")
	}

	// Save valid config binding both TriagePoolID (API pool) and rule PoolID (Node pool).
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled:      true,
		AutoTriage:   true,
		TriagePoolID: "pool-triage-api",
		Rules: []SessionRouteRule{
			{MachineID: "*", Pattern: "~/persona-core", DirectionID: "lead-core", PoolID: "pool-core", Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// 1. ResolveSessionRoute surfaces DefaultPool from the matched directory rule.
	res := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "s-core", Cwd: "/home/dev/persona-core"})
	if res.DirectionID != "lead-core" || res.DefaultPool != "pool-core" {
		t.Fatalf("expected dir=lead-core default_pool=pool-core, got %+v", res)
	}

	// 2. routedPoolForWork resolves the Node Execution Pool by cwd or by supervisor, ignoring API pools.
	if got := s.routedPoolForWork(ctx, "box", "/home/dev/persona-core/server", ""); got != "pool-core" {
		t.Fatalf("routedPoolForWork(cwd) = %q, want pool-core", got)
	}
	if got := s.routedPoolForWork(ctx, "box", "/tmp/other", "lead-core"); got != "pool-core" {
		t.Fatalf("routedPoolForWork(supervisor) = %q, want pool-core", got)
	}
	if got := s.routedPoolForWork(ctx, "box", "/tmp/other", ""); got != "" {
		t.Fatalf("routedPoolForWork(unmatched) = %q, want empty", got)
	}

	// 3. GET /api/v1/assistant/routing exposes api_pools and node_pools for the Settings UI.
	code, body := routingCall(t, s, http.MethodGet, sessionRoutingRoute, "read", "")
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", sessionRoutingRoute, code)
	}
	apiPools, _ := body["api_pools"].([]any)
	nodePools, _ := body["node_pools"].([]any)
	if len(apiPools) != 1 || len(nodePools) != 1 {
		t.Fatalf("expected 1 api_pool and 1 node_pool, got api=%+v node=%+v", apiPools, nodePools)
	}

	// 4. sessionRoutingTriageModel falls back cleanly to purposeModel when API pool's launcher has no key.
	if m := s.sessionRoutingTriageModel(ctx); m == nil {
		t.Fatal("expected non-nil fallback triage model")
	}
}

func TestSessionRoutingMultiAssistantObservabilityAndMasterPromote(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	f.setSessions("box",
		proto.Session{SessionID: "main-conv", Title: "Main", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "lead-core", Title: "Core Master", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "asst-ops", Title: "Ops Assistant", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "s-core", Title: "Core API Change", Cwd: "/home/dev/persona-core", State: proto.StateNeedsYou, UpdatedAt: now},
	)

	// 1. Multi-assistant report_to + MasterEscalations + MatchReason observability.
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		AutoTriage:         true,
		TriagePrompt:       "Always escalate production deploys.",
		MasterEscalations: map[string][]string{
			"lead-core": {"main-conv", "asst-ops"},
		},
		Rules: []SessionRouteRule{
			{
				ID:          "r-core",
				MachineID:   "*",
				Pattern:     "~/persona-core",
				DirectionID: "lead-core",
				ReportTo:    []string{"asst-ops"},
				Enabled:     true,
				Priority:    10,
			},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	res := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "s-core", Cwd: "/home/dev/persona-core"})
	if res.MatchedRuleID != "r-core" || !strings.Contains(res.MatchReason, "r-core") {
		t.Fatalf("expected explicit MatchReason naming r-core, got %+v", res)
	}
	if len(res.ReportTo) != 1 || res.ReportTo[0] != "asst-ops" {
		t.Fatalf("expected report_to=[asst-ops], got %+v", res.ReportTo)
	}
	if len(res.EscalationTargets) != 2 {
		t.Fatalf("expected 2 escalation targets, got %+v", res.EscalationTargets)
	}

	// Secondary assistant "asst-ops" sees s-core because of report_to; Main hides it in RoutedMasters rollup.
	needs, unread, awaiting, waiting, done, muted, working := s.snapshotAgents(ctx, f.devices, "")
	base := prompts.Snapshot{Now: now, Zone: "UTC", Needs: needs, Unread: unread, Awaiting: awaiting, Waiting: waiting, Done: done, Muted: muted, Working: working}
	opsSnap := s.scopeSnapshotAgents(ctx, base, "asst-ops", false)
	if len(opsSnap.Needs) != 1 || opsSnap.Needs[0].Session != short("s-core") {
		t.Fatalf("expected secondary assistant asst-ops to see CC'd s-core, got %+v", opsSnap.Needs)
	}
	mainSnap := s.scopeSnapshotAgents(ctx, base, "", false)
	if len(mainSnap.Needs) != 0 || len(mainSnap.RoutedMasters) != 1 {
		t.Fatalf("expected main to collapse s-core into RoutedMasters, got needs=%+v masters=%+v", mainSnap.Needs, mainSnap.RoutedMasters)
	}

	// 2. Model triage records explicit Reason, PoolUsed, ModelUsed, and applies custom TriagePrompt.
	fm := &fakeRoutingModel{
		reply: `{"direction_id":"lead-core","category":"ops","topic":"deploy","urgency":"high","action":"escalate_main","summary":"Prod deploy","reason":"Touches production hub config"}`,
	}
	cls, err := classifySessionRoutingDetailed(ctx, fm, "Chinese", "Escalate prod deploys", "codex", "seed-lite", "box",
		proto.Session{SessionID: "s-core", Title: "Deploy", Cwd: "/home/dev/persona-core", UpdatedAt: now},
		"lead-core", nil, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingDetailed: %v", err)
	}
	if cls.Reason != "Touches production hub config" || cls.PoolUsed != "codex" || cls.ModelUsed != "seed-lite" {
		t.Fatalf("expected explicit model judgment metadata, got %+v", cls)
	}

	// 3. GET /routing lists assistants + promotable candidate conversations; POST /routing/masters enforces full role.
	code, body := routingCall(t, s, http.MethodGet, sessionRoutingRoute, "read", "")
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", sessionRoutingRoute, code)
	}
	candidates, _ := body["candidates"].([]any)
	assistants, _ := body["assistants"].([]any)
	if len(candidates) != 1 || len(assistants) != 2 {
		t.Fatalf("expected 1 candidate (asst-ops) and 2 assistants (main-conv, asst-ops), got cand=%+v asst=%+v", candidates, assistants)
	}
	if code, _ := routingCall(t, s, http.MethodPost, sessionRoutingMastersPath, "read", `{"name":"Ops"}`); code != http.StatusForbidden {
		t.Fatalf("POST %s read-only = %d, want 403", sessionRoutingMastersPath, code)
	}
}

func TestSessionRoutingProjectsGeneralMasterRoutinesAndNonBlockingCreate(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-conv"
		v.MachineID = "box"
		v.Leaders = []string{"lead-core", "lead-general"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	f.setSessions("box",
		proto.Session{SessionID: "main-conv", Title: "Main", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "lead-core", Title: "Core Master", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "lead-general", Title: "通用主管", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "asst-human", Title: "Ops Assistant", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "cron-run-1", Title: "1202 | 定时 | 02:40 夜间巡检", Assistant: true, Origin: OriginTask, Cwd: "/home/dev/persona-core", State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "cron-run-2", Title: "1202 | 定时 | 通用日报", Assistant: true, Cwd: "/home/dev", State: proto.StateIdle, UpdatedAt: now},
		proto.Session{SessionID: "s-core", Title: "Core PR", Cwd: "/home/dev/persona-core/server", State: proto.StateWorking, UpdatedAt: now},
		proto.Session{SessionID: "s-misc", Title: "Misc note", Cwd: "/home/dev/scratch", State: proto.StateIdle, UpdatedAt: now},
	)

	// 1. Configure first-class Project + General Master + Routine task assignment.
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		GeneralMasterID:    "lead-general",
		GeneralEscalations: []string{"main-conv", "asst-human"},
		Projects: []RoutingProject{
			{
				ID:                "proj_core",
				Name:              "Persona Core",
				Description:       "Core server and web UI",
				MachineID:         "*",
				Folders:           []string{"~/persona-core", "~/persona-worktrees/*"},
				MasterID:          "lead-core",
				EscalationTargets: []string{"asst-human"},
				Enabled:           true,
			},
		},
		TaskAssignments: map[string]string{
			"cron-run-1": "proj_core",
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// Coding session inside ~/persona-core matches the Project; unmatched session falls to General Master.
	resCore := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "s-core", Cwd: "/home/dev/persona-core/server"})
	if resCore.Source != RouteSourceProject || resCore.ProjectID != "proj_core" || resCore.DirectionID != "lead-core" {
		t.Fatalf("expected project route for s-core, got %+v", resCore)
	}
	resMisc := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "s-misc", Cwd: "/home/dev/scratch"})
	if resMisc.Source != RouteSourceGeneralMaster || resMisc.DirectionID != "lead-general" || !resMisc.IsGeneralMaster {
		t.Fatalf("expected general_master route for s-misc, got %+v", resMisc)
	}

	// 2. GET /routing must exclude scheduled runs from assistants/candidates and list them under routines.
	code, body := routingCall(t, s, http.MethodGet, sessionRoutingRoute, "full", "")
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", sessionRoutingRoute, code)
	}
	assistants, _ := body["assistants"].([]any)
	candidates, _ := body["candidates"].([]any)
	routines, _ := body["routines"].([]any)
	if len(assistants) != 2 || len(candidates) != 1 {
		t.Fatalf("expected scheduled runs excluded from assistants(2) & candidates(1), got asst=%+v cand=%+v", assistants, candidates)
	}
	if len(routines) < 2 {
		t.Fatalf("expected at least 2 scheduled routines surfaced, got %+v", routines)
	}
	var sawProjRoutine, sawGeneralRoutine bool
	for _, raw := range routines {
		m, _ := raw.(map[string]any)
		switch m["id"] {
		case "cron-run-1":
			if m["project_id"] == "proj_core" && m["direction_id"] == "lead-core" {
				sawProjRoutine = true
			}
		case "cron-run-2":
			if m["direction_id"] == "lead-general" && m["is_general_master"] == true {
				sawGeneralRoutine = true
			}
		}
	}
	if !sawProjRoutine || !sawGeneralRoutine {
		t.Fatalf("expected cron-run-1 -> proj_core and cron-run-2 -> lead-general, got %+v", routines)
	}

	// 3. POST /routing/masters with start_now=false creates a Project instantly without blocking on agent start.
	start := time.Now()
	code, created := routingCall(t, s, http.MethodPost, sessionRoutingMastersPath, "full",
		`{"name":"Infra","description":"CI & deploy","folders":["~/infra"],"start_now":false}`)
	if code != http.StatusOK {
		t.Fatalf("POST %s = %d body=%+v", sessionRoutingMastersPath, code, created)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("expected instant non-blocking project creation, took %v", elapsed)
	}
	if created["master_status"] != "not_started" {
		t.Fatalf("expected a bound manager without a running process, got %+v", created["master_status"])
	}
	projects, _ := created["projects"].([]any)
	if len(projects) < 2 {
		t.Fatalf("expected Infra project persisted, got %+v", projects)
	}
}
