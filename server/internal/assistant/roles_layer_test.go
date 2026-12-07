package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleshost"
	"github.com/nwverse/persona/server/internal/roleswire"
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
