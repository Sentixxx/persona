package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore/externaltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type externalPolicyReadStore struct {
	memStore
	externalSourceStore
	calls [][]assistantwire.ExternalRef
	rows  []assistantwire.ExternalScopedPolicy
}

func (s *externalPolicyReadStore) ExternalSourcePolicies(_ context.Context, refs []assistantwire.ExternalRef, binding assistantwire.ExternalBindingID) ([]assistantwire.ExternalScopedPolicy, *assistantwire.ExternalBinding, error) {
	if binding != "" {
		panic("a policy batch must not select a binding")
	}
	s.calls = append(s.calls, slices.Clone(refs))
	return s.rows, nil, nil
}

type memExternalBindingStore struct {
	memStore
	externalSourceStore
	bindings map[assistantwire.ExternalBindingID]assistantwire.ExternalBinding
	writes   int
}

func (s *memExternalBindingStore) ListExternalBindings(_ context.Context, kind assistantwire.ExternalTargetKind, target assistantwire.ExternalTargetID, provider assistantwire.ExternalProvider, ref *assistantwire.ExternalRef) ([]assistantwire.ExternalBinding, error) {
	out := []assistantwire.ExternalBinding{}
	for _, b := range s.bindings {
		if kind != "" && b.TargetKind != kind {
			continue
		}
		if target != "" && b.TargetID != target {
			continue
		}
		if provider != "" && b.ExternalRef.Provider != provider {
			continue
		}
		if ref != nil && b.ExternalRef != *ref {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

func (s *memExternalBindingStore) ExternalSourcePolicies(_ context.Context, _ []assistantwire.ExternalRef, id assistantwire.ExternalBindingID) ([]assistantwire.ExternalScopedPolicy, *assistantwire.ExternalBinding, error) {
	if id == "" {
		return nil, nil, nil
	}
	b, ok := s.bindings[id]
	if !ok {
		return nil, nil, externalsourcestore.ErrBindingNotFound
	}
	copyBinding := b
	return nil, &copyBinding, nil
}

func (s *memExternalBindingStore) CreateExternalBinding(_ context.Context, in assistantwire.ExternalBindingInput) (assistantwire.ExternalBinding, error) {
	s.writes++
	return assistantwire.ExternalBinding{ID: "created", ExternalBindingInput: in}, nil
}

func (s *memExternalBindingStore) ReplaceExternalBinding(_ context.Context, id assistantwire.ExternalBindingID, after *assistantwire.ExternalBindingInput) (assistantwire.ExternalBinding, error) {
	s.writes++
	before, ok := s.bindings[id]
	if !ok {
		return assistantwire.ExternalBinding{}, externalsourcestore.ErrBindingNotFound
	}
	if after == nil {
		delete(s.bindings, id)
		return before, nil
	}
	updated := assistantwire.ExternalBinding{ID: id, ExternalBindingInput: *after}
	s.bindings[id] = updated
	return before, nil
}

func (s *memExternalBindingStore) ChangeExternalBinding(_ context.Context, before assistantwire.ExternalBinding, after *assistantwire.ExternalBindingInput) error {
	s.writes++
	if _, ok := s.bindings[before.ID]; !ok {
		return externalsourcestore.ErrChangeStale
	}
	if after == nil {
		delete(s.bindings, before.ID)
		return nil
	}
	s.bindings[before.ID] = assistantwire.ExternalBinding{ID: before.ID, ExternalBindingInput: *after}
	return nil
}

func (s *memExternalBindingStore) ChangeExternalSourcePolicy(_ context.Context, _ assistantwire.ExternalScopedPolicy, _ assistantwire.ExternalPolicy) error {
	s.writes++
	return nil
}

func TestExternalBindingRejectsLegacyProjectWritesHTTP(t *testing.T) {
	ctx := t.Context()
	ref := assistantwire.ExternalRef{
		Provider:  "lark",
		Container: assistantwire.ExternalRefNode{Kind: "chat", ID: "oc_legacy"},
	}
	legacy := assistantwire.ExternalBinding{
		ID: "bind_legacy_project",
		ExternalBindingInput: assistantwire.ExternalBindingInput{
			ExternalRef: ref,
			TargetKind:  assistantwire.ExternalTargetProject,
			TargetID:    "work",
		},
	}
	dirBinding := assistantwire.ExternalBinding{
		ID: "bind_direction",
		ExternalBindingInput: assistantwire.ExternalBindingInput{
			ExternalRef: assistantwire.ExternalRef{Provider: "lark"},
			TargetKind:  assistantwire.ExternalTargetDirection,
			TargetID:    "dir_source",
		},
	}
	store := &memExternalBindingStore{
		bindings: map[assistantwire.ExternalBindingID]assistantwire.ExternalBinding{
			legacy.ID:     legacy,
			dirBinding.ID: dirBinding,
		},
	}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return store }})
	if _, err := s.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	migratedRules, err := s.projectStore().ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{{
			ID: "legacy-binding-1", Priority: 1,
			ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: "work", SubjectKinds: []string{"session", "todo", "inbox_item"},
				Conditions: assistantwire.ProjectRuleConditions{ChannelRefs: []assistantwire.ExternalRef{ref}},
				Note:       "migrated from external bindings",
			},
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	const bindings = assistantwire.ExternalBindingsPath
	const projectBody = `{"external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_legacy"}},"target_kind":"project","target_id":"work"}`
	const retargetBody = `{"external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_legacy"}},"target_kind":"direction","target_id":"dir_source"}`

	cases := []struct {
		name, method, path, body string
	}{
		{"create project binding", http.MethodPost, bindings, projectBody},
		{"retarget legacy project binding", http.MethodPut, bindings + "/" + string(legacy.ID), retargetBody},
		{"retarget direction binding to project", http.MethodPut, bindings + "/" + string(dirBinding.ID), projectBody},
		{"delete legacy project binding", http.MethodDelete, bindings + "/" + string(legacy.ID), ""},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		wantMsg := i18n.T(lang, "assistant-external_sources.project_binding_use_rule")
		for _, tc := range cases {
			t.Run(string(lang)+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Accept-Language", string(lang))
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, req)
				var got struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &got) != nil ||
					got.Code != "legacy_project_binding" || got.Error != wantMsg {
					t.Fatalf("%s %s (%s): %d %s; want 409 legacy_project_binding %q", tc.method, tc.path, lang, rec.Code, rec.Body, wantMsg)
				}
			})
		}
	}
	if store.writes != 0 {
		t.Fatalf("rejected requests wrote to store %d times", store.writes)
	}
	if got := store.bindings[legacy.ID]; got != legacy {
		t.Fatalf("legacy project binding changed: %+v", got)
	}
	afterRules, err := s.projectStore().ProjectRules(ctx)
	if err != nil || !reflect.DeepEqual(afterRules, migratedRules) {
		t.Fatalf("migrated project rules changed: %+v, %v", afterRules, err)
	}
	// Legacy project bindings remain readable.
	readRec := placeDo(s, "", http.MethodGet, bindings+"?target_kind=project", "")
	var list assistantwire.ExternalBindingList
	if readRec.Code != http.StatusOK || json.Unmarshal(readRec.Body.Bytes(), &list) != nil || len(list.Bindings) != 1 || list.Bindings[0].ID != legacy.ID {
		t.Fatalf("reading legacy project bindings failed: %d %s", readRec.Code, readRec.Body)
	}
}

func TestExternalSourcePolicyBatchReadsExactScopesOnce(t *testing.T) {
	group := assistantwire.ExternalRef{Provider: "lark", Container: assistantwire.ExternalRefNode{Kind: "chat", ID: "group"}}
	channel := assistantwire.ExternalRef{Provider: "lark"}
	missing := assistantwire.ExternalRef{Provider: "lark", Channel: "other"}
	store := &externalPolicyReadStore{rows: []assistantwire.ExternalScopedPolicy{
		{ExternalRef: channel, Policy: assistantwire.ExternalPolicy{Mode: new(assistantwire.ExternalForwardMode("digest"))}},
		{ExternalRef: group, Policy: assistantwire.ExternalPolicy{ActionRole: new(assistantwire.ExternalActionRole("owner"))}},
	}}
	s := New(Options{Store: func() Store { return store }})
	const path = assistantwire.ExternalPoliciesPath + "/batch"
	const body = `{"external_refs":[
		{"provider":"Feishu","container":{"kind":"CHAT","id":"group"}},
		{"provider":"lark","channel":"other"},
		{"provider":"lark","container":{"kind":"chat","id":"group"}},
		{"provider":"lark"}
	]}`
	var got assistantwire.ExternalPolicyBatchReadResponse
	w := placeDo(s, "", http.MethodPost, path, body)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("batch policy read: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("batch policy response can be cached")
	}
	if want := []assistantwire.ExternalRef{group, missing, channel}; len(store.calls) != 1 || !slices.Equal(store.calls[0], want) {
		t.Fatalf("store batch: %+v, want one call with %v", store.calls, want)
	}
	if want := []assistantwire.ExternalScopedPolicy{store.rows[1], {ExternalRef: missing}, store.rows[0]}; !reflect.DeepEqual(got.Policies, want) {
		t.Fatalf("batch policies: %+v, want %+v", got.Policies, want)
	}
}

func TestExternalSourcePolicyBatchRejectsInvalidAndRestrictedRequests(t *testing.T) {
	store := &externalPolicyReadStore{}
	s := New(Options{Store: func() Store { return store }})
	const path = assistantwire.ExternalPoliciesPath + "/batch"
	const body = `{"external_refs":[{"provider":"lark"}]}`
	for _, role := range []string{"extension", "read", "answer"} {
		if w := placeDo(s, role, http.MethodPost, path, body); w.Code != http.StatusForbidden {
			t.Errorf("%s credential reached policy batch: %d %s", role, w.Code, w.Body)
		}
	}
	for _, body := range []string{
		`null`, `{}`, `{"external_refs":[]}`, `{"external_refs":[null]}`,
		`{"external_refs":[{"provider":"lark"},{"provider":"lark","item":{}}]}`,
		`{"external_refs":[{"provider":"lark","unknown":1}]}`,
		`{"external_refs":[` + strings.Repeat(`{"provider":"lark"},`, 100) + `{"provider":"lark"}]}`,
	} {
		if w := placeDo(s, "", http.MethodPost, path, body); w.Code != http.StatusBadRequest {
			t.Errorf("invalid batch: %d %s", w.Code, w.Body)
		}
	}
	if w := placeDo(s, "", http.MethodPost, path, strings.Repeat(" ", 64<<10)+body); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize batch: %d %s", w.Code, w.Body)
	}
	if len(store.calls) != 0 {
		t.Fatalf("invalid requests read policies: %+v", store.calls)
	}
}

func externalSourceHTTPFixture(t *testing.T) (*Service, *repositorystore.Store) {
	t.Helper()
	database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	store := repositorystore.New(database)
	now := time.Now()
	if err := store.CreateTodo(t.Context(), db.TodoRow{ID: "todo_source", Title: "Work", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), directionsKey, map[string]*direction{"dir_source": {At: now, By: directionByUser}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return store }, Logf: testLogf(t)})
	return s, store
}

func externalRequest(s *Service) externaltest.Request {
	return func(role, method, path, body string) *httptest.ResponseRecorder {
		return placeDo(s, role, method, path, body)
	}
}

func TestExternalSourceHTTPBindingsAndPolicies(t *testing.T) {
	s, _ := externalSourceHTTPFixture(t)
	externaltest.ExternalSourceHTTPBindingsAndPolicies(t, externalRequest(s))
}

func TestExternalSourceHTTPLookupReturnsRepositoryRole(t *testing.T) {
	s, store := externalSourceHTTPFixture(t)
	externaltest.ExternalSourceHTTPLookupReturnsRepositoryRole(t, externalRequest(s), store)
}

func TestExternalSourceHTTPSummaryIncludeDone(t *testing.T) {
	s, store := externalSourceHTTPFixture(t)
	externaltest.ExternalSourceHTTPSummaryIncludeDone(t, externalRequest(s), store)
}

func TestExternalSourceHTTPSummaryDoneOnly(t *testing.T) {
	s, store := externalSourceHTTPFixture(t)
	externaltest.ExternalSourceHTTPSummaryDoneOnly(t, externalRequest(s), store)
}

func TestExternalSourceHTTPSummaryPagination(t *testing.T) {
	s, store := externalSourceHTTPFixture(t)
	externaltest.ExternalSourceHTTPSummaryPagination(t, externalRequest(s), store)
}
