package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleswire"
)

type projectScope struct {
	kind roleswire.ScopeKind
	id   roleswire.ScopeID
}

type projectRolesClient struct {
	calls    []string
	spaces   []roleswire.OrgSpaceSpec
	roots    []roleswire.RoleSpec
	retired  []projectScope
	spaceErr error
}

func (r *projectRolesClient) EnsureOrgSpace(_ context.Context, spec roleswire.OrgSpaceSpec) error {
	r.calls = append(r.calls, "space")
	r.spaces = append(r.spaces, spec)
	return r.spaceErr
}

func (r *projectRolesClient) EnsureRootRole(_ context.Context, spec roleswire.RoleSpec) error {
	r.calls = append(r.calls, "root")
	r.roots = append(r.roots, spec)
	return nil
}

func (*projectRolesClient) ListRolesByScope(context.Context, roleswire.ScopeKind, roleswire.ScopeID) ([]roleswire.RoleRecord, error) {
	return nil, nil
}

func (r *projectRolesClient) RetireScopeRoles(_ context.Context, kind roleswire.ScopeKind, id roleswire.ScopeID) error {
	r.calls = append(r.calls, "retire")
	r.retired = append(r.retired, projectScope{kind: kind, id: id})
	return nil
}

func projectRolesMux(t *testing.T, roles roleswire.ScopeClient) *http.ServeMux {
	t.Helper()
	h := newMemProjectHost(t)
	h.roles = roles
	h.noAutoStart = true
	_, mux := newTestProjectsComponent(t, h)
	return mux
}

func projectRoleRequest(t *testing.T, mux *http.ServeMux, method, path, body string, status int) assistantwire.ProjectRecord {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/projects"+path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	var p assistantwire.ProjectRecord
	if status < 300 {
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestProjectRolesOnCreateUpdateAndArchive(t *testing.T) {
	roles := &projectRolesClient{}
	mux := projectRolesMux(t, roles)
	created := projectRoleRequest(t, mux, http.MethodPost, "",
		`{"id":"work","name":"Work","manager_settings":{"cwd":"~/work"}}`, http.StatusCreated)
	updated := projectRoleRequest(t, mux, http.MethodPut, "/work",
		`{"revision":1,"name":"Updated","status":"active","manager_settings":{"cwd":"~/updated"}}`, http.StatusOK)
	projectRoleRequest(t, mux, http.MethodPost, "/work/archive", `{"revision":2}`, http.StatusOK)

	if want := []string{"space", "root", "space", "root", "retire"}; !slices.Equal(roles.calls, want) {
		t.Fatalf("role calls = %v, want %v", roles.calls, want)
	}
	for i, p := range []assistantwire.ProjectRecord{created, updated} {
		gotSpace := roles.spaces[i]
		anchor, err := nodegraphwire.ParseNodeID(gotSpace.ExternalScopeRef)
		if err != nil || anchor.Kind != nodegraphwire.KindSession ||
			string(proto.SessionEntityRef(string(anchor.Scope), string(anchor.Entity))) != p.NodeKey {
			t.Fatalf("space anchor %q does not identify project node %q", gotSpace.ExternalScopeRef, p.NodeKey)
		}
		wantSpace := roleswire.OrgSpaceSpec{
			ScopeKind: "project", ScopeID: "work", Name: p.Name, Topology: roleswire.TopologyHierarchy,
			CoordinatorRoleID: roleswire.RoleID(roleswire.RoleNodeID("work", "project-manager").String()),
			ExternalScopeRef:  anchor.String(),
		}
		if gotSpace != wantSpace {
			t.Errorf("space = %+v, want %+v", gotSpace, wantSpace)
		}
		wantRoot := roleswire.RoleSpec{
			ScopeKind: "project", ScopeID: "work", Slug: "project-manager", Name: p.Name + " Manager",
			Archetype: "manager", Residency: roleswire.RoleResidencyResident, Status: roleswire.RoleStatusActive,
			LaunchSettings: p.ManagerSettings, LockedRoot: true,
			SpaceID:      roleswire.SpaceID(roleswire.OrgSpaceNodeID("project", "work").String()),
			Capabilities: roleswire.RoleCapabilities{CanSpawn: true, CanDelegate: true, AllowWrite: true, AllowOutbound: true},
		}
		if got := roles.roots[i]; !reflect.DeepEqual(got, wantRoot) {
			t.Errorf("root = %+v, want %+v", got, wantRoot)
		}
	}
	if want := []projectScope{{kind: "project", id: "work"}}; !slices.Equal(roles.retired, want) {
		t.Errorf("retired scopes = %v, want %v", roles.retired, want)
	}
}

func TestProjectRolesOnMerge(t *testing.T) {
	roles := &projectRolesClient{}
	mux := projectRolesMux(t, roles)
	projectRoleRequest(t, mux, http.MethodPost, "", `{"id":"source","name":"Source"}`, http.StatusCreated)
	projectRoleRequest(t, mux, http.MethodPost, "", `{"id":"target","name":"Target"}`, http.StatusCreated)
	projectRoleRequest(t, mux, http.MethodPut, "/source",
		`{"revision":1,"name":"Source","status":"merged","merged_into":"target"}`, http.StatusOK)
	if want := []projectScope{{kind: "project", id: "source"}}; !slices.Equal(roles.retired, want) {
		t.Errorf("retired scopes = %v, want %v", roles.retired, want)
	}
}

func TestProjectWritesWithoutRoles(t *testing.T) {
	mux := projectRolesMux(t, nil)
	projectRoleRequest(t, mux, http.MethodPost, "", `{"id":"work","name":"Work"}`, http.StatusCreated)
	projectRoleRequest(t, mux, http.MethodPut, "/work",
		`{"revision":1,"name":"Updated","status":"active"}`, http.StatusOK)
	projectRoleRequest(t, mux, http.MethodPost, "/work/archive", "", http.StatusOK)
}

func TestProjectManagerOpenRetriesRoleSync(t *testing.T) {
	roles := &projectRolesClient{spaceErr: errors.New("graph unavailable")}
	mux := projectRolesMux(t, roles)
	projectRoleRequest(t, mux, http.MethodPost, "", `{"id":"work","name":"Work"}`, http.StatusCreated)
	roles.spaceErr = nil
	// The project has no execution device. Opening its manager still retries the graph sync.
	projectRoleRequest(t, mux, http.MethodPost, "/work/manager/open", "", http.StatusConflict)
	if want := []string{"space", "space", "root"}; !slices.Equal(roles.calls, want) {
		t.Errorf("role calls = %v, want %v", roles.calls, want)
	}
}
