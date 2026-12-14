package assistant

import (
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) moduleSwitchRoutes() {
	s.handle(assistantwire.RouteGetModules, s.getModulesHTTP)
	s.handle(assistantwire.RoutePutModules, s.putModuleHTTP)
}

func (s *Service) getModulesHTTP(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-profile.module_switch_owner"))
		return
	}
	if assistantwire.NamedManager(r) != "" && !s.explicitSettingsTarget(w, r) {
		return
	}
	sw, err := s.storedModuleSwitch(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleSwitchView(w, sw, optInModules(s.modules))
}

func (s *Service) putModuleHTTP(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-profile.module_switch_owner"))
		return
	}
	if !s.explicitSettingsTarget(w, r) {
		return
	}
	var in assistantwire.ModuleSwitchUpdate
	if !apierr.ReadAdminJSON(w, r, &in) {
		return
	}
	if in.Module == "" || !in.State.Valid() {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_request"))
		return
	}
	optIn := optInModules(s.modules)
	if err := s.validateSwitchModule(in.Module, optIn); err != nil {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_unknown", i18n.Args{"id": in.Module}))
		return
	}
	st, ok := s.store().(moduleSwitchUpdater)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
		return
	}
	sw, err := s.updateModuleSwitch(r.Context(), st, func(sw ModuleSwitch) (ModuleSwitch, error) {
		matches := func(id string) bool { return id == in.Module }
		sw.Enabled = slices.DeleteFunc(slices.Clone(sw.Enabled), matches)
		sw.Disabled = slices.DeleteFunc(slices.Clone(sw.Disabled), matches)
		switch in.State {
		case assistantwire.ModuleSwitchStateDisabled:
			sw.Disabled = append(sw.Disabled, in.Module)
		case assistantwire.ModuleSwitchStateEnabled:
			if slices.Contains(optIn, in.Module) {
				sw.Enabled = append(sw.Enabled, in.Module)
			}
		}
		return sw, nil
	})
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleSwitchView(w, sw, optIn)
}

func (s *Service) writeModuleSwitchView(w http.ResponseWriter, sw ModuleSwitch, optIn []string) {
	loaded := []string{}
	for _, mod := range s.modules.Modules() {
		loaded = append(loaded, mod.ID)
	}
	slices.Sort(loaded)
	apierr.WriteJSON(w, assistantwire.ModuleSwitchView{
		Enabled: append([]string{}, sw.Enabled...), Disabled: sw.Disabled, OptIn: optIn, Loaded: loaded,
		RestartRequired: !s.modules.MatchesSwitch(sw.off(optIn)),
	})
}
