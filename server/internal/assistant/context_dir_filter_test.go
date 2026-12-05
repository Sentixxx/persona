package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func contextFilterCall(t *testing.T, s *Service, method, role, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, contextDirFilterRoute, strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	s.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestContextDirFilterUnsetPassesThrough(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()
	f.setSessions("box",
		proto.Session{SessionID: "s-any", Title: "Any Repo", Cwd: "/work/random", State: proto.StateUnread, UpdatedAt: now},
	)
	_, unread, _, _, _, _, _ := s.snapshotAgents(ctx, []Device{{ID: "box", Name: "box", Online: true}}, "")
	if len(unread) != 1 || unread[0].Session != short("s-any") {
		t.Fatalf("unset filter should pass through all top-level sessions, got unread=%+v", unread)
	}
}

func TestContextDirFilterWhitelistAllHomeRealAndSidebarObservability(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()

	f.devices = []Device{{ID: "mac", Name: "Mac", Online: true, Reachable: true, Home: "/Users/dev", HomeReal: "/Volumes/Data/Users/dev"}}
	f.setSessions("mac",
		proto.Session{SessionID: "s-allowed", Title: "Allowed", Cwd: "/Users/dev/work/persona", State: proto.StateUnread, UpdatedAt: now},
		proto.Session{SessionID: "s-symlink", Title: "Symlink", Cwd: "/Volumes/Data/Users/dev/work/sub", State: proto.StateUnread, UpdatedAt: now},
		proto.Session{SessionID: "s-excluded", Title: "Scratch", Cwd: "/Users/dev/work/scratch", State: proto.StateUnread, UpdatedAt: now},
		proto.Session{SessionID: "s-outside", Title: "Other", Cwd: "/Users/dev/personal/notes", State: proto.StateUnread, UpdatedAt: now},
	)

	// Enable whitelist mode: allow ~/work/* globally, exclude ~/work/scratch on mac.
	_, err := s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "*", Pattern: "~/work/*", Action: ContextDirActionInclude, Enabled: true},
			{MachineID: "mac", Pattern: "~/work/scratch", Action: ContextDirActionExclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter: %v", err)
	}

	_, unread, _, _, _, _, _ := s.snapshotAgents(ctx, f.devices, "")
	got := map[string]bool{}
	for _, a := range unread {
		got[a.Session] = true
	}
	if !got[short("s-allowed")] || !got[short("s-symlink")] {
		t.Fatalf("expected s-allowed and s-symlink in snapshotAgents, got %+v", unread)
	}
	if got[short("s-excluded")] || got[short("s-outside")] {
		t.Fatalf("expected s-excluded and s-outside filtered out of snapshotAgents, got %+v", unread)
	}

	// Sidebar / Sessions observability invariant: hiddenByDirectory must remain false for all rows.
	for _, sess := range f.sessions["mac"] {
		if s.hiddenByDirectory("mac", sess) {
			t.Fatalf("context dir filter must never hide %s from Sidebar/Sessions", sess.SessionID)
		}
	}

	// Empty include in whitelist mode falls back to upstream pass-through (while still respecting excludes).
	_, err = s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "mac", Pattern: "~/work/scratch", Action: ContextDirActionExclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter empty include whitelist: %v", err)
	}
	_, unread, _, _, _, _, _ = s.snapshotAgents(ctx, f.devices, "")
	got = map[string]bool{}
	for _, a := range unread {
		got[a.Session] = true
	}
	if !got[short("s-allowed")] || !got[short("s-symlink")] || !got[short("s-outside")] || got[short("s-excluded")] {
		t.Fatalf("empty include should pass through all non-excluded sessions, got %+v", unread)
	}

	// Mode "all" allows everything except matching exclude rules.
	_, err = s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeAll,
		Rules: []ContextDirRule{
			{MachineID: "*", Pattern: "~/personal/*", Action: ContextDirActionExclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter all mode: %v", err)
	}
	_, unread, _, _, _, _, _ = s.snapshotAgents(ctx, f.devices, "")
	got = map[string]bool{}
	for _, a := range unread {
		got[a.Session] = true
	}
	if !got[short("s-allowed")] || !got[short("s-excluded")] || got[short("s-outside")] {
		t.Fatalf("mode=all expected allowed+excluded present and outside excluded, got %+v", unread)
	}
}

func TestContextDirFilterExemptsAssistantAndSupervisedTodo(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()

	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}
	supSess := proto.Session{
		MachineID: "box", SessionID: "s-supervised", Title: "Supervised",
		Cwd: "/home/dev/private/secret", State: proto.StateUnread, UpdatedAt: now,
	}
	unSupSess := proto.Session{
		MachineID: "box", SessionID: "s-unsupervised", Title: "Unsupervised",
		Cwd: "/home/dev/private/secret", State: proto.StateUnread, UpdatedAt: now,
	}
	asstSess := proto.Session{
		MachineID: "box", SessionID: "s-main", Title: "Main",
		Cwd: "/home/dev/private/secret", Assistant: true, State: proto.StateIdle, UpdatedAt: now,
	}
	f.setSessions("box", supSess, unSupSess, asstSess)

	// Mark s-supervised as an actively supervised Todo task.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	if s.todos.activeBySession == nil {
		s.todos.activeBySession = map[[2]string]string{}
	}
	s.todos.loaded = true
	s.todos.todos["t1"] = &Todo{
		ID:          "t1",
		Title:       "Delegated task",
		Supervision: &Supervision{Supervisor: "main-chat"},
	}
	s.todos.activeBySession[[2]string{"box", "s-supervised"}] = "t1"
	s.todos.mu.Unlock()

	// Strict whitelist with explicit exclude on ~/private/* — assistant and supervised task must stay exempt.
	_, err := s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "*", Pattern: "~/allowed/*", Action: ContextDirActionInclude, Enabled: true},
			{MachineID: "*", Pattern: "~/private/*", Action: ContextDirActionExclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter: %v", err)
	}
	if s.excludedByContextDirFilter(ctx, "box", asstSess) {
		t.Fatal("assistant conversation must always be exempt from context dir filter")
	}
	if s.excludedByContextDirFilter(ctx, "box", supSess) {
		t.Fatal("actively supervised Todo session must always be exempt from context dir filter")
	}
	if !s.excludedByContextDirFilter(ctx, "box", unSupSess) {
		t.Fatal("unsupervised session outside whitelist should be excluded")
	}

	_, unread, _, _, _, _, _ := s.snapshotAgents(ctx, f.devices, "")
	if len(unread) != 1 || unread[0].Session != short("s-supervised") {
		t.Fatalf("expected only supervised task in snapshotAgents, got %+v", unread)
	}
}

func TestContextDirFilterGatesReplyReminders(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}

	_, err := s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "*", Pattern: "~/work/*", Action: ContextDirActionInclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter: %v", err)
	}

	allowed := proto.Session{
		MachineID: "box", SessionID: "s-ok", Cwd: "/home/dev/work/app",
		State: proto.StateIdle, AwaitsReply: true, Asks: "Proceed?", UpdatedAt: now.Add(-time.Hour),
	}
	blocked := proto.Session{
		MachineID: "box", SessionID: "s-no", Cwd: "/home/dev/other/app",
		State: proto.StateIdle, AwaitsReply: true, Asks: "Proceed?", UpdatedAt: now.Add(-time.Hour),
	}
	if !s.replyWaits("box", allowed, now) {
		t.Fatal("whitelisted session awaiting reply should pass replyWaits")
	}
	if s.replyWaits("box", blocked, now) {
		t.Fatal("non-whitelisted session awaiting reply must be filtered out of replyWaits")
	}
	if err := s.remindReply("box", blocked); err != nil {
		t.Fatalf("remindReply on excluded session returned err: %v", err)
	}
	if len(f.pushes) != 0 {
		t.Fatalf("excluded session must not send reminder notification, got %+v", f.pushes)
	}
}

func TestContextDirFilterHTTPRoutesAndValidation(t *testing.T) {
	s, _ := newTaskService(t)

	// GET on unset filter returns configured=false, empty rules.
	code, out := contextFilterCall(t, s, http.MethodGet, "", "")
	if code != http.StatusOK || out["configured"] != false || out["mode"] != "" {
		t.Fatalf("initial GET = %d %+v", code, out)
	}

	// Read-only role cannot PUT.
	code, _ = contextFilterCall(t, s, http.MethodPut, roleAnswer, `{"mode":"whitelist","rules":[]}`)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-full role on PUT, got %d", code)
	}

	// Invalid mode / pattern / action / duplicate return 400.
	for _, bad := range []string{
		`{"mode":"bogus","rules":[]}`,
		`{"mode":"","rules":[{"machine_id":"*","pattern":"~/work/*","action":"include","enabled":true}]}`,
		`{"mode":"whitelist","rules":[{"machine_id":"*","pattern":"relative/path","action":"include","enabled":true}]}`,
		`{"mode":"whitelist","rules":[{"machine_id":"*","pattern":"~/work/*","action":"deny","enabled":true}]}`,
		`{"mode":"whitelist","rules":[{"machine_id":"*","pattern":"~/work/*","action":"include","enabled":true},{"machine_id":"*","pattern":"~/work/*","action":"exclude","enabled":true}]}`,
	} {
		code, _ = contextFilterCall(t, s, http.MethodPut, "", bad)
		if code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", bad, code)
		}
	}

	// Valid PUT persists and is read back by GET.
	payload := `{"mode":"whitelist","rules":[{"machine_id":"*","pattern":"~/work/persona/","action":"include","enabled":true}]}`
	code, out = contextFilterCall(t, s, http.MethodPut, "", payload)
	if code != http.StatusOK || out["configured"] != true || out["mode"] != ContextDirModeWhitelist {
		t.Fatalf("PUT = %d %+v", code, out)
	}
	code, out = contextFilterCall(t, s, http.MethodGet, roleAnswer, "")
	if code != http.StatusOK || out["configured"] != true || out["can_write"] != false {
		t.Fatalf("GET as non-full = %d %+v", code, out)
	}
	rules, _ := out["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("expected 1 rule persisted, got %+v", out["rules"])
	}
	r0, _ := rules[0].(map[string]any)
	if r0["pattern"] != "~/work/persona" {
		t.Fatalf("expected cleaned pattern without trailing slash, got %+v", r0)
	}
}

func TestSessionTreeBridgeFoldSuperviseAndContextFilter(t *testing.T) {
	s, f := newTaskServiceOn(t, &memStore{})
	ctx := context.Background()
	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true, Home: "/home/dev"}}

	// Configure main conversation so non-Todo final errors have an escalation target.
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MachineID = "box"
		v.Main = "main-chat"
		return nil
	}); err != nil {
		t.Fatalf("updateSettings: %v", err)
	}

	// 1. fleet_fold bridge: reparenting a session under a parent syncs s.fleet.subagents so foldInventory folds it.
	_, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "root-a",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/home/dev/work/repo"},
		Policy:    &proto.SessionTreePolicy{MaxDepth: 2, MaxActiveChildren: 4, MaxTreeActive: 8, AllowWrite: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "child-a",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/home/dev/work/repo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: "box", SessionID: "child-a", NewParentMachineID: "box", NewParentSessionID: "root-a",
	}); err != nil {
		t.Fatalf("SessionTreeReparent: %v", err)
	}
	list := []proto.Session{
		{MachineID: "box", SessionID: "root-a", Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "child-a", Status: proto.StatusWorking, State: proto.StateWorking},
	}
	s.foldInventory("box", list)
	if list[1].FoldedUnder() != "root-a" {
		t.Fatalf("expected reparented session-tree child to fold under root-a, got %q", list[1].FoldedUnder())
	}

	// 2. Non-Todo tree context dir filter: whitelist ~/work/* blocks escalation for ~/personal/*, allows ~/work/*.
	_, err = s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "*", Pattern: "~/work/*", Action: ContextDirActionInclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	blockedChild := proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-blocked", Title: "Personal Worker",
		ParentMachineID: "box", ParentSessionID: "root-personal",
		RootMachineID: "box", RootSessionID: "root-personal",
		Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/home/dev/personal/hobby"},
	}
	s.sessionTree().TestHookDeliverEvent(ctx, blockedChild, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventErrorFinal,
		RootRef:   blockedChild.RootEntityRef(),
		ParentRef: blockedChild.ParentEntityRef(),
		NodeRef:   blockedChild.EntityRef(),
		Text:      "401 unauthorized",
	})
	if evs := s.SessionTreeEvents("", blockedChild.EntityRef()); len(evs) != 1 {
		t.Fatalf("blocked tree event must still be recorded for UI observability, got %d", len(evs))
	}
	s.relays.mu.Lock()
	queuedAfterBlocked := len(s.relays.st.Queue["main-chat"])
	s.relays.mu.Unlock()
	if queuedAfterBlocked != 0 {
		t.Fatalf("excluded non-Todo tree must not wake main conversation, got %d relays", queuedAfterBlocked)
	}

	allowedChild := proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-allowed", Title: "Work Worker",
		ParentMachineID: "box", ParentSessionID: "root-a",
		RootMachineID: "box", RootSessionID: "root-a",
		Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/home/dev/work/repo"},
	}
	s.sessionTree().TestHookDeliverEvent(ctx, allowedChild, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventErrorFinal,
		RootRef:   allowedChild.RootEntityRef(),
		ParentRef: allowedChild.ParentEntityRef(),
		NodeRef:   allowedChild.EntityRef(),
		Text:      "401 unauthorized",
	})
	s.relays.mu.Lock()
	queuedAfterAllowed := len(s.relays.st.Queue["main-chat"])
	s.relays.mu.Unlock()
	if queuedAfterAllowed != 1 {
		t.Fatalf("whitelisted non-Todo tree final error should queue relay wakeup for main, got %d", queuedAfterAllowed)
	}

	// 2b. Automatic supervision switch ("off") must withdraw an already-queued non-Todo failure
	// and refuse new non-Todo failures while off.
	putAutoSupervision(t, s, false)
	s.relays.mu.Lock()
	queuedAfterOff := len(s.relays.st.Queue["main-chat"])
	s.relays.mu.Unlock()
	if queuedAfterOff != 0 {
		t.Fatalf("turning automatic supervision off must withdraw queued session-tree failure relay, got %d", queuedAfterOff)
	}
	s.sessionTree().TestHookDeliverEvent(ctx, allowedChild, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventErrorFinal,
		RootRef:   allowedChild.RootEntityRef(),
		ParentRef: allowedChild.ParentEntityRef(),
		NodeRef:   allowedChild.EntityRef(),
		Text:      "401 unauthorized while off",
	})
	s.relays.mu.Lock()
	queuedWhileOff := len(s.relays.st.Queue["main-chat"])
	s.relays.mu.Unlock()
	if queuedWhileOff != 0 {
		t.Fatalf("non-Todo failure must not queue while automatic supervision is off, got %d", queuedWhileOff)
	}
	putAutoSupervision(t, s, true)

	// 3. Unsupervised Todo in an excluded folder must NOT bypass the context dir filter,
	// whereas an actively supervised Todo in the same excluded folder IS exempt and bridges sigReport.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.loaded = true
	s.todos.todos["todo-unsup"] = &Todo{ID: "todo-unsup", Title: "Unsupervised Task"}
	s.todos.todos["todo-42"] = &Todo{ID: "todo-42", Title: "Supervised Task", Supervision: &Supervision{Supervisor: "main-chat"}}
	s.todos.mu.Unlock()

	unsupTodoChild := proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-unsup-todo", Title: "Unsupervised Worker",
		ParentMachineID: "box", ParentSessionID: "root-a",
		RootMachineID: "box", RootSessionID: "root-a",
		TodoID:    "todo-unsup",
		Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/home/dev/personal/excluded"},
	}
	s.sessionTree().TestHookDeliverEvent(ctx, unsupTodoChild, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventErrorFinal,
		RootRef:   unsupTodoChild.RootEntityRef(),
		ParentRef: unsupTodoChild.ParentEntityRef(),
		NodeRef:   unsupTodoChild.EntityRef(),
		Text:      "quota exhausted",
	})
	s.supervise.mu.Lock()
	_, hasUnsupSig := s.supervise.pending["todo-unsup|report:blocked"]
	s.supervise.mu.Unlock()
	if hasUnsupSig {
		t.Fatal("unsupervised Todo in excluded folder must not bypass context dir filter into supervise_signals")
	}

	todoChild := proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-todo", Title: "Task Worker",
		ParentMachineID: "box", ParentSessionID: "root-a",
		RootMachineID: "box", RootSessionID: "root-a",
		TodoID:    "todo-42",
		Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/home/dev/personal/excluded"},
	}
	s.sessionTree().TestHookDeliverEvent(ctx, todoChild, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventErrorFinal,
		RootRef:   todoChild.RootEntityRef(),
		ParentRef: todoChild.ParentEntityRef(),
		NodeRef:   todoChild.EntityRef(),
		Text:      "quota exhausted",
	})
	s.supervise.mu.Lock()
	sig, hasSig := s.supervise.pending["todo-42|report:blocked"]
	s.supervise.mu.Unlock()
	if !hasSig || !strings.Contains(sig.Detail, "quota exhausted") {
		t.Fatalf("expected actively supervised Todo session tree final error to bridge into supervise_signals, got %+v (found=%v)", sig, hasSig)
	}
}

func TestSnapshotAgentsSurfacesTopLevelAgyTurnErrorAndReset(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now()
	resetAt := time.Date(2026, 12, 1, 16, 30, 0, 0, time.UTC)

	f.devices = []Device{{ID: "box", Name: "Box", Online: true, Reachable: true}}
	f.setSessions("box", proto.Session{
		SessionID:          "agy-top-1",
		Agent:              "agy",
		Title:              "Top AGY",
		State:              proto.StateUnread,
		Status:             proto.StatusDone,
		UpdatedAt:          now,
		NativeTurnVerified: true,
		TurnError:          "429 Too Many Requests: quota exhausted",
		TurnErrorKind:      proto.TurnErrorUsageLimit,
		TurnErrorResetsAt:  &resetAt,
	})

	_, unread, _, _, _, _, _ := s.snapshotAgents(ctx, f.devices, "")
	if len(unread) != 1 {
		t.Fatalf("expected 1 unread agy session in snapshotAgents, got %+v", unread)
	}
	if !strings.Contains(unread[0].Line, "429 Too Many Requests") || !strings.Contains(unread[0].Line, "resets ") {
		t.Fatalf("expected TurnError and reset time in snapshotAgents line, got %q", unread[0].Line)
	}
}

func TestContextDirFilterMatcherEdgeCasesAndConcurrency(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	f.devices = []Device{
		{ID: "mac", Name: "Mac", Online: true, Reachable: true, Home: "/Users/dev", HomeReal: "/Volumes/Data/Users/dev"},
		{ID: "linux", Name: "Linux", Online: true, Reachable: true, Home: "/home/dev"},
	}

	_, err := s.SetContextDirFilter(ctx, ContextDirFilter{
		Mode: ContextDirModeWhitelist,
		Rules: []ContextDirRule{
			{MachineID: "mac", Pattern: "~/work/persona", Action: ContextDirActionInclude, Enabled: true},
			{MachineID: "mac", Pattern: "~/work/disabled", Action: ContextDirActionInclude, Enabled: false},
			{MachineID: "*", Pattern: "*allowed-glob*", Action: ContextDirActionInclude, Enabled: true},
			{MachineID: "mac", Pattern: "~/work/persona/vendor", Action: ContextDirActionExclude, Enabled: true},
			{MachineID: "linux", Pattern: "/srv/projects/*", Action: ContextDirActionInclude, Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetContextDirFilter: %v", err)
	}

	cases := []struct {
		name        string
		machine     string
		cwd         string
		wantExclude bool
	}{
		{"nested child under included parent", "mac", "/Users/dev/work/persona/server/internal", false},
		{"symlink HomeReal nested child", "mac", "/Volumes/Data/Users/dev/work/persona/web", false},
		{"exclude overrides nested child", "mac", "/Users/dev/work/persona/vendor/pkg", true},
		{"disabled include rule ignored", "mac", "/Users/dev/work/disabled/app", true},
		{"global folder name glob matches anywhere", "linux", "/tmp/my-allowed-glob-repo/sub", false},
		{"machine-scoped mac rule does not include on linux", "linux", "/home/dev/work/persona", true},
		{"machine-scoped linux absolute glob matches", "linux", "/srv/projects/alpha/cmd", false},
		{"empty cwd excluded when active includes exist", "mac", "", true},
	}
	for _, tc := range cases {
		got := s.excludedByContextDirFilter(ctx, tc.machine, proto.Session{SessionID: "s-edge", Cwd: tc.cwd})
		if got != tc.wantExclude {
			t.Errorf("%s (%s %q): excluded=%v, want %v", tc.name, tc.machine, tc.cwd, got, tc.wantExclude)
		}
	}

	// Concurrent reads and writes must stay race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_ = s.excludedByContextDirFilter(ctx, "mac", proto.Session{SessionID: "s-race", Cwd: "/Users/dev/work/persona"})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			mode := ContextDirModeWhitelist
			if j%2 == 1 {
				mode = ContextDirModeAll
			}
			_, _ = s.SetContextDirFilter(ctx, ContextDirFilter{
				Mode: mode,
				Rules: []ContextDirRule{
					{MachineID: "*", Pattern: "~/work/*", Action: ContextDirActionInclude, Enabled: true},
				},
			})
		}
	}()
	wg.Wait()
}
