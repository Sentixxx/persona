package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestModuleSwitchHTTP(t *testing.T) {
	const defaultOn = "default-on-test"
	const optInID = "opt-in-http-test"
	const manager = "labs-test"
	mods := []modapi.Module{
		testSlotModule{info: moduleTestInfo(defaultOn)},
		testSlotModule{info: modapi.Info{ID: optInID, API: modapi.API, Origin: modapi.OriginBuiltin, Default: modapi.DefaultOff}},
	}
	st := &memStore{}
	newService := func() *Service {
		return New(Options{ID: manager, Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t),
			Modules: mods, ModulesOff: readModuleSwitchFor(t.Context(), st, mods, t.Logf)})
	}
	s := newService()
	request := func(method, path, selector, role, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, selector)
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	view := func(method, body string) assistantwire.ModuleSwitchView {
		t.Helper()
		w := request(method, assistantwire.ModulesPath, manager, roleFull, body)
		var v assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%s modules = %d %s", method, w.Code, w.Body)
		}
		return v
	}
	if v := view(http.MethodGet, ""); v.Enabled == nil || v.Disabled == nil || v.RestartRequired ||
		!slices.Contains(v.OptIn, optInID) || !slices.Equal(v.Loaded, []string{defaultOn}) {
		t.Fatalf("clean view = %+v", v)
	}
	const enable = `{"module":"opt-in-http-test","state":"enabled"}`
	for _, tc := range []struct {
		method, path, selector, role, body string
		status                             int
	}{
		{http.MethodGet, assistantwire.ModulesPath, manager, roleExtension, "", http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleExtension, enable, http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath, "", roleFull, enable, http.StatusBadRequest},
		{http.MethodGet, assistantwire.ModulesPath, "elsewhere", roleFull, "", http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath, "elsewhere", roleFull, enable, http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath + "?manager=elsewhere", manager, roleFull, enable, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"opt-in-http-test"}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"opt-in-http-test","state":"unknown"}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"opt-in-http-test","state":true}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"opt-in-http-test","enabled":true}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"unknown","state":"enabled"}`, http.StatusBadRequest},
	} {
		if w := request(tc.method, tc.path, tc.selector, tc.role, tc.body); w.Code != tc.status {
			t.Errorf("%s %s (%q, %q, %q) = %d %s, want %d",
				tc.method, tc.path, tc.selector, tc.role, tc.body, w.Code, w.Body, tc.status)
		}
	}
	if saved, err := s.getModuleSwitch(t.Context()); err != nil || saved != `{"disabled":[]}` {
		t.Fatalf("refused requests changed the settings tool's view: %s, %v", saved, err)
	}
	change, err := s.setModuleSwitch(t.Context(), json.RawMessage(`{"disabled":["default-on-test"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if v := view(http.MethodPut, enable); !v.RestartRequired || !slices.Equal(v.Enabled, []string{optInID}) || len(v.Disabled) != 0 {
		t.Fatalf("pending enabled opt-in module = %+v", v)
	}
	if _, err := change.apply(t.Context()); !errors.Is(err, approvalops.ErrStale) {
		t.Fatalf("applying an earlier replacement after PUT returned %v, want stale approval", err)
	}
	s = newService()
	if v := view(http.MethodGet, ""); v.RestartRequired || !slices.Equal(v.Loaded, []string{defaultOn, optInID}) {
		t.Fatalf("loaded after restart = %+v", v)
	}
	const disableDefault = `{"module":"default-on-test","state":"disabled"}`
	for range 2 {
		if v := view(http.MethodPut, disableDefault); !v.RestartRequired || !slices.Equal(v.Disabled, []string{defaultOn}) ||
			!slices.Equal(v.Enabled, []string{optInID}) {
			t.Fatalf("pending disabled default-on module = %+v", v)
		}
	}
	if v := view(http.MethodPut, `{"module":"default-on-test","state":"enabled"}`); v.RestartRequired || len(v.Disabled) != 0 ||
		!slices.Equal(v.Enabled, []string{optInID}) {
		t.Fatalf("re-enabled default-on module = %+v", v)
	}
	if v := view(http.MethodPut, `{"module":"opt-in-http-test","state":"disabled"}`); !v.RestartRequired || len(v.Enabled) != 0 ||
		!slices.Equal(v.Disabled, []string{optInID}) {
		t.Fatalf("pending disabled opt-in module = %+v", v)
	}
	if v := view(http.MethodPut, enable); v.RestartRequired || len(v.Disabled) != 0 ||
		!slices.Equal(v.Enabled, []string{optInID}) {
		t.Fatalf("re-enabled opt-in module = %+v", v)
	}
}

func TestConcurrentModulePUTsStayOnTheExplicitManager(t *testing.T) {
	const manager = "modules-test"
	st, otherStore := &memStore{}, &memStore{}
	server := func(id string, store Store) *Service {
		var mods []modapi.Module
		for _, name := range []string{"first-test", "second-test"} {
			mods = append(mods, testSlotModule{info: modapi.Info{ID: name, API: modapi.API, Origin: modapi.OriginBuiltin, Default: modapi.DefaultOff}})
		}
		return New(Options{ID: id, Hub: newFakeHub(), Store: func() Store { return store }, Modules: mods})
	}
	target, other := server(manager, st), server("other-test", otherStore)
	put := func(service *Service, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath,
			strings.NewReader(`{"module":"`+id+`","state":"enabled"}`))
		req.Header.Set(RoleHeader, roleFull)
		req.Header.Set(assistantwire.ManagerHeader, manager)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, req)
		return response
	}
	if response := put(other, "first-test"); response.Code != http.StatusForbidden {
		t.Fatalf("another manager accepted the write: %d %s", response.Code, response.Body)
	}
	start := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 2)
	for _, id := range []string{"first-test", "second-test"} {
		go func() {
			<-start
			done <- put(target, id)
		}()
	}
	close(start)
	for range 2 {
		if response := <-done; response.Code != http.StatusOK {
			t.Fatalf("concurrent PUT: %d %s", response.Code, response.Body)
		}
	}
	if sw, err := target.storedModuleSwitch(t.Context()); err != nil || !slices.Equal(sw.Enabled, []string{"first-test", "second-test"}) {
		t.Fatalf("target choices = %+v, %v", sw, err)
	}
	if sw, err := other.storedModuleSwitch(t.Context()); err != nil || len(sw.Enabled) != 0 {
		t.Fatalf("other manager's choices = %+v, %v", sw, err)
	}
	if response := put(target, "first-test"); response.Code != http.StatusOK || st.puts != 2 {
		t.Fatalf("repeated PUT = %d %s, writes = %d", response.Code, response.Body, st.puts)
	}
}

type moduleUpdateStore struct{ *memStore }

func TestModulePatchPreservesHistoricalSeed(t *testing.T) {
	ctx := t.Context()
	store := &memStore{}
	if err := store.PutSetting(ctx, execpoolhost.PoolsSettingKey, json.RawMessage(`[{"id":"example"}]`)); err != nil {
		t.Fatal(err)
	}
	if off := ReadModuleSwitch(ctx, store, t.Logf); slices.Contains(off, execpoolhost.ModuleID) {
		t.Fatalf("startup lost the saved pools: %v", off)
	}
	service := New(Options{ID: "modules-test", Hub: newFakeHub(), Store: func() Store { return store }, Modules: []modapi.Module{
		testSlotModule{info: modapi.Info{ID: "other-test", API: modapi.API, Origin: modapi.OriginBuiltin, Default: modapi.DefaultOff}},
	}})
	req := httptest.NewRequestWithContext(ctx, http.MethodPut, assistantwire.ModulesPath, strings.NewReader(`{"module":"other-test","state":"enabled"}`))
	req.Header.Set(RoleHeader, roleFull)
	req.Header.Set(assistantwire.ManagerHeader, "modules-test")
	response := httptest.NewRecorder()
	service.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", response.Code, response.Body)
	}
	if sw, err := service.storedModuleSwitch(ctx); err != nil || !slices.Equal(sw.Enabled, []string{execpoolhost.ModuleID, "other-test"}) {
		t.Fatalf("stored choice after startup and PUT: %+v, error %v", sw, err)
	}
}

func (store moduleUpdateStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if err := store.PutSetting(ctx, key, ModuleSwitch{Enabled: []string{execpoolhost.ModuleID}}); err != nil {
		return nil, err
	}
	return store.memStore.UpdateSetting(ctx, key, edit)
}

func TestModuleReplacementChecksTheLockedRow(t *testing.T) {
	store := moduleUpdateStore{&memStore{}}
	service := New(Options{Hub: newFakeHub(), Store: func() Store { return store }, Modules: []modapi.Module{
		testSlotModule{info: moduleTestInfo("switch-test")},
	}})
	change, err := service.setModuleSwitch(t.Context(), json.RawMessage(`{"disabled":["switch-test"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(t.Context()); !errors.Is(err, approvalops.ErrStale) {
		t.Fatalf("got %v, want stale approval", err)
	}
	if sw, err := service.storedModuleSwitch(t.Context()); err != nil || len(sw.Disabled) != 0 || !slices.Equal(sw.Enabled, []string{execpoolhost.ModuleID}) {
		t.Fatalf("stale approval changed the stored switch: %+v, %v", sw, err)
	}
}
