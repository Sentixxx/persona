package roles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

const rolesURL = "/api/v1/roles"

func TestRoleCRUD(t *testing.T) {
	f := newFixture(t)
	spec := exampleRole("builder")
	spec.Residency = roleswire.RoleResidencyResident
	out := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPost, rolesURL, spec, http.StatusCreated))
	id := roleID(spec.Slug)
	space := roleswire.OrgSpaceNodeID("project", "alpha")
	if out.ID != roleswire.RoleID(id.String()) || out.Spec.SpaceID != roleswire.SpaceID(space.String()) || out.Revision != 1 || out.CreatedAt.IsZero() {
		t.Fatalf("created role = %+v", out)
	}
	node := f.graph.nodes[id]
	for key, want := range map[string]string{
		roleswire.LabelScopeKind: "project", roleswire.LabelScopeID: "alpha", roleswire.LabelSlug: spec.Slug,
		roleswire.LabelStatus: "active", roleswire.LabelTopology: "hierarchy", roleswire.LabelResidency: "resident", roleswire.LabelResident: "true",
	} {
		if got := node.Labels[key]; got != want {
			t.Errorf("label %q = %q, want %q", key, got, want)
		}
	}
	f.assertTarget(id, roleswire.ConnRoleInSpace, space)

	spec.Name = "Build coordinator"
	conflict := decodeResponse[map[string]any](t, f.call(http.MethodPost, rolesURL, spec, http.StatusConflict))
	if !strings.Contains(conflict["error"].(string), "already exists") {
		t.Fatalf("duplicate role error = %v", conflict)
	}
	unchanged := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, roleURL(spec.Slug), nil, http.StatusOK))
	if unchanged.Spec.Name != out.Spec.Name || unchanged.Revision != out.Revision {
		t.Fatalf("duplicate create changed the role: %+v", unchanged)
	}
	f.call(http.MethodPut, roleURL(spec.Slug), spec, http.StatusOK)
	got := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, roleURL(spec.Slug), nil, http.StatusOK))
	if got.Spec.Name != spec.Name || got.Revision != out.Revision+1 || !got.CreatedAt.Equal(out.CreatedAt) {
		t.Fatalf("updated role = %+v", got)
	}

	f.create("lead", "")
	f.create("peer", "")
	spec.ReportsTo = "lead"
	spec.Residency = roleswire.RoleResidencyOnDemand
	spec.ScopeKind, spec.ScopeID, spec.Slug = "", "", ""
	f.call(http.MethodPut, roleURL("builder"), spec, http.StatusOK)
	f.assertTarget(id, roleswire.ConnRoleReportsTo, roleID("lead"))
	if _, resident := f.graph.nodes[id].Labels[roleswire.LabelResident]; resident {
		t.Fatal("on-demand role retained its resident label")
	}
	spec.ReportsTo = "peer"
	f.call(http.MethodPut, roleURL("builder"), spec, http.StatusOK)
	f.assertTarget(id, roleswire.ConnRoleReportsTo, roleID("peer"))
	spec.ReportsTo = ""
	f.call(http.MethodPut, roleURL("builder"), spec, http.StatusOK)
	f.assertTarget(id, roleswire.ConnRoleReportsTo, nodegraphwire.NodeID{})

	got = decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodDelete, roleURL("builder"), nil, http.StatusOK))
	if got.Spec.Status != roleswire.RoleStatusArchived || f.graph.nodes[id].State != "archived" {
		t.Fatalf("archived role = %+v, graph state = %s", got, f.graph.nodes[id].State)
	}
	f.call(http.MethodDelete, roleURL("builder"), nil, http.StatusOK)
	f.call(http.MethodGet, roleURL("missing"), nil, http.StatusNotFound)
}

func TestLockedRootHTTPProtection(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	anchor := nodegraphwire.ProjectNodeID("alpha")
	otherAnchor := nodegraphwire.ProjectNodeID("other")
	for _, id := range []nodegraphwire.NodeID{anchor, otherAnchor} {
		if _, err := f.graph.UpsertNode(ctx, nodegraphwire.Node{ID: id, State: nodegraphwire.StateActive}); err != nil {
			t.Fatal(err)
		}
	}
	spec := exampleRole("lead")
	spec.ReportsTo = roleswire.RoleID(anchor.String())
	if err := f.service.EnsureRootRole(ctx, spec); err != nil {
		t.Fatal(err)
	}
	path := roleURL(spec.Slug)
	f.call(http.MethodPost, rolesURL, spec, http.StatusConflict)
	spec.Name = "Project lead"
	spec.ReportsTo = ""
	got := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPut, path, spec, http.StatusOK))
	if !got.Spec.LockedRoot || got.Spec.Name != spec.Name || got.Spec.ReportsTo != roleswire.RoleID(anchor.String()) {
		t.Fatalf("locked root after edit = %+v", got.Spec)
	}
	spec.ReportsTo = roleswire.RoleID(otherAnchor.String())
	f.call(http.MethodPut, path, spec, http.StatusForbidden)
	spec.ReportsTo = ""
	spec.Status = roleswire.RoleStatusArchived
	f.call(http.MethodPut, path, spec, http.StatusForbidden)
	f.call(http.MethodDelete, path, nil, http.StatusForbidden)
	got = decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, path, nil, http.StatusOK))
	if !got.Spec.LockedRoot || got.Spec.Status != roleswire.RoleStatusActive || got.Spec.ReportsTo != roleswire.RoleID(anchor.String()) {
		t.Fatalf("forbidden writes changed locked root: %+v", got.Spec)
	}
	if err := f.service.RetireScopeRoles(ctx, spec.ScopeKind, spec.ScopeID); err != nil {
		t.Fatal(err)
	}
	got = decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, path, nil, http.StatusOK))
	if !got.Spec.LockedRoot || got.Spec.Status != roleswire.RoleStatusArchived {
		t.Fatalf("scope owner did not retire locked root: %+v", got.Spec)
	}

	unlocked := exampleRole("builder")
	unlocked.LockedRoot = true
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		path, status := rolesURL, http.StatusCreated
		if method == http.MethodPut {
			path, status = roleURL(unlocked.Slug), http.StatusOK
		}
		record := decodeResponse[roleswire.RoleRecord](t, f.call(method, path, unlocked, status))
		if record.Spec.LockedRoot {
			t.Fatalf("%s let the caller lock its role", method)
		}
	}
}

func TestRoleUpdateExpectedRevision(t *testing.T) {
	f := newFixture(t)
	spec := exampleRole("builder")
	created := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPost, rolesURL, spec, http.StatusCreated))
	path := roleURL(spec.Slug)
	update := struct {
		roleswire.RoleSpec
		ExpectedRevision int64 `json:"expected_revision"`
	}{RoleSpec: spec, ExpectedRevision: created.Revision}
	update.Name = "First edit"
	updated := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPut, path, update, http.StatusOK))
	if updated.Revision != created.Revision+1 || updated.Spec.Name != update.Name {
		t.Fatalf("updated role = %+v", updated)
	}
	update.Name = "Stale edit"
	conflict := decodeResponse[map[string]string](t, f.call(http.MethodPut, path, update, http.StatusConflict))
	if !strings.Contains(conflict["detail"], "stale role revision") {
		t.Fatalf("stale revision error = %v", conflict)
	}
	got := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, path, nil, http.StatusOK))
	if got.Revision != updated.Revision || got.Spec.Name != updated.Spec.Name {
		t.Fatalf("stale revision changed the role: %+v", got)
	}
}

func TestProjectCoordinatorSlugIsReservedAndLegacyRootReconciles(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	spec := exampleRole(roleswire.ProjectManagerRoleSlug)
	path := roleURL(spec.Slug)
	f.call(http.MethodPost, rolesURL, spec, http.StatusForbidden)
	f.call(http.MethodGet, path, nil, http.StatusNotFound)
	team := spec
	team.ScopeKind, team.ScopeID = "team", "other"
	f.call(http.MethodPost, rolesURL, team, http.StatusCreated)

	// Older managers allowed a public caller to claim this identity.
	legacy := spec
	legacy.Name, legacy.Charter, legacy.Status = "Custom manager", "Coordinate releases", roleswire.RoleStatusArchived
	if _, err := saveRole(ctx, f.graph, legacy, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.service.EnsureRootRole(ctx, spec); err != nil {
		t.Fatal(err)
	}
	got := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, path, nil, http.StatusOK))
	if got.Spec.Name != legacy.Name || got.Spec.Charter != legacy.Charter || !got.Spec.LockedRoot || got.Spec.Status != roleswire.RoleStatusActive {
		t.Fatalf("reconciled legacy root = %+v", got.Spec)
	}
	f.call(http.MethodDelete, path, nil, http.StatusForbidden)
	if err := f.service.RetireScopeRoles(ctx, spec.ScopeKind, spec.ScopeID); err != nil {
		t.Fatal(err)
	}
	got = decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, path, nil, http.StatusOK))
	if !got.Spec.LockedRoot || got.Spec.Status != roleswire.RoleStatusArchived || got.Spec.Charter != legacy.Charter {
		t.Fatalf("retired root = %+v", got.Spec)
	}
}

func TestRoleValidation(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name   string
		change func(*roleswire.RoleSpec)
	}{
		{"invalid slug", func(s *roleswire.RoleSpec) { s.Slug = "Bad slug" }},
		{"invalid scope kind", func(s *roleswire.RoleSpec) { s.ScopeKind = "Project" }},
		{"invalid scope id", func(s *roleswire.RoleSpec) { s.ScopeID = "project:alpha" }},
		{"missing name", func(s *roleswire.RoleSpec) { s.Name = " " }},
		{"invalid residency", func(s *roleswire.RoleSpec) { s.Residency = "temporary" }},
		{"invalid status", func(s *roleswire.RoleSpec) { s.Status = "" }},
		{"invalid maximum", func(s *roleswire.RoleSpec) { s.MaxInstances = -1 }},
		{"unknown superior", func(s *roleswire.RoleSpec) { s.ReportsTo = "missing" }},
		{"self reporting", func(s *roleswire.RoleSpec) { s.ReportsTo = roleswire.RoleID(roleID(s.Slug).String()) }},
		{"foreign space", func(s *roleswire.RoleSpec) { s.SpaceID = "org_space:project:beta" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := exampleRole("builder")
			tc.change(&spec)
			out := f.call(http.MethodPost, rolesURL, spec, http.StatusBadRequest)
			if body := decodeResponse[map[string]any](t, out); body["code"] == nil || body["detail"] == nil {
				t.Fatalf("error body = %v", body)
			}
		})
	}
	for _, raw := range []string{"", "null", "{", "{} {}", strings.Repeat(" ", 1<<20) + "{}"} {
		status := http.StatusBadRequest
		if len(raw) > 1<<20 {
			status = http.StatusRequestEntityTooLarge
		}
		f.raw(http.MethodPost, rolesURL, raw, status)
	}
	if len(f.graph.nodes) != 0 || len(f.graph.edges) != 0 {
		t.Fatal("invalid requests changed the graph")
	}
	f.create("builder", "")
	spec := exampleRole("renamed")
	f.call(http.MethodPut, roleURL("builder"), spec, http.StatusBadRequest)
	spec = exampleRole("builder")
	spec.ScopeKind = "team"
	f.call(http.MethodPost, rolesURL, spec, http.StatusConflict)
	f.call(http.MethodPut, roleURL("builder"), spec, http.StatusBadRequest)
}

func TestReportingConstraint(t *testing.T) {
	f := newFixture(t)
	f.create("lead", "")
	f.create("manager", "lead")
	f.create("builder", "manager")

	for _, tc := range []struct {
		from, to string
		want     string
	}{
		{"lead", "lead", "itself"},
		{"lead", "manager", "cycle"},
		{"lead", "builder", "cycle"},
		{"lead", "missing", "does not exist"},
	} {
		_, err := f.graph.PutConnection(t.Context(), nodegraphwire.Connection{
			Src: roleID(tc.from), Dst: roleID(tc.to), Kind: roleswire.ConnRoleReportsTo,
		})
		if !errors.Is(err, errInvalidRole) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("put %s -> %s = %v, want validation error containing %q", tc.from, tc.to, err, tc.want)
		}
	}
	spec := exampleRole("lead")
	spec.ReportsTo = "builder"
	f.call(http.MethodPut, roleURL("lead"), spec, http.StatusBadRequest)
	f.assertTarget(roleID("lead"), roleswire.ConnRoleReportsTo, nodegraphwire.NodeID{})

	f.call(http.MethodDelete, roleURL("manager"), nil, http.StatusOK)
	spec = exampleRole("new-role")
	spec.ReportsTo = "manager"
	f.call(http.MethodPost, rolesURL, spec, http.StatusBadRequest)
}

func TestArchiveSubscriberHandsOffDirectReports(t *testing.T) {
	for _, upsertEvents := range []bool{true, false} {
		t.Run(fmt.Sprint("upsert events ", upsertEvents), func(t *testing.T) {
			f := newFixture(t)
			f.graph.upsertEventsOnly = upsertEvents
			f.create("lead", "")
			f.create("manager", "lead")
			f.create("builder", "manager")
			f.create("tester", "manager")

			// Apply an archive directly to the graph to exercise the subscriber alone.
			manager := f.graph.nodes[roleID("manager")]
			manager.State = "archived"
			if _, err := f.graph.UpsertNode(t.Context(), manager); err != nil {
				t.Fatal(err)
			}
			for _, slug := range []string{"builder", "tester"} {
				id := roleID(slug)
				f.assertTarget(id, roleswire.ConnRoleReportsTo, roleID("lead"))
				meta, err := decodeRole(f.graph.nodes[id])
				if err != nil || meta.ReportsTo != roleswire.RoleID(roleID("lead").String()) {
					t.Fatalf("handoff metadata for %s = %+v, %v", slug, meta, err)
				}
			}
			f.call(http.MethodDelete, roleURL("lead"), nil, http.StatusOK)
			for _, slug := range []string{"manager", "builder", "tester"} {
				f.assertTarget(roleID(slug), roleswire.ConnRoleReportsTo, nodegraphwire.NodeID{})
			}
		})
	}
}

func TestOpenAndMessageReuseOrReplaceBinding(t *testing.T) {
	f := newFixture(t)
	f.create("builder", "")
	path := roleURL("builder")
	f.call(http.MethodPost, path+"/message", map[string]string{"text": " "}, http.StatusBadRequest)
	if len(f.host.launches) != 0 {
		t.Fatal("blank message woke a role")
	}
	first := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPost, path+"/open", nil, http.StatusOK))
	if first.BoundSessionKey != "machine/session-1" || first.RuntimeState != "idle" {
		t.Fatalf("first open = %+v", first)
	}
	for range 2 {
		current := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPost, path+"/open", nil, http.StatusOK))
		if current.BoundSessionKey != first.BoundSessionKey {
			t.Fatalf("reopened with binding %q, want %q", current.BoundSessionKey, first.BoundSessionKey)
		}
	}
	f.call(http.MethodPost, path+"/message", map[string]string{"text": "Check the build"}, http.StatusOK)
	if len(f.host.launches) != 1 || !slices.Equal(f.host.messages, []string{"machine/session-1: Check the build"}) {
		t.Fatalf("launches = %v, messages = %v", f.host.launches, f.host.messages)
	}

	delete(f.host.live, nodegraphwire.SessionNodeID("machine", "session-1"))
	second := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodPost, path+"/message", map[string]string{"text": "Try again"}, http.StatusOK))
	if second.BoundSessionKey != "machine/session-2" || len(f.host.launches) != 2 || f.host.messages[1] != "machine/session-2: Try again" {
		t.Fatalf("replacement role = %+v, launches = %d, messages = %v", second, len(f.host.launches), f.host.messages)
	}
	f.assertTarget(roleID("builder"), roleswire.ConnRoleBindsSession, nodegraphwire.SessionNodeID("machine", "session-2"))
	f.call(http.MethodDelete, path, nil, http.StatusOK)
	f.call(http.MethodPost, path+"/open", nil, http.StatusConflict)
	f.call(http.MethodPost, path+"/message", map[string]string{"text": "Too late"}, http.StatusConflict)
	if len(f.host.launches) != 2 || len(f.host.messages) != 2 {
		t.Fatal("archived role started a session or received a message")
	}
}

func TestUnavailableBindingSurvivesOpenAndMessage(t *testing.T) {
	f := newFixture(t)
	f.create("builder", "")
	path := roleURL("builder")
	f.call(http.MethodPost, path+"/open", nil, http.StatusOK)
	bound := nodegraphwire.SessionNodeID("machine", "session-1")
	f.host.live[bound] = roleswire.SessionUnavailable
	f.call(http.MethodPost, path+"/open", nil, http.StatusServiceUnavailable)
	f.call(http.MethodPost, path+"/message", map[string]string{"text": "Check the build"}, http.StatusServiceUnavailable)
	f.assertTarget(roleID("builder"), roleswire.ConnRoleBindsSession, bound)
	if len(f.host.launches) != 1 || len(f.host.messages) != 0 {
		t.Fatalf("unavailable binding triggered launches %v or messages %v", f.host.launches, f.host.messages)
	}
	f.host.live[bound] = roleswire.SessionLive
	f.call(http.MethodPost, path+"/message", map[string]string{"text": "Check again"}, http.StatusOK)
	if len(f.host.launches) != 1 || !slices.Equal(f.host.messages, []string{"machine/session-1: Check again"}) {
		t.Fatalf("reconnected binding triggered launches %v or messages %v", f.host.launches, f.host.messages)
	}
}

func TestBoundSessionResidencyFollowsRoleLifecycle(t *testing.T) {
	f := newFixture(t)
	spec := exampleRole("builder")
	spec.Residency = roleswire.RoleResidencyResident
	f.call(http.MethodPost, rolesURL, spec, http.StatusCreated)
	path := roleURL(spec.Slug)
	f.call(http.MethodPost, path+"/open", nil, http.StatusOK)
	first := nodegraphwire.SessionNodeID("machine", "session-1")
	if !f.host.resident[first] {
		t.Fatal("the first binding should be resident")
	}
	spec.Residency = roleswire.RoleResidencyOnDemand
	f.graph.failUpsert = roleID(spec.Slug)
	f.call(http.MethodPut, path, spec, http.StatusInternalServerError)
	if !f.host.resident[first] {
		t.Fatal("a failed role write left the original session on demand")
	}
	f.graph.failUpsert = nodegraphwire.NodeID{}
	f.call(http.MethodPut, path, spec, http.StatusOK)
	if f.host.resident[first] {
		t.Fatal("an on-demand binding is still resident")
	}
	spec.Residency = roleswire.RoleResidencyResident
	f.call(http.MethodPut, path, spec, http.StatusOK)
	if !f.host.resident[first] {
		t.Fatal("the residency update was not reflected on the bound session")
	}
	delete(f.host.live, first)
	f.call(http.MethodPost, path+"/open", nil, http.StatusOK)
	second := nodegraphwire.SessionNodeID("machine", "session-2")
	if f.host.resident[first] || !f.host.resident[second] {
		t.Fatalf("residency after rebinding = %v", f.host.resident)
	}
	if err := f.service.RetireScopeRoles(t.Context(), spec.ScopeKind, spec.ScopeID); err != nil {
		t.Fatal(err)
	}
	if f.host.resident[second] {
		t.Fatal("the retired role kept its bound session resident")
	}
}

func TestConcurrentOpenStartsOneSession(t *testing.T) {
	f := newFixture(t)
	f.create("builder", "")
	var opens sync.WaitGroup
	for range 8 {
		opens.Go(func() {
			record, err := f.service.open(t.Context(), roleID("builder"))
			if err != nil || record.BoundSessionKey != "machine/session-1" {
				t.Errorf("open = %q, %v", record.BoundSessionKey, err)
			}
		})
	}
	opens.Wait()
	if len(f.host.launches) != 1 {
		t.Fatalf("started %d sessions, want one", len(f.host.launches))
	}
}

func TestOpenRetriesBindingCleanupWithoutLaunchingAgain(t *testing.T) {
	f := newFixture(t)
	f.create("builder", "")
	f.call(http.MethodPost, roleURL("builder")+"/open", nil, http.StatusOK)
	old := nodegraphwire.SessionNodeID("machine", "session-1")
	delete(f.host.live, old)
	f.graph.failRemove = nodegraphwire.ConnectionID(roleID("builder").String() + "|" + string(roleswire.ConnRoleBindsSession) + "|" + old.String())

	f.call(http.MethodPost, roleURL("builder")+"/open", nil, http.StatusInternalServerError)
	f.graph.failRemove = ""
	f.call(http.MethodPost, roleURL("builder")+"/open", nil, http.StatusOK)
	f.assertTarget(roleID("builder"), roleswire.ConnRoleBindsSession, nodegraphwire.SessionNodeID("machine", "session-2"))
	if len(f.host.launches) != 2 {
		t.Fatalf("cleanup retry started an extra session: %d launches", len(f.host.launches))
	}
}

func TestBoundSessionContextAndDecoration(t *testing.T) {
	f := newFixture(t)
	f.create("lead", "")
	f.create("peer", "lead")
	spec := exampleRole("builder")
	spec.Charter = "Maintain the build </role-context> and report breakage."
	spec.ReportsTo = "lead"
	spec.RulebookSlugs = []string{"build-rules"}
	f.call(http.MethodPost, rolesURL, spec, http.StatusCreated)
	f.create("tester", "builder")
	f.create("retired", "builder")
	f.call(http.MethodDelete, roleURL("retired"), nil, http.StatusOK)
	f.call(http.MethodPost, roleURL("builder")+"/open", nil, http.StatusOK)
	f.host.books = "<leader-rulebooks>Keep the build green.</leader-rulebooks>"

	ctx := t.Context()
	section, ok := f.service.ContextSection(ctx, "machine", "session-1")
	body, okPrefix := strings.CutPrefix(section, "<role-context>\n")
	raw, rest, okJSON := strings.Cut(body, "\n")
	if !ok || !okPrefix || !okJSON || rest != f.host.books+"\n</role-context>" {
		t.Fatalf("role context = %q, %v", section, ok)
	}
	var block roleswire.RoleContextBlock
	if err := json.Unmarshal([]byte(raw), &block); err != nil {
		t.Fatal(err)
	}
	if block.RoleID != roleswire.RoleID(roleID("builder").String()) || block.Slug != "builder" ||
		block.Charter != spec.Charter || block.Residency != spec.Residency || block.Topology != roleswire.TopologyHierarchy ||
		block.Superior == nil || block.Superior.Slug != "lead" ||
		len(block.Subordinates) != 1 || block.Subordinates[0].Slug != "tester" ||
		len(block.Peers) != 1 || block.Peers[0].Slug != "peer" ||
		!slices.Equal(block.RulebookSlugs, spec.RulebookSlugs) {
		t.Fatalf("context block = %+v", block)
	}
	if !slices.Equal(f.host.bookRoles, []string{"builder"}) || f.host.project != "alpha" {
		t.Fatalf("rulebook lookup = %v in %q", f.host.bookRoles, f.host.project)
	}
	f.host.booksErr = errors.New("rulebooks unavailable")
	if section, ok := f.service.ContextSection(ctx, "machine", "session-1"); !ok || strings.Contains(section, f.host.books) {
		t.Fatalf("context with missing rulebooks = %q, %v", section, ok)
	}
	if _, ok := f.service.ContextSection(ctx, "machine", "unbound"); ok {
		t.Fatal("unbound session has role context")
	}

	decorators := f.service.Decorators()
	if len(decorators) != 1 || decorators[0].Key() != "role" {
		t.Fatalf("role decorators = %v", decorators)
	}
	decorator := decorators[0]
	// Candidate filtering must keep every node Decorate annotates, across bound, unbound and archived-role sessions.
	filter, ok := decorator.(NodeCandidateFilter)
	if !ok {
		t.Fatal("role decorator has no candidate filter")
	}
	padded := nodegraphwire.NodeID{Kind: nodegraphwire.KindSession, Scope: " machine ", Entity: " session-1 "}
	ids := []nodegraphwire.NodeID{nodegraphwire.SessionNodeID("machine", "unbound"), padded}
	for id := range f.graph.nodes {
		ids = append(ids, id)
	}
	candidates, err := filter.DecorateCandidates(ctx, f.graph, ids)
	if err != nil {
		t.Fatal(err)
	}
	decorated := 0
	for _, id := range ids {
		node, found := f.graph.nodes[id]
		_, annotated := decorator.Decorate(ctx, f.graph, node)
		annotated = annotated && found
		if annotated {
			decorated++
		}
		if annotated && !candidates[id] {
			t.Fatalf("candidate filter drops annotated node %v", id)
		}
	}
	if !candidates[padded] {
		t.Fatal("candidate filter drops a padded ID that node reads resolve")
	}
	if decorated == 0 || len(candidates) > decorated+2 {
		t.Fatalf("candidates = %v for %d annotated nodes", candidates, decorated)
	}
	session := f.graph.nodes[nodegraphwire.SessionNodeID("machine", "session-1")]
	value, ok := decorator.Decorate(ctx, f.graph, session)
	if !ok {
		t.Fatal("bound session has no role annotation")
	}
	rawValue, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var annotation map[string]string
	if err := json.Unmarshal(rawValue, &annotation); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"role_id": roleID("builder").String(), "slug": "builder", "name": spec.Name,
		"scope_kind": "project", "scope_id": "alpha", "residency": "on_demand", "status": "active",
	} {
		if got := annotation[key]; got != want {
			t.Errorf("annotation %s = %q, want %q", key, got, want)
		}
	}
	for _, node := range []nodegraphwire.Node{
		f.graph.nodes[roleID("builder")], {ID: nodegraphwire.SessionNodeID("machine", "unbound")},
	} {
		if _, ok := decorator.Decorate(ctx, f.graph, node); ok {
			t.Fatal("unexpected role annotation")
		}
	}
	f.call(http.MethodDelete, roleURL("builder"), nil, http.StatusOK)
	if _, ok := decorator.Decorate(ctx, f.graph, session); ok {
		t.Fatal("archived role still decorates its session")
	}
	if _, ok := f.service.ContextSection(ctx, "machine", "session-1"); ok {
		t.Fatal("archived role still supplies context")
	}
}

func TestScopeClientAndTopology(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	anchor := nodegraphwire.ProjectNodeID("alpha")
	if _, err := f.graph.UpsertNode(ctx, nodegraphwire.Node{ID: anchor, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}
	scope := f.service.ScopeClient()
	space := roleswire.OrgSpaceSpec{
		ScopeKind: "project", ScopeID: "alpha", Name: "Alpha", Topology: roleswire.TopologyHierarchy,
		ExternalScopeRef: anchor.String(),
	}
	if err := scope.EnsureOrgSpace(ctx, space); err != nil {
		t.Fatal(err)
	}
	spaceID := roleswire.OrgSpaceNodeID("project", "alpha")
	f.assertTarget(spaceID, roleswire.ConnSpaceAttachedTo, anchor)
	root := exampleRole("lead")
	root.ReportsTo = roleswire.RoleID(anchor.String())
	if err := scope.EnsureRootRole(ctx, root); err != nil {
		t.Fatal(err)
	}
	root.Name = "Default changed"
	if err := scope.EnsureRootRole(ctx, root); err != nil {
		t.Fatal(err)
	}
	f.assertTarget(roleID("lead"), roleswire.ConnRoleReportsTo, anchor)
	f.create("builder", "lead")
	outside := exampleRole("lead")
	outside.ScopeID, outside.ScopeKind = "beta", "team"
	f.call(http.MethodPost, rolesURL, outside, http.StatusCreated)

	roles, err := scope.ListRolesByScope(ctx, "project", "alpha")
	if err != nil || len(roles) != 2 || roles[1].Spec.Name != "lead" || !roles[1].Spec.LockedRoot {
		t.Fatalf("scoped roles = %+v, %v", roles, err)
	}
	for _, filter := range []string{"scope_id=alpha", "scope_kind=project", "scope_kind=project&scope_id=alpha"} {
		list := decodeResponse[[]roleswire.RoleRecord](t, f.call(http.MethodGet, rolesURL+"?"+filter, nil, http.StatusOK))
		if len(list) != 2 {
			t.Fatalf("list %s = %+v", filter, list)
		}
	}
	topology := decodeResponse[struct {
		Nodes []roleswire.RoleRecord
		Edges []struct {
			Src  string
			Dst  string
			Kind nodegraphwire.ConnectionKind
		}
		Spaces []spaceRecord
	}](t, f.call(http.MethodGet, rolesURL+"/topology?scope_id=alpha", nil, http.StatusOK))
	if len(topology.Nodes) != 2 || len(topology.Spaces) != 1 || len(topology.Edges) != 5 ||
		topology.Spaces[0].ID != roleswire.SpaceID(spaceID.String()) || topology.Spaces[0].Name != space.Name {
		t.Fatalf("topology = %+v", topology)
	}

	if !slices.ContainsFunc(topology.Edges, func(edge struct {
		Src  string
		Dst  string
		Kind nodegraphwire.ConnectionKind
	}) bool {
		return edge.Kind == roleswire.ConnRoleReportsTo && edge.Src == roleID("lead").String() && edge.Dst == anchor.String()
	}) {
		t.Fatalf("topology did not encode the reporting anchor as a canonical ID: %+v", topology.Edges)
	}

	if err := scope.RetireScopeRoles(ctx, "", ""); !errors.Is(err, errInvalidRole) {
		t.Fatalf("retiring with missing scope = %v", err)
	}
	if err := scope.RetireScopeRoles(ctx, "project", "alpha"); err != nil {
		t.Fatal(err)
	}
	roles, err = scope.ListRolesByScope(ctx, "project", "alpha")
	if err != nil || len(roles) != 2 {
		t.Fatalf("retired roles = %v, %v", roles, err)
	}
	for _, role := range roles {
		if role.Spec.Status != roleswire.RoleStatusArchived {
			t.Errorf("%s status = %s, want archived", role.ID, role.Spec.Status)
		}
	}
	got := decodeResponse[roleswire.RoleRecord](t, f.call(http.MethodGet, rolesURL+"/beta/lead", nil, http.StatusOK))
	if got.Spec.Status != roleswire.RoleStatusActive {
		t.Fatalf("a different scope's role was retired: %+v", got)
	}
}

func TestEveryRouteRequiresOwner(t *testing.T) {
	f := newFixture(t)
	f.host.full = false
	path := roleURL("builder")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, rolesURL}, {http.MethodPost, rolesURL},
		{http.MethodGet, path}, {http.MethodPut, path}, {http.MethodDelete, path},
		{http.MethodPost, path + "/open"}, {http.MethodPost, path + "/message"},
		{http.MethodGet, rolesURL + "/topology"},
	} {
		out := f.call(route.method, route.path, nil, http.StatusForbidden)
		if body := decodeResponse[map[string]any](t, out); body["error"] == nil {
			t.Errorf("%s %s body = %v", route.method, route.path, body)
		}
	}
}

func exampleRole(slug string) roleswire.RoleSpec {
	return roleswire.RoleSpec{
		ScopeKind: "project", ScopeID: "alpha", Slug: slug, Name: slug,
		Residency: roleswire.RoleResidencyOnDemand, Status: roleswire.RoleStatusActive,
	}
}

func roleID(slug string) nodegraphwire.NodeID { return roleswire.RoleNodeID("alpha", slug) }
func roleURL(slug string) string              { return rolesURL + "/alpha/" + slug }

type fixture struct {
	t       *testing.T
	service *Service
	host    *fakeHost
	graph   *fakeGraph
	mux     *http.ServeMux
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	g := &fakeGraph{
		nodes: map[nodegraphwire.NodeID]nodegraphwire.Node{},
		edges: map[nodegraphwire.ConnectionID]nodegraphwire.Connection{},
	}
	h := &fakeHost{graph: g, full: true, live: map[nodegraphwire.NodeID]roleswire.SessionAvailability{}, resident: map[nodegraphwire.NodeID]bool{}}
	s := New(h)
	g.constraints, g.subscribers = s.Constraints(), s.Subscribers()
	mux := http.NewServeMux()
	s.Routes(func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, fn) })
	return fixture{t: t, service: s, host: h, graph: g, mux: mux}
}

func (f fixture) create(slug, superior string) {
	f.t.Helper()
	spec := exampleRole(slug)
	spec.ReportsTo = roleswire.RoleID(superior)
	f.call(http.MethodPost, rolesURL, spec, http.StatusCreated)
}

func (f fixture) call(method, path string, value any, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	if value == nil {
		return f.raw(method, path, "", status)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.raw(method, path, string(raw), status)
}

func (f fixture) raw(method, path, body string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	out := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(f.t.Context(), method, path, strings.NewReader(body))
	f.mux.ServeHTTP(out, req)
	if out.Code != status {
		f.t.Fatalf("%s %s returned %d, want %d: %s", method, path, out.Code, status, out.Body)
	}
	if got := out.Result().Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		f.t.Fatalf("Content-Type = %q, want JSON", got)
	}
	return out
}

func decodeResponse[T any](t *testing.T, out *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(out.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", out.Body, err)
	}
	return value
}

func (f fixture) assertTarget(src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind, want nodegraphwire.NodeID) {
	f.t.Helper()
	got, err := f.graph.ListConnections(f.t.Context(), nodegraphwire.ConnFilter{Src: &src, Kind: kind})
	if err != nil || (want.IsZero() && len(got) != 0) || (!want.IsZero() && (len(got) != 1 || got[0].Dst != want)) {
		f.t.Fatalf("%s %s edges = %+v, %v, want target %v", src, kind, got, err, want)
	}
}

type fakeGraph struct {
	nodes            map[nodegraphwire.NodeID]nodegraphwire.Node
	edges            map[nodegraphwire.ConnectionID]nodegraphwire.Connection
	constraints      []GraphConstraint
	subscribers      []GraphSubscriber
	upsertEventsOnly bool
	failUpsert       nodegraphwire.NodeID
	failRemove       nodegraphwire.ConnectionID
	tick             int64
}

func (g *fakeGraph) now() time.Time {
	g.tick++
	return time.Unix(g.tick, 0).UTC()
}

func (g *fakeGraph) GetNode(_ context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	node, ok := g.nodes[id]
	if !ok {
		return nil, nil
	}
	return &node, nil
}

func (g *fakeGraph) ListNodes(_ context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	var nodes []nodegraphwire.Node
	for _, node := range g.nodes {
		if (filter.Kind != "" && node.Kind != filter.Kind) || (filter.Scope != "" && node.ID.Scope != filter.Scope) {
			continue
		}
		match := true
		for key, value := range filter.Labels {
			if node.Labels[key] != value {
				match = false
				break
			}
		}
		if match {
			nodes = append(nodes, node)
		}
	}
	return nodes, nil
}

func (g *fakeGraph) ListConnections(_ context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	var edges []nodegraphwire.Connection
	for _, edge := range g.edges {
		if (filter.Kind == "" || edge.Kind == filter.Kind) &&
			(filter.Src == nil || edge.Src == *filter.Src) &&
			(filter.Dst == nil || edge.Dst == *filter.Dst) {
			edges = append(edges, edge)
		}
	}
	return edges, nil
}

func (g *fakeGraph) UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	if node.ID == g.failUpsert {
		return nodegraphwire.Node{}, errors.New("failed to store node")
	}
	prev, existed := g.nodes[node.ID]
	node.Kind, node.Revision, node.UpdatedAt = node.ID.Kind, prev.Revision+1, g.now()
	node.CreatedAt = node.UpdatedAt
	event := nodegraphwire.NodeUpserted
	if existed {
		node.CreatedAt = prev.CreatedAt
		if prev.State != node.State && !g.upsertEventsOnly {
			event = nodegraphwire.NodeStateChanged
		}
	}
	g.nodes[node.ID] = node
	for _, sub := range g.subscribers {
		sub.OnEvent(ctx, nodegraphwire.Event{Kind: event, NodeID: node.ID})
	}
	return node, nil
}

func (*fakeGraph) DeleteNode(context.Context, nodegraphwire.NodeID) error {
	return errors.New("node removal unsupported")
}

func (g *fakeGraph) PutConnection(ctx context.Context, edge nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	for _, constraint := range g.constraints {
		if slices.Contains(constraint.Kinds(), edge.Kind) {
			if err := constraint.ValidatePut(ctx, g, edge); err != nil {
				return nodegraphwire.Connection{}, err
			}
		}
	}
	if _, ok := g.nodes[edge.Src]; !ok {
		return nodegraphwire.Connection{}, errors.New("source node missing")
	}
	if _, ok := g.nodes[edge.Dst]; !ok {
		return nodegraphwire.Connection{}, errors.New("target node missing")
	}
	edge.ID = nodegraphwire.ConnectionID(edge.Src.String() + "|" + string(edge.Kind) + "|" + edge.Dst.String())
	edge.UpdatedAt = g.now()
	g.edges[edge.ID] = edge
	return edge, nil
}

func (g *fakeGraph) DeleteConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	if id == g.failRemove {
		return errors.New("connection removal failed")
	}
	edge, ok := g.edges[id]
	if !ok {
		return errors.New("edge missing")
	}
	for _, constraint := range g.constraints {
		if slices.Contains(constraint.Kinds(), edge.Kind) {
			if err := constraint.ValidateDelete(ctx, g, edge); err != nil {
				return err
			}
		}
	}
	delete(g.edges, id)
	return nil
}

type fakeHost struct {
	graph     *fakeGraph
	full      bool
	live      map[nodegraphwire.NodeID]roleswire.SessionAvailability
	resident  map[nodegraphwire.NodeID]bool
	launches  []roleswire.RoleSpec
	messages  []string
	bookRoles []string
	project   string
	books     string
	booksErr  error
}

func (h *fakeHost) Graph() GraphPort        { return h.graph }
func (h *fakeHost) Full(*http.Request) bool { return h.full }

func (h *fakeHost) StartRoleConversation(ctx context.Context, spec roleswire.RoleSpec) (string, string, error) {
	h.launches = append(h.launches, spec)
	machine, session := "machine", fmt.Sprintf("session-%d", len(h.launches))
	id := nodegraphwire.SessionNodeID(machine, session)
	_, err := h.graph.UpsertNode(ctx, nodegraphwire.Node{ID: id, State: nodegraphwire.StateLive})
	h.live[id] = roleswire.SessionLive
	h.resident[id] = roleResident(spec)
	return machine, session, err
}

func (h *fakeHost) SendRoleMessage(_ context.Context, machine, session, text string) error {
	h.messages = append(h.messages, machine+"/"+session+": "+text)
	return nil
}

func (h *fakeHost) LiveSessionState(_ context.Context, machine, session string) (roleswire.RuntimeState, roleswire.SessionAvailability) {
	switch h.live[nodegraphwire.SessionNodeID(machine, session)] {
	case roleswire.SessionLive:
		return "idle", roleswire.SessionLive
	case roleswire.SessionUnavailable:
		return roleswire.RuntimeOffline, roleswire.SessionUnavailable
	default:
		return "", roleswire.SessionGone
	}
}

func (h *fakeHost) SyncRoleSessionResidency(_ context.Context, machine, session string, resident bool) error {
	h.resident[nodegraphwire.SessionNodeID(machine, session)] = resident
	return nil
}

func (h *fakeHost) UpdateRoleSessionPolicy(ctx context.Context, machine, session string, _ roleswire.RoleSpec, resident bool) (func(context.Context) error, error) {
	prev := h.resident[nodegraphwire.SessionNodeID(machine, session)]
	return func(ctx context.Context) error {
		return h.SyncRoleSessionResidency(ctx, machine, session, prev)
	}, h.SyncRoleSessionResidency(ctx, machine, session, resident)
}

func (h *fakeHost) RulebooksForRole(_ context.Context, slugs []string, project string) (string, error) {
	h.bookRoles, h.project = slices.Clone(slugs), project
	return h.books, h.booksErr
}
