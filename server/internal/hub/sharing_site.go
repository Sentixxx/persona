package hub

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const sharingSiteSetting = "sharing_site"

type sharingSiteRecord struct {
	Origin string `json:"origin"`
	// SameOrigin records that the address shares the hub's own app origin (for example when filling in a
	// reverse-proxy address for a hub whose configured public_url is private), so non-share routes keep serving
	// the app instead of returning 404.
	SameOrigin bool      `json:"same_origin,omitempty"`
	SetAt      time.Time `json:"set_at"`
	// SetBy is the credential that set it, for the record; never shown to other clients.
	SetBy    string `json:"set_by,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	Subject  string `json:"owner_subject,omitempty"`
	Revision int64  `json:"binding_revision,omitempty"`
}

// sharingSiteState holds the web-set origin, canonical, or nil.
type sharingSiteState struct {
	save  sync.Mutex
	value atomic.Pointer[sharingSiteRecord]
}

// loadSharingSite reads the web-set sharing site at start; one that no longer passes the checks (hub.json changed
// under it) is ignored and logged, so the hub still starts.
func (h *Hub) loadSharingSite(ctx context.Context) {
	if h.store == nil {
		return
	}
	var rec sharingSiteRecord
	ok, err := h.store.Setting(ctx, sharingSiteSetting, &rec)
	if err != nil || !ok || rec.Origin == "" {
		if err != nil {
			h.logf("sharing site: %v", err)
		}
		return
	}
	origin, code := h.checkSharingSite(rec.Origin)
	if code != "" {
		h.logf("sharing site %q set in the app is not used (%s); set it again in Settings", rec.Origin, code)
		return
	}
	if rec.Issuer == "" || rec.SetBy == "" || rec.Subject == "" || rec.Revision < 1 || h.initHubID(ctx) != nil || rec.Issuer != h.hubID() {
		return
	}
	rec.Origin = origin
	rec.SameOrigin = rec.SameOrigin || h.isAppOrigin(origin, nil)
	h.shareSite.value.Store(&rec)
	h.currentSharingSite(ctx)
}

func (h *Hub) currentSharingSite(ctx context.Context) *sharingSiteRecord {
	saved := h.shareSite.value.Load()
	if saved == nil || h.hasConfiguredSharingOrigin() {
		return nil
	}
	store, ok := h.store.(interface {
		SharingSiteOwnerCurrent(context.Context, string, string, string, int64) (bool, error)
	})
	if !ok || saved.Issuer == "" || saved.Issuer != h.hubID() || saved.Subject == "" || saved.SetBy == "" || saved.Revision < 1 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	valid, err := store.SharingSiteOwnerCurrent(ctx, saved.Issuer, saved.Subject, saved.SetBy, saved.Revision)
	if err != nil {
		return nil
	}
	if !valid {
		h.dropSharingSite(saved)
		return nil
	}
	if h.shareSite.value.Load() != saved {
		return nil
	}
	return saved
}

func (h *Hub) dropSharingSite(saved *sharingSiteRecord) {
	if saved == nil || !h.shareSite.value.CompareAndSwap(saved, nil) {
		return
	}
	h.devicesConfigChanged()
	h.meshTouch()
}

// isPublicShareOrigin reports whether raw is a canonical HTTP(S) origin reachable from the internet (not a loopback,
// RFC1918/ULA private, CGNAT/VPN, link-local, or local-only hostname).
func isPublicShareOrigin(raw string) bool {
	origin := canonicalShareOrigin(raw)
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Zone() != "" {
			return false
		}
		_, ok := publicIP(ip)
		return ok && ip.IsGlobalUnicast()
	}
	if host == "localhost" || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.Trim(last, "0123456789") == "" || (strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "") {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".home.arpa", ".internal", ".lan", ".localdomain", ".invalid"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	return true
}

// originFromPublicURL parses an explicit http:// or https:// address whose path is empty or "/".
func originFromPublicURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.Contains(raw, "://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return canonicalShareOrigin(u.Scheme + "://" + u.Host)
}

func (h *Hub) defaultSharingOrigin() string {
	if h.cfg == nil || h.isMember() {
		return ""
	}
	origin, _ := h.checkSharingSite(originFromPublicURL(h.cfg.PublicURL))
	return origin
}

func (h *Hub) hasConfiguredSharingOrigin() bool {
	return h.cfg != nil && h.cfg.Sharing != nil && strings.TrimSpace(h.cfg.Sharing.PublicOrigin) != ""
}

// sharingOriginTarget returns the active conversation-sharing origin, where it came from ("config", "settings",
// "default", or ""), and whether it runs as a dedicated share-only host (returning 404 on non-share paths) rather
// than sharing the hub's app origin (serving /share/... alongside the app).
func (h *Hub) sharingOriginTarget() (origin, source string, dedicated bool) {
	return h.sharingTarget(h.currentSharingSite(context.Background()))
}

func (h *Hub) sharingTarget(saved *sharingSiteRecord) (origin, source string, dedicated bool) {
	if h.cfg == nil || h.cfg.Security.PrivateNetworkOnly || h.isMember() {
		return "", "", false
	}
	if h.hasConfiguredSharingOrigin() {
		if o, code := h.checkSharingSite(h.cfg.Sharing.PublicOrigin); code == "" && strings.Contains(h.cfg.Sharing.PublicOrigin, "://") {
			return o, "config", !h.isAppOrigin(o, nil)
		}
		return "", "config", false
	}
	if saved != nil && saved.Origin != "" {
		return saved.Origin, "settings", !saved.SameOrigin && !h.isAppOrigin(saved.Origin, nil)
	}
	if def := h.defaultSharingOrigin(); def != "" && h.cfg.Sharing != nil && h.cfg.Sharing.UsePublicURL {
		return def, "default", false
	}
	return "", "", false
}

func (h *Hub) isAppOrigin(origin string, r *http.Request) bool {
	if origin == "" {
		return false
	}
	if h.cfg != nil && originFromPublicURL(h.cfg.PublicURL) == origin {
		return true
	}
	return r != nil && matchesShareOriginHost(r, origin) && (r.Header.Get("Origin") == "" || canonicalShareOrigin(r.Header.Get("Origin")) == origin)
}

// normalizeSharingSite accepts what a person types: surrounding spaces, a missing scheme (https) and one trailing
// slash; the result is then held to canonicalShareOrigin.
func normalizeSharingSite(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if u, err := url.Parse(raw); err == nil && u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		raw = strings.TrimSuffix(raw, "/")
	}
	return raw
}

// checkSharingSite returns the canonical origin, or a code saying why raw can't be the sharing site: not a valid
// origin, private-network-only mode, a private/local address outsiders cannot open, or a conflict with previews.
func (h *Hub) checkSharingSite(raw string) (string, string) {
	origin := canonicalShareOrigin(normalizeSharingSite(raw))
	if origin == "" {
		return "", "site_invalid"
	}
	if h.cfg != nil && h.cfg.Security.PrivateNetworkOnly {
		return "", "site_private_network"
	}
	if !isPublicShareOrigin(origin) {
		return "", "site_private_address"
	}
	if h.cfg == nil {
		return origin, ""
	}
	c := Config{Preview: h.cfg.Preview, Public: h.cfg.Public, PublicURL: h.cfg.PublicURL, Sharing: &SharingConfig{PublicOrigin: origin}}
	if c.checkPreview() != nil {
		return "", "site_conflict"
	}
	return origin, ""
}

type sharingSiteView struct {
	// Origin is the sharing address in force, canonical; empty when none is available.
	Origin          string `json:"origin"`
	DefaultOrigin   string `json:"default_origin,omitempty"`
	SuggestedOrigin string `json:"suggested_origin,omitempty"`
	// Source: "config" (hub.json, changed there), "settings" (set in the app), "default" (hub's own public address) or "".
	Source string `json:"source"`
	// Ready: links can be created (an origin is in force and the public viewer is installed; without the viewer an
	// origin is set but not ready).
	Ready bool `json:"ready"`
	// HTTP: links travel without encryption; the app shows the warning before creating one.
	HTTP bool `json:"http"`
	// PrivateNetwork is true when the hub is restricted to or only configured with private-network addresses.
	PrivateNetwork bool `json:"private_network,omitempty"`
	// CanEdit: this caller may change it now. Reason says why not when false: "config", "private_network",
	// "member_hub", "needs_admin" or "unavailable".
	CanEdit bool   `json:"can_edit"`
	Reason  string `json:"reason,omitempty"`
}

type sharingSiteEditor struct {
	binding db.OwnerBinding
	release func()
}

func (h *Hub) admitSharingSiteEditor(ctx context.Context, r *http.Request) (*sharingSiteEditor, string) {
	if h.isMember() {
		return nil, "member_hub"
	}
	if h.cfg == nil || h.cfg.Security.PrivateNetworkOnly {
		return nil, "private_network"
	}
	if h.hasConfiguredSharingOrigin() {
		return nil, "config"
	}
	caller := principalOf(r.Context())
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if caller.Role != roleFull || caller.ID == "" || !ok || token == "" || len(r.Header.Values("Authorization")) != 1 || r.URL.Query().Has("token") {
		return nil, "needs_admin"
	}
	fence := h.singleOwnerClaimStore()
	if fence == nil {
		return nil, "unavailable"
	}
	binding, sole, release, err := fence.AdmitOwnerWithSingleOwnerFence(ctx, h.hubID(), hashToken(token))
	if err != nil || !sole || binding.Subject == nil || *binding.Subject == "" || binding.Issuer != h.hubID() || binding.Revision < 1 || binding.CredentialID != caller.ID || binding.Revoked || release == nil {
		if release != nil {
			release()
		}
		return nil, "needs_admin"
	}
	return &sharingSiteEditor{binding: binding, release: release}, ""
}

func (h *Hub) sharingSiteView(ctx context.Context, r *http.Request) sharingSiteView {
	view := h.sharingSiteStatus()
	editor, reason := h.admitSharingSiteEditor(ctx, r)
	view.CanEdit, view.Reason = editor != nil, reason
	if editor != nil {
		editor.release()
	}
	return view
}

func (h *Hub) sharingSiteStatus() sharingSiteView {
	origin, source, _ := h.sharingOriginTarget()
	def := h.defaultSharingOrigin()
	v := sharingSiteView{
		Origin:          origin,
		SuggestedOrigin: def,
		Source:          source,
		Ready:           origin != "" && h.publicShareBuildExists(),
		HTTP:            strings.HasPrefix(origin, "http://"),
		PrivateNetwork: (h.cfg != nil && h.cfg.Security.PrivateNetworkOnly) ||
			(origin == "" && def == "" && !h.isMember()),
	}
	if h.cfg != nil && h.cfg.Sharing != nil && h.cfg.Sharing.UsePublicURL {
		v.DefaultOrigin = def
	}
	return v
}

func (h *Hub) sharingSiteRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/sharing/site", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		writeJSON(w, h.sharingSiteView(ctx, r))
	})
	api.HandleFunc("PUT /api/v1/sharing/site", func(w http.ResponseWriter, r *http.Request) {
		if _, err := adminWriteCheck(r); err != nil {
			writeErr(w, 400, i18n.Err("http-status.bad_request"))
			return
		}
		var in struct {
			Origin *string `json:"origin"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if in.Origin == nil {
			writeErr(w, 400, i18n.Err("http-status.bad_request"))
			return
		}
		h.shareSite.save.Lock()
		defer h.shareSite.save.Unlock()
		editor, reason := h.admitSharingSiteEditor(ctx, r)
		if editor == nil {
			status := http.StatusForbidden
			if reason == "unavailable" {
				status = http.StatusServiceUnavailable
			}
			writeErrCode(w, status, "site_"+reason, i18n.Err("sharing.site_"+reason))
			return
		}
		defer editor.release()
		origin := ""
		sameOrigin := false
		if strings.TrimSpace(*in.Origin) != "" {
			var code string
			if origin, code = h.checkSharingSite(*in.Origin); code != "" {
				writeErrCode(w, http.StatusBadRequest, code, i18n.Err("sharing."+code))
				return
			}
			sameOrigin = h.isAppOrigin(origin, r)
		}
		rec := sharingSiteRecord{
			Origin:     origin,
			SameOrigin: sameOrigin,
			SetAt:      time.Now().UTC(),
			SetBy:      editor.binding.CredentialID,
			Issuer:     editor.binding.Issuer,
			Subject:    *editor.binding.Subject,
			Revision:   editor.binding.Revision,
		}
		if err := h.store.PutSetting(ctx, sharingSiteSetting, rec); err != nil {
			h.logf("sharing site: save: %v", err)
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if origin == "" {
			h.shareSite.value.Store(nil)
			h.logf("sharing site cleared in the app")
		} else {
			h.shareSite.value.Store(&rec)
			h.logf("sharing site set in the app: %s (same_origin=%v)", origin, sameOrigin)
		}
		// Hand managers the updated origin synchronously and advertise it to entry hubs.
		h.pushDevicesConfigNow()
		h.meshTouch()
		view := h.sharingSiteStatus()
		view.CanEdit = true
		writeJSON(w, view)
	})
}
