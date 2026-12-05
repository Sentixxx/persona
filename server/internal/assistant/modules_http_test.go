package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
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
	if v := view(http.MethodPut, enable); !v.RestartRequired || !slices.Equal(v.Enabled, []string{optInID}) || len(v.Disabled) != 0 {
		t.Fatalf("pending enabled opt-in module = %+v", v)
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
