package extmgr

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CoreMobileExtension is the reserved extension id under which Persona Core serves
// declarative native-app views (Session Tree, Projects, Execution Pools) directly
// from the manager process without spawning an external sandboxed extension process.
const CoreMobileExtension = "-core-mobile"

// CoreMobile draws Persona Core's native-app declarative UI surfaces.
type CoreMobile interface {
	Places(ctx context.Context, lang i18n.Lang, placement, platform string) []UIPlace
	UI(ctx context.Context, lang i18n.Lang, ui string, in wire.UIRequest) (extension.ActionResult, error)
}

func isNativeMobilePlatform(platform string) bool {
	switch platform {
	case wire.PlatformIos, wire.PlatformAndroid, wire.PlatformMac:
		return true
	default:
		return false
	}
}

func (h *Manager) coreMobilePlaces(r *http.Request, placement string) []UIPlace {
	p := principalOf(r.Context())
	if h.opts.CoreMobile == nil || p.Role != roleFull || p.Extension != "" {
		return nil
	}
	platform := discoveryUIPlatform(r)
	if !isNativeMobilePlatform(platform) {
		return nil
	}
	wantNav := placement == "" || extension.FullPage(placement)
	wantOverview := placement == "" || placement == "overview_card"
	if !wantNav && !wantOverview {
		return nil
	}
	return h.opts.CoreMobile.Places(r.Context(), h.requestLang(r), placement, platform)
}

func (h *Manager) coreMobileUI(w http.ResponseWriter, r *http.Request) {
	if h.opts.CoreMobile == nil {
		writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
		return
	}
	var in wire.UIRequest
	if !readExtensionJSON(w, r, &in) {
		return
	}
	lang := i18n.FromRequest(r)
	if !i18n.Valid(lang) {
		if in.Context != nil && in.Context.Locale != "" {
			lang = i18n.Resolve(in.Context.Locale)
		} else {
			lang = h.requestLang(r)
		}
	}
	res, err := h.opts.CoreMobile.UI(r.Context(), lang, r.PathValue("ui"), in)
	var pe *PagesError
	switch {
	case errors.As(err, &pe):
		writeExtensionResponseError(w, r, pe.Status, pe.Code, pe.Err)
	case err != nil:
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "unavailable", err)
	default:
		writeJSON(w, res)
	}
}
