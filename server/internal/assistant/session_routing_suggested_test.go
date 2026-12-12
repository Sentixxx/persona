package assistant

import (
	"testing"
	"time"

	projectscomp "github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

// A confident suggested project routes a session to that project's master, and a
// cached triage verdict naming another project's master can no longer override it.
func TestSuggestedProjectOutranksCrossProjectTriage(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	st := &memStore{}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"core-lead", "app-lead"} })
	at := time.Now().UTC()
	for _, p := range []assistantwire.ProjectSpec{
		{ID: "core", Name: "Core", Status: "active", MasterDirectionID: "core-lead"},
		{ID: "app", Name: "App", Status: "active", MasterDirectionID: "app-lead"},
	} {
		if _, err := s.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: p, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetSessionRoutingConfig(ctx, projectscomp.SessionRoutingConfig{Enabled: true, AutoTriage: true}); err != nil {
		t.Fatal(err)
	}
	triage := map[string]projectscomp.SessionTriageClassification{}
	for _, id := range []string{"suggested", "weak", "plain"} {
		triage[runtimeListID("devbox", id)] = projectscomp.SessionTriageClassification{
			MachineID: "devbox", SessionID: id, DirectionID: "core-lead", Category: projectscomp.TriageCategoryOps,
			Urgency: projectscomp.TriageUrgencyNormal, Action: projectscomp.TriageActionNotifyMaster,
			Reason: "Session runs in ~/wksp, a core folder", Source: projectscomp.RouteSourceTriage, TurnAt: at, At: at,
		}
	}
	if err := st.PutSetting(ctx, "assistant.session_routing_triage", triage); err != nil {
		t.Fatal(err)
	}
	suggest := func(session string, confidence float64) {
		t.Helper()
		subject := testProjectSubject(t, "session", runtimeListID("devbox", session))
		filing := subject.Filing(assistantwire.ProjectAssignment{ProjectID: "app", State: "suggested", Source: "model",
			Confidence: confidence, Reason: "app work", UpdatedAt: at})
		if _, err := s.projectStore().AssignProject(ctx, filing, "model", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	suggest("suggested", 0.72)
	suggest("weak", 0.2)
	s.invalidateSessionRouting()

	route := func(session string) projectscomp.SessionRouteResolution {
		return s.ResolveSessionRoute(ctx, "devbox", proto.Session{MachineID: "devbox", SessionID: session, Cwd: "/home/dev/wksp"})
	}
	if got := route("suggested"); got.Source != projectscomp.RouteSourceProjectSuggested || got.DirectionID != "app-lead" || got.ProjectID != "app" {
		t.Fatalf("suggested project lost to triage: %+v", got)
	}
	// Below suggest_threshold a suggestion does not route; the cached verdict still applies.
	if got := route("weak"); got.Source != projectscomp.RouteSourceTriage || got.DirectionID != "core-lead" {
		t.Fatalf("weak suggestion changed routing: %+v", got)
	}
	if got := route("plain"); got.Source != projectscomp.RouteSourceTriage || got.DirectionID != "core-lead" {
		t.Fatalf("unsorted session lost its triage route: %+v", got)
	}
}
