package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleshost"
	"github.com/nwverse/persona/server/internal/roleswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRolesDisabled(t *testing.T) {
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t), ModulesOff: []string{roleshost.ModuleID}})
	if s.roles != nil || s.RolesScopeClient() != nil {
		t.Fatal("roles is available with the module switched off")
	}
	ctx := context.Background()
	if got := s.withRoleContext(ctx, "box", "review", "snapshot"); got != "snapshot" {
		t.Fatalf("snapshot with roles disabled = %q", got)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/roles", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled role route status = %d", w.Code)
	}
}

func TestRolesLayerContext(t *testing.T) {
	if roleshost.InBuild() {
		t.Skip("run with the roles provider omitted to exercise an injected layer")
	}
	// Provide is process-wide. Keep the fake out of other assistant tests.
	const child = "PERSONA_TEST_ROLES_LAYER"
	if os.Getenv(child) == "" {
		path, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(path, "-test.run=^TestRolesLayerContext$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("test roles provider: %v\n%s", err, out)
		}
		return
	}
	roleshost.Provide(roleshost.ModuleID, func(h roleshost.Host) roleshost.Layer {
		if h.Graph() == nil {
			t.Fatal("the roles provider received no graph")
		}
		return testRolesLayer{host: h, t: t}
	})

	ctx := context.Background()
	book := exampleRulebook()
	book.Audience = assistantwire.RulebookAudience{Roles: []string{"role:review"}, Project: "alpha", InjectSnapshot: true}
	book.SnapshotMaxBytes = 1
	personal := exampleRule("personal", "safety", "personal", 99, "Personal rule.")
	personal.Scope.Personal = true
	store := &entriesMemStore{
		infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}},
		entries: []proto.AssistantEntry{
			exampleRule("hard", "safety", "hard", 95, "Require a second review."),
			exampleRule("soft", "style", "soft", 10, "Use the preferred style."),
			personal,
		},
	}
	if err := store.PutSetting(ctx, settingsKey, Settings{Rulebooks: []assistantwire.RulebookConfig{book}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return store }, Logf: testLogf(t)})
	got := s.Context(ctx, ContextParams{MachineID: "box", SessionID: "review"}).Text
	_, section, hasRole := strings.Cut(got, "<role-context>")
	if !hasRole {
		t.Fatalf("role context missing from %q", got)
	}
	section, _, closed := strings.Cut(section, "</role-context>")
	if !closed || !strings.Contains(section, "Require a second review.") ||
		strings.Contains(section, "Use the preferred style.") || strings.Contains(section, "Personal rule.") {
		t.Fatalf("role rulebook context = %q", section)
	}
	got = s.Context(ctx, ContextParams{MachineID: "box", SessionID: "other"}).Text
	if strings.Contains(got, "<role-context>") {
		t.Fatalf("unbound conversation got role context: %q", got)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/roles", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("enabled role route status = %d", w.Code)
	}
}

type testRolesLayer struct {
	host roleshost.Host
	t    *testing.T
}

func (testRolesLayer) Routes(handle func(string, http.HandlerFunc)) {
	handle(roleswire.RouteRoleList, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}
func (testRolesLayer) ScopeClient() roleswire.ScopeClient       { return nil }
func (testRolesLayer) Constraints() []roleshost.GraphConstraint { return nil }
func (testRolesLayer) Subscribers() []roleshost.GraphSubscriber { return nil }
func (testRolesLayer) Decorators() []roleshost.NodeDecorator    { return nil }

func (l testRolesLayer) ContextSection(ctx context.Context, machine, session string) (string, bool) {
	if machine != "box" || session != "review" {
		return "", false
	}
	books, err := l.host.RulebooksForRole(ctx, []string{"review"}, "alpha")
	if err != nil {
		l.t.Fatal(err)
	}
	return "<role-context>\n" + books + "\n</role-context>", true
}

func TestRulebookForRole(t *testing.T) {
	audience := assistantwire.RulebookAudience{Roles: []string{"leader:review", "role:writer", "role:"}, Project: "alpha"}
	if !rulebookForRole(audience, []string{"review", "writer"}, "alpha") {
		t.Fatal("the role audience did not match writer")
	}
	if rulebookForRole(audience, []string{"review", ""}, "alpha") {
		t.Fatal("the role audience matched a leader or an empty role")
	}
	if rulebookForRole(audience, []string{"writer"}, "beta") {
		t.Fatal("the role audience matched a different project")
	}
}

func TestRoleLaunchRegistersPolicyBeforeNodeStart(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	h := rolesHost{s: s}
	var registered string
	f.mu.Lock()
	f.onAssistantSend = func(_ *fakeHub, params map[string]any) {
		if params["permission_mode"] != proto.ModePlan || params[assistantwire.PermissionModeExplicitParam] != true {
			t.Errorf("role launched without explicit plan permissions: %v", params)
		}
		registered, _ = params["new_session_id"].(string)
		node, err := s.sessionTreeStore().SessionTreeGet(ctx, "server", registered)
		if err != nil || node == nil {
			t.Errorf("role policy missing before node startup: %v", err)
			return
		}
		if node.Policy.AllowWrite || node.Policy.AllowOutbound || node.Policy.MaxDepth != 2 ||
			node.Policy.MaxActiveChildren != 1 || node.Policy.MaxTreeActive != 4 ||
			node.Workspace.Mode != proto.WorkspaceModeSharedRO || node.Workspace.AutoCommit ||
			node.Workspace.Path != "/shared" || !node.Resident {
			t.Errorf("registered role session = %+v", node)
		}
	}
	f.assistantAnswer = func(params map[string]any) map[string]any {
		return map[string]any{"permission_mode": params["permission_mode"]}
	}
	f.mu.Unlock()
	spec := roleswire.RoleSpec{
		Slug: "reviewer", Name: "Reviewer", Residency: roleswire.RoleResidencyResident,
		WorkspaceMode:  string(proto.WorkspaceModeSharedRO),
		LaunchSettings: &assistantwire.LeaderSettings{MachineID: "server", Cwd: "/shared"},
		Capabilities:   roleswire.RoleCapabilities{CanSpawn: true, AllowWrite: true, AllowOutbound: true, MaxActiveChildren: 2},
		PolicyCeiling:  &roleswire.RolePolicyCeiling{AllowWrite: true, MaxDepth: 2, MaxActiveChildren: 1, MaxTreeActive: 4},
	}
	machine, session, err := h.StartRoleConversation(ctx, spec)
	if err != nil || session == "" || session != registered || machine != "server" {
		t.Fatalf("role launch = %q/%q, %v; registered session = %q", machine, session, err, registered)
	}
	caller := outboundgate.NewCaller(machine, session)
	if err := s.outboundGate().CheckPolicy(ctx, caller, "send"); !errors.Is(err, outboundgate.ErrDenied) {
		t.Fatalf("outbound gate accepted the role's send: %v", err)
	}
	id := nodegraphwire.SessionNodeID(machine, session)
	for _, resident := range []bool{true, false, true} {
		if err := h.SyncRoleSessionResidency(ctx, machine, session, resident); err != nil {
			t.Fatal(err)
		}
		graph, err := s.nodeGraph().GetNode(ctx, id)
		if err != nil || graph == nil || (graph.Labels[roleswire.LabelResident] == "true") != resident {
			t.Fatalf("resident label for %v = %+v, %v", resident, graph, err)
		}
	}
}

func TestRolePUTUpdatesLiveSessionPolicy(t *testing.T) {
	if !roleshost.InBuild() {
		t.Skip("Roles is absent from this build")
	}
	f := newFakeHub().withMachine()
	f.assistantAnswer = func(params map[string]any) map[string]any {
		return map[string]any{"permission_mode": params["permission_mode"]}
	}
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	call := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(string(data)))
		r.Header.Set(RoleHeader, roleFull)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	spec := roleswire.RoleSpec{
		ScopeKind: roleswire.ScopeKindProject, ScopeID: "alpha", Slug: "reviewer", Name: "Reviewer",
		Residency: roleswire.RoleResidencyResident, Status: roleswire.RoleStatusActive,
		LaunchSettings: &assistantwire.LeaderSettings{MachineID: "server", Cwd: "/shared"},
		Capabilities:   roleswire.RoleCapabilities{CanSpawn: true, AllowOutbound: true, MaxActiveChildren: 3},
	}
	const path = "/api/v1/roles/alpha/reviewer"
	call(http.MethodPost, "/api/v1/roles", spec, http.StatusCreated)
	var opened roleswire.RoleRecord
	if err := json.Unmarshal(call(http.MethodPost, path+"/open", nil, http.StatusOK).Body.Bytes(), &opened); err != nil {
		t.Fatal(err)
	}
	machine, session := string(opened.BoundMachineID), string(opened.BoundSessionID)
	f.setSessions(machine, proto.Session{SessionID: session, State: proto.StateWorking})
	caller := outboundgate.NewCaller(machine, session)
	if err := s.outboundGate().CheckPolicy(ctx, caller, "send"); err != nil {
		t.Fatalf("initial policy denied outbound: %v", err)
	}

	spec.Residency = roleswire.RoleResidencyOnDemand
	spec.Capabilities.AllowOutbound = false
	spec.PolicyCeiling = &roleswire.RolePolicyCeiling{AllowOutbound: true, MaxDepth: 2, MaxActiveChildren: 1, MaxTreeActive: 4}
	var updated roleswire.RoleRecord
	if err := json.Unmarshal(call(http.MethodPut, path, spec, http.StatusOK).Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.BoundSessionID != opened.BoundSessionID || updated.RuntimeState != roleswire.RuntimeState(proto.StateWorking) {
		t.Fatalf("PUT changed the running session binding: %+v", updated)
	}
	want := proto.SessionTreePolicy{MaxDepth: 2, MaxActiveChildren: 1, MaxTreeActive: 4}
	if node, err := s.sessionTreeStore().SessionTreeGet(ctx, machine, session); err != nil || node == nil || node.Resident || node.Policy != want || node.Workspace.Path != "/shared" {
		t.Fatalf("bound session after PUT = %+v, %v", node, err)
	}
	if err := s.outboundGate().CheckPolicy(ctx, caller, "send"); !errors.Is(err, outboundgate.ErrDenied) {
		t.Fatalf("updated policy permitted outbound: %v", err)
	}

	spec.WorkspaceMode = string(proto.WorkspaceModeIsolatedWorktree)
	w := call(http.MethodPut, path, spec, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "isolated worktree") {
		t.Fatalf("unsupported workspace error = %s", w.Body)
	}
	spec.WorkspaceMode = ""
	spec.PolicyCeiling.MaxDepth = -1
	w = call(http.MethodPut, path, spec, http.StatusConflict)
	if !strings.Contains(w.Body.String(), "cannot update the bound session policy") {
		t.Fatalf("bound policy error = %s", w.Body)
	}
	var after roleswire.RoleRecord
	if err := json.Unmarshal(call(http.MethodGet, path, nil, http.StatusOK).Body.Bytes(), &after); err != nil || after.Revision != updated.Revision {
		t.Fatalf("rejected updates changed role: %+v, %v", after, err)
	}
}

func TestRoleSessionResidencyRegistersLegacyBinding(t *testing.T) {
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t)})
	ctx := t.Context()
	if err := (rolesHost{s: s}).SyncRoleSessionResidency(ctx, "server", "legacy", true); err != nil {
		t.Fatal(err)
	}
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, "server", "legacy")
	if err != nil || node == nil || !node.Resident || node.Policy.AllowOutbound || node.Policy.AllowWrite {
		t.Fatalf("legacy binding session node = %+v, %v", node, err)
	}
}

func TestRoleLaunchRefusesUnsupportedRestrictions(t *testing.T) {
	for _, test := range []struct {
		name, mode, launcher, want string
	}{
		{name: "isolated worktree", mode: string(proto.WorkspaceModeIsolatedWorktree), want: "isolated worktree"},
		{name: "unsupported launcher", launcher: "codex", want: "verified read-only permissions"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}
			s := New(Options{Hub: f, Logf: testLogf(t)})
			spec := roleswire.RoleSpec{Slug: "reviewer", WorkspaceMode: test.mode}
			if test.launcher != "" {
				spec.LaunchSettings = &assistantwire.LeaderSettings{MachineID: "server", Launcher: test.launcher}
			}
			_, _, err := (rolesHost{s: s}).StartRoleConversation(t.Context(), spec)
			if err == nil || !strings.Contains(err.Error(), test.want) || f.sent() != 0 {
				t.Fatalf("launch = %v, launches = %d; want %q before assistant.send", err, f.sent(), test.want)
			}
		})
	}
}

func TestRoleSessionAvailability(t *testing.T) {
	const machine, session = "server", "bound"
	missing := &rpc.Error{Code: "not_found", Data: json.RawMessage(`{"reason":"unknown_session"}`)}
	deleted := proto.Session{MachineID: machine, SessionID: session, Status: proto.StatusOffline}
	deleted.SetDeleted(true)
	for _, test := range []struct {
		name                     string
		row                      proto.Session
		offline, hibernated      bool
		inventoryError, probeErr error
		want                     roleswire.SessionAvailability
	}{
		{name: "live", row: proto.Session{SessionID: session, State: proto.StateIdle}, want: roleswire.SessionLive},
		{name: "machine offline", offline: true, probeErr: missing, want: roleswire.SessionUnavailable},
		{name: "inventory unavailable", inventoryError: errors.New("inventory unavailable"), probeErr: missing, want: roleswire.SessionUnavailable},
		{name: "hibernated", hibernated: true, probeErr: missing, want: roleswire.SessionUnavailable},
		{name: "offline session", row: proto.Session{SessionID: session, State: proto.StateOffline}, want: roleswire.SessionUnavailable},
		{name: "stopped", row: proto.Session{SessionID: session, Status: proto.StatusInterrupted}, want: roleswire.SessionUnavailable},
		{name: "missing transcript", probeErr: &rpc.Error{Code: "not_found", Data: json.RawMessage(`{"reason":"no_transcript"}`)}, want: roleswire.SessionUnavailable},
		{name: "unconfirmed absence", probeErr: &rpc.Error{Code: "not_found"}, want: roleswire.SessionUnavailable},
		{name: "node confirmed missing", probeErr: missing, want: roleswire.SessionGone},
		{name: "deleted row", row: deleted, want: roleswire.SessionGone},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.devices = []Device{{ID: machine, Online: !test.offline, Reachable: !test.offline}}
			f.nodes = map[string]nodeAnswer{
				DeviceSessionGet: func(string, json.RawMessage) (any, error) {
					return map[string]any{"session": test.row, "ok": test.row.SessionID != ""}, test.inventoryError
				},
				"session.info": func(string, json.RawMessage) (any, error) { return nil, test.probeErr },
			}
			s := New(Options{Hub: f, Logf: testLogf(t)})
			if test.hibernated {
				putTestTreeNode(s, proto.SessionTreeNode{MachineID: machine, SessionID: session, Hibernated: true})
			}
			state, availability := (rolesHost{s: s}).LiveSessionState(t.Context(), machine, session)
			if availability != test.want {
				t.Fatalf("session availability = %q (%q), want %q", availability, state, test.want)
			}
		})
	}
}
