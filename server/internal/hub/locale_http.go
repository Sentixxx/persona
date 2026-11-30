package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
)

type accountLanguageState struct {
	Locale     i18n.Lang `json:"locale"`
	Configured bool      `json:"configured"`
}

// accountLanguage reads the explicit account-wide language without changing it. configured false means user_locale
// has never been stored: locale is then the hub.json install language (or zh-Hans) the first full client may seed.
func (h *Hub) accountLanguage(ctx context.Context) (accountLanguageState, error) {
	g := &h.langs
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.userLoaded && !h.loadUserLangLocked(ctx) {
		return accountLanguageState{}, errors.New("could not read the account language")
	}
	return accountLanguageState{Locale: h.userLang(), Configured: g.userSet}, nil
}

// setAccountLanguage is the only writer after a first-device seed. It holds the same lock as the hello writer while
// persisting, so a queued client_hello batch cannot overwrite the explicit choice. changed false means the stored
// value already was locale.
func (h *Hub) setAccountLanguage(ctx context.Context, locale i18n.Lang) (state accountLanguageState, changed bool, err error) {
	if !i18n.Valid(locale) {
		return accountLanguageState{}, false, fmt.Errorf("unsupported locale %q", locale)
	}
	g := &h.langs
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.userLoaded && !h.loadUserLangLocked(ctx) {
		return accountLanguageState{}, false, errors.New("could not read the account language")
	}
	current, haveCurrent := h.userLocale.Load().(i18n.Lang)
	if g.userSet && haveCurrent && current == locale {
		return accountLanguageState{Locale: current, Configured: true}, false, nil
	}
	if h.store == nil {
		return accountLanguageState{}, false, errors.New("account language settings need a database")
	}
	if err := h.store.PutSetting(ctx, userLocaleSetting, string(locale)); err != nil {
		return accountLanguageState{}, false, err
	}
	h.userLocale.Store(locale)
	g.userSet = true
	return accountLanguageState{Locale: locale, Configured: true}, true, nil
}

func (h *Hub) accountLanguageRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/settings/account-language", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), helloStoreTimeout)
		defer cancel()
		state, err := h.accountLanguage(ctx)
		if err != nil {
			h.logf("load %s: %v", userLocaleSetting, err)
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		writeJSON(w, state)
	})

	api.HandleFunc("PUT /api/v1/settings/account-language", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Locale i18n.Lang `json:"locale"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		if !i18n.Valid(in.Locale) {
			writeErrCode(w, http.StatusBadRequest, "invalid_locale", i18n.Err("hub-locale.invalid_locale"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), helloStoreTimeout)
		defer cancel()
		state, changed, err := h.setAccountLanguage(ctx, in.Locale)
		if err != nil {
			h.logf("set %s: %v", userLocaleSetting, err)
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if changed {
			h.assistantUpdated() // regenerate instructions and notify managers in the new language
		}
		writeJSON(w, state)
	})
}
