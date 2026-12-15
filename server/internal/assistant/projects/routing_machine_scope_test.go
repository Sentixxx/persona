package projects

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// capturingRoutingModel records the system prompt and user payload of every call.
type capturingRoutingModel struct {
	reply   string
	calls   int
	systems []string
	inputs  []string
}

func (m *capturingRoutingModel) JSON(_ context.Context, system, user string, out any) error {
	m.calls++
	m.systems = append(m.systems, system)
	m.inputs = append(m.inputs, user)
	return json.Unmarshal([]byte(m.reply), out)
}

func TestRoutingFolderScopesKeepMachine(t *testing.T) {
	rules := []SessionRouteRule{
		{MachineID: "local", Pattern: "~/wksp", Enabled: true},
		{MachineID: "devbox", Pattern: "~/wksp", Enabled: true},
		{MachineID: "local", Pattern: "~/wksp", Enabled: true},
		{MachineID: "", Pattern: "/srv/shared", Enabled: true},
		{MachineID: "local", Pattern: "~/disabled", Enabled: false},
	}
	got := routingFolderScopes(rules)
	want := []RoutingFolder{{MachineID: "local", Pattern: "~/wksp"}, {MachineID: "devbox", Pattern: "~/wksp"}, {MachineID: "*", Pattern: "/srv/shared"}}
	if len(got) != len(want) {
		t.Fatalf("scopes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scopes = %+v, want %+v", got, want)
		}
	}
	if patterns := routingFolderPatterns(rules); len(patterns) != 2 || patterns[0] != "~/wksp" || patterns[1] != "/srv/shared" {
		t.Fatalf("wire patterns = %v", patterns)
	}
	legacy := routingProjectFolderScopes(RoutingProject{MachineID: "local", Folders: []string{"~/a"}})
	if len(legacy) != 1 || legacy[0] != (RoutingFolder{MachineID: "local", Pattern: "~/a"}) {
		t.Fatalf("legacy scopes = %+v", legacy)
	}
}

// A folder rule bound to one machine must never make the triage model believe
// the same path on another machine belongs to that project.
func TestTriageFolderMatchIsMachineScoped(t *testing.T) {
	ctx := t.Context()
	c, _ := newTestProjectsComponent(t, nil)
	now := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	masters := []routedLeaderSummary{
		{ID: "lead-core", Name: "Core", ProjectName: "core", Folders: []string{"~/wksp", "~/core"},
			FolderScopes: []RoutingFolder{{MachineID: "local", Pattern: "~/wksp"}, {MachineID: "local", Pattern: "~/core"}}},
		{ID: "lead-app", Name: "App", ProjectName: "app"},
	}
	sess := proto.Session{SessionID: "s1", Title: "Ship app build", Cwd: "/home/dev/wksp", UpdatedAt: now}
	decode := func(t *testing.T, raw string) sessionRoutingTriageInput {
		t.Helper()
		var in sessionRoutingTriageInput
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	m := &capturingRoutingModel{reply: `{"direction_id":"","category":"ops","urgency":"normal","action":"silent"}`}

	// On another machine the local-only folders are omitted and folder_match is false.
	remote := c.triageFolderMatcherFor(ctx, "devbox@core-devbox", "/home/dev", "/home/dev", sess.Cwd)
	if _, err := classifySessionRoutingDetailed(ctx, m, "English", "", "", "", "devbox@core-devbox", sess, "", masters, remote, now); err != nil {
		t.Fatal(err)
	}
	in := decode(t, m.inputs[0])
	if len(in.Masters) != 2 || in.Masters[0].FolderMatch || len(in.Masters[0].FoldersOnSessionMachine) != 0 {
		t.Fatalf("cross-machine folder leaked into triage: %s", m.inputs[0])
	}
	if strings.Contains(m.inputs[0], "~/wksp") {
		t.Fatalf("a folder scoped to another machine reached the model: %s", m.inputs[0])
	}

	// On the folder's own machine the match is computed deterministically.
	local := c.triageFolderMatcherFor(ctx, "local", "/home/dev", "/home/dev", sess.Cwd)
	if _, err := classifySessionRoutingDetailed(ctx, m, "English", "", "", "", "local", sess, "", masters, local, now); err != nil {
		t.Fatal(err)
	}
	in = decode(t, m.inputs[1])
	if !in.Masters[0].FolderMatch || len(in.Masters[0].FoldersOnSessionMachine) != 2 || in.Masters[1].FolderMatch {
		t.Fatalf("local folder match missing: %s", m.inputs[1])
	}

	// A different directory on the same machine lists the folders but does not match.
	other := sess
	other.Cwd = "/home/dev/elsewhere"
	if _, err := classifySessionRoutingDetailed(ctx, m, "English", "", "", "", "local", other, "", masters,
		c.triageFolderMatcherFor(ctx, "local", "/home/dev", "/home/dev", other.Cwd), now); err != nil {
		t.Fatal(err)
	}
	if in = decode(t, m.inputs[2]); in.Masters[0].FolderMatch {
		t.Fatalf("unrelated cwd matched: %s", m.inputs[2])
	}

	system := m.systems[0]
	for _, want := range []string{
		"folder_match is the only evidence of folder ownership",
		"Never infer folder ownership across machines",
		"session.machine_id is an opaque machine identifier",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("triage prompt lacks %q:\n%s", want, system)
		}
	}
}

func TestTriagePreAssignedReusesStableRoutes(t *testing.T) {
	sess := proto.Session{SessionID: "s1", Cwd: "/home/dev/wksp"}
	ctxKey := triageRouteContext("devbox", sess.Cwd)
	triaged := func(dir, routeContext string, general bool) SessionRouteResolution {
		return SessionRouteResolution{Source: RouteSourceTriage, DirectionID: dir, IsGeneralMaster: general,
			Classification: &SessionTriageClassification{DirectionID: dir, RouteContext: routeContext}}
	}
	cases := []struct {
		name string
		res  SessionRouteResolution
		sess proto.Session
		want string
	}{
		{"deterministic rule is echoed", SessionRouteResolution{Source: RouteSourceRule, DirectionID: "lead-a"}, sess, "lead-a"},
		{"suggested project is echoed", SessionRouteResolution{Source: RouteSourceProjectSuggested, DirectionID: "lead-b"}, sess, "lead-b"},
		{"valid cached triage is reused", triaged("lead-a", ctxKey, false), sess, "lead-a"},
		{"legacy cache without context is re-judged once", triaged("lead-a", "", false), sess, ""},
		{"changed cwd is re-judged", triaged("lead-a", ctxKey, false), proto.Session{SessionID: "s1", Cwd: "/home/dev/other"}, ""},
		{"general master fallback stays open", triaged("lead-general", ctxKey, true), sess, ""},
	}
	for _, tc := range cases {
		if got := triagePreAssigned(tc.res, "devbox", tc.sess); got != tc.want {
			t.Errorf("%s: preAssigned = %q, want %q", tc.name, got, tc.want)
		}
	}
	// A stable route reaches the model as already assigned: no candidate masters, and
	// a different direction in the reply cannot move the session.
	m := &capturingRoutingModel{reply: `{"direction_id":"lead-b","category":"ops","urgency":"normal","action":"notify_master"}`}
	masters := []routedLeaderSummary{{ID: "lead-a"}, {ID: "lead-b"}}
	rec, err := classifySessionRoutingWith(t.Context(), m, "English", "devbox", sess, "lead-a", masters, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec.DirectionID != "lead-a" || strings.Contains(m.inputs[0], `"masters"`) || rec.RouteContext != ctxKey {
		t.Fatalf("stable route reopened: %+v input=%s", rec, m.inputs[0])
	}
}

func TestSnapshotSuggestedProjectGuards(t *testing.T) {
	snap := &SessionRoutingSnapshot{
		cfg:           SessionRoutingConfig{GeneralMasterID: "lead-general"},
		projectByLead: map[string]RoutingProject{"lead-core": {ID: "core", MasterID: "lead-core"}},
		routingProjects: map[assistantwire.ProjectID]assistantwire.ProjectRecord{
			"app": {ProjectSpec: assistantwire.ProjectSpec{ID: "app", Name: "App", Status: "active", MasterDirectionID: "lead-app"}},
		},
	}
	if !snap.otherProjectMaster("lead-core", "lead-app") {
		t.Fatal("another project's master must be refused")
	}
	for _, dir := range []string{"lead-app", "lead-general", "lead-unknown", ""} {
		if snap.otherProjectMaster(dir, "lead-app") {
			t.Fatalf("%q wrongly treated as another project master", dir)
		}
	}
	a := assistantwire.ProjectAssignment{ProjectID: "app", State: "suggested", Source: "model", Confidence: 0.72}
	if !suggestionRoutes(a, 0.45) {
		t.Fatal("a confident suggestion must route")
	}
	low, locked, assigned := a, a, a
	low.Confidence = 0.3
	locked.Locked = true
	assigned.State = "assigned"
	for _, b := range []assistantwire.ProjectAssignment{low, locked, assigned} {
		if suggestionRoutes(b, 0.45) {
			t.Fatalf("suggestion %+v must not route", b)
		}
	}
}

func TestProjectModelCandidateFoldersKeepMachine(t *testing.T) {
	c, _ := newTestProjectsComponent(t, nil)
	p := projectSortPass{service: c}
	p.set.Rules = []assistantwire.ProjectRule{
		{ProjectID: "core", Enabled: true, Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "local", Pattern: "~/wksp"}}}},
		{ProjectID: "core", Enabled: false, Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "local", Pattern: "~/off"}}}},
		{ProjectID: "app", Enabled: true, Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "devbox", Pattern: "~/wksp"}}}},
	}
	project := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "core", Name: "Core"}}
	project.Signals.Folders = []assistantwire.ProjectFolder{{MachineID: "local", Pattern: "~/core"}, {MachineID: "local", Pattern: "~/wksp"}}
	got := p.projectModelFolders(project)
	want := []projectModelFolder{{MachineID: "local", Pattern: "~/core"}, {MachineID: "local", Pattern: "~/wksp"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("folders = %+v, want %+v", got, want)
	}
	raw, _ := json.Marshal(projectModelCandidate{ProjectID: "core", Name: "Core", Folders: got})
	if !strings.Contains(string(raw), `"folders":[{"machine_id":"local","pattern":"~/core"}`) {
		t.Fatalf("candidate JSON lacks machine-scoped folders: %s", raw)
	}
}

// The route context is stored in a jsonb setting: it must hold no U+0000 (SQLSTATE 22P05, and the settings writer
// strips it, so a NUL fingerprint never matched its stored copy), must survive a JSON round trip unchanged, and a
// legacy v1 value with or without its NULs is judged once more.
func TestTriageRouteContextIsJSONBSafe(t *testing.T) {
	key := triageRouteContext(" devbox ", "/home/dev/a|b")
	if strings.ContainsRune(key, 0) || strings.Contains(key, `\u0000`) {
		t.Fatalf("route context carries a NUL: %q", key)
	}
	raw, err := json.Marshal(SessionTriageClassification{DirectionID: "lead-a", RouteContext: key})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `\u0000`) {
		t.Fatalf("stored classification carries a NUL escape: %s", raw)
	}
	var back SessionTriageClassification
	if err := json.Unmarshal(raw, &back); err != nil || back.RouteContext != key {
		t.Fatalf("round trip changed the route context: %q -> %q (%v)", key, back.RouteContext, err)
	}
	if triageRouteContext("devbox", "/home/dev/a|b") != key {
		t.Fatal("the route context is not trimmed consistently")
	}
	if triageRouteContext("dev|box", "x") == triageRouteContext("dev", "box|x") {
		t.Fatal("a separator inside the machine or cwd made two contexts collide")
	}
	sess := proto.Session{SessionID: "s1", Cwd: "/home/dev/wksp"}
	for _, legacy := range []string{"v1\x00devbox\x00/home/dev/wksp", "v1devbox/home/dev/wksp"} {
		res := SessionRouteResolution{Source: RouteSourceTriage, DirectionID: "lead-a",
			Classification: &SessionTriageClassification{DirectionID: "lead-a", RouteContext: legacy}}
		if got := triagePreAssigned(res, "devbox", sess); got != "" {
			t.Fatalf("legacy context %q was reused instead of judged once more", legacy)
		}
	}
}
