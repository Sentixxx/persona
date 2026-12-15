package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type sharingSiteAuthorityStub struct {
	*db.DB
	subject string
	sole    bool
	fenced  bool
}

func (store *sharingSiteAuthorityStub) AdmitOwnerWithSingleOwnerFence(context.Context, string, string) (db.OwnerBinding, bool, func(), error) {
	store.fenced = true
	return db.OwnerBinding{CredentialID: "device", Issuer: "issuer", Subject: &store.subject, Revision: 1}, store.sole, func() { store.fenced = false }, nil
}

func (store *sharingSiteAuthorityStub) SharingSiteOwnerCurrent(_ context.Context, issuer, subject, credential string, revision int64) (bool, error) {
	return store.sole && issuer == "issuer" && subject == store.subject && credential == "original" && revision == 1, nil
}

func TestSharingSiteChecksOwnerAtLinkIssuance(t *testing.T) {
	const saved = "https://saved.example.test"
	const fallback = "https://app.example.test"
	for _, test := range []struct {
		name, subject, expected string
		sole, optIn, stale      bool
		status                  int
	}{
		{"same owner", "first", saved, true, true, false, 200},
		{"second owner", "second", fallback, false, true, false, 200},
		{"replacement", "second", fallback, true, true, false, 200},
		{"stale manager", "second", fallback, false, true, true, 409},
		{"no fallback", "second", "", false, false, false, 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			hub := newTestHub(t)
			store := &sharingSiteAuthorityStub{subject: test.subject, sole: test.sole}
			hub.store = store
			hub.public.id = "issuer"
			hub.cfg.PublicURL = fallback
			hub.cfg.Sharing = &SharingConfig{UsePublicURL: test.optIn}
			hub.shareSite.value.Store(&sharingSiteRecord{Origin: saved, Issuer: "issuer", Subject: "first", SetBy: "original", Revision: 1})
			calls := make(chan *devicewire.Caller, 1)
			token := strings.Repeat("A", 64)
			manager := sessionReferenceStartManager(t, hub, func(_ string, raw json.RawMessage) (any, error) {
				var request assistantwire.HTTPRequest
				if err := json.Unmarshal(raw, &request); err != nil {
					return nil, err
				}
				calls <- request.Caller
				origin := test.expected
				if test.stale {
					origin = saved
				}
				body, err := json.Marshal(map[string]string{"public_url": origin + "/share/" + token})
				return assistantwire.HTTPResponse{Status: 200, Body: body}, err
			})
			manager.presence.Capabilities = []string{devicewire.SharingCapability}
			req := httptest.NewRequest(http.MethodPost, fallback+"/api/v1/agent-shares/example/link", strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer "+rand.Text())
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(ManagerHeader, assistantwire.AssistantID)
			rec := httptest.NewRecorder()
			hub.forwardShareManagement(rec, req)
			if rec.Code != test.status || store.fenced {
				t.Fatalf("link status=%d, fence still held=%v", rec.Code, store.fenced)
			}
			if test.status != 200 && strings.Contains(rec.Body.String(), token) {
				t.Fatal("returned a token for an invalid origin")
			}
			if test.expected == "" {
				if len(calls) != 0 {
					t.Fatal("issued a link with no enabled origin")
				}
				return
			}
			select {
			case caller := <-calls:
				if caller == nil || caller.ShareOrigin == nil || *caller.ShareOrigin != test.expected || caller.SingleOwnerSelfClaim {
					t.Fatalf("unexpected link caller: %+v", caller)
				}
			default:
				t.Fatal("manager did not receive the verified origin")
			}
		})
	}
}

func TestSharingSiteChecksAllReturnedLinkLocations(t *testing.T) {
	const origin = "https://links.example.test"
	for _, template := range []string{`{"public_url":"URL"}`, `{"share":{"public_url":"URL"}}`, `{"shares":[{},{"public_url":"URL"}]}`} {
		body := []byte(strings.ReplaceAll(template, "URL", origin+"/share/"+strings.Repeat("A", 64)))
		if !shareReplyOriginMatches(body, origin) || shareReplyOriginMatches(body, "") || shareReplyOriginMatches(body, "https://other.example.test") {
			t.Fatalf("unexpected origin validation for %s", template)
		}
	}
	if matchesShareOriginHost(httptest.NewRequest(http.MethodGet, origin, nil), "") {
		t.Fatal("disabled origin matched a request")
	}
}

// firstShareHub is a primary hub with no sharing owner yet, as a fresh install is, and one full browser of its owner.
func firstShareHub(t *testing.T) (*Hub, *db.DB, string, string) {
	t.Helper()
	ctx := context.Background()
	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "https://app.example.test"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	tok := "tok-first-" + rand.Text()
	id := "dev-first-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "Owner Laptop", Kind: "web", Role: roleFull}, hashToken(tok)); err != nil {
		t.Fatal(err)
	}
	return h, store, id, tok
}

func shareSiteCall(t *testing.T, h *Hub, method, path, token, lang string, body any) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, "https://app.example.test"+path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(ManagerHeader, devicesOwner)
	if lang != "" {
		r.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func registerSharingOwner(t *testing.T, store *db.DB, issuer, id string) {
	t.Helper()
	ctx := t.Context()
	owner, err := store.CreateOwnerSubject(ctx, issuer, "Synthetic owner", "synthetic-admin", "Site test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, id, owner.Subject, "synthetic-admin", "Site test", 0); err != nil {
		t.Fatal(err)
	}
}

func TestSharingSiteNeverEnrollsCaller(t *testing.T) {
	h, store, id, token := firstShareHub(t)
	const route = "/api/v1/sharing/site"
	if code, view := shareSiteCall(t, h, http.MethodGet, route, token, "en", nil); code != 200 || view["can_edit"] != false || view["origin"] != "" || view["ready"] != false {
		t.Fatalf("without enrollment: %d %v", code, view)
	}
	try := func() {
		t.Helper()
		if code, view := shareSiteCall(t, h, http.MethodPut, route, token, "en", map[string]string{"origin": "links.example.test"}); code != 403 || view["code"] != "site_needs_admin" || h.sharingOrigin() != "" {
			t.Fatalf("unexpected write: %d %v", code, view)
		}
	}
	try()
	if subjects, err := store.OwnerSubjects(t.Context(), h.hubID()); err != nil || len(subjects) != 0 {
		t.Fatalf("created an owner: %v %v", subjects, err)
	}
	registerSharingOwner(t, store, h.hubID(), id)
	if _, err := store.CreateOwnerSubject(t.Context(), h.hubID(), "Second", "synthetic-admin", "Site test"); err != nil {
		t.Fatal(err)
	}
	try()
}

func TestSharingSiteStopsFollowingFormerSoleOwner(t *testing.T) {
	for _, change := range []string{"second owner", "withdrawal", "legacy setting"} {
		t.Run(change, func(t *testing.T) {
			hub, store, id, token := firstShareHub(t)
			registerSharingOwner(t, store, hub.hubID(), id)
			writeSyntheticShareSite(t, hub.cfg.dir)
			const site = "https://saved.example.test"
			code, view := shareSiteCall(t, hub, http.MethodPut, "/api/v1/sharing/site", token, "en", map[string]string{"origin": site})
			if code != 200 || view["origin"] != site {
				t.Fatalf("saving origin: %d %v", code, view)
			}
			switch change {
			case "second owner":
				if _, err := store.CreateOwnerSubject(t.Context(), hub.hubID(), "Second", "admin", "Site test"); err != nil {
					t.Fatal(err)
				}
			case "withdrawal":
				if _, err := store.WithdrawOwner(t.Context(), hub.hubID(), id, "admin", "Site test", 1); err != nil {
					t.Fatal(err)
				}
			case "legacy setting":
				if err := store.PutSetting(t.Context(), sharingSiteSetting, sharingSiteRecord{Origin: site, SetBy: id}); err != nil {
					t.Fatal(err)
				}
			}
			if change != "legacy setting" && hub.sharingOrigin() != "" {
				t.Fatal("cached origin survived a change in authority")
			}
			restarted := newTestHub(t)
			restarted.store = store
			restarted.cfg.PublicURL = hub.cfg.PublicURL
			restarted.loadSharingSite(t.Context())
			if restarted.sharingOrigin() != "" {
				t.Fatal("restart restored a site without its original sole owner")
			}
			restarted.cfg.Sharing = &SharingConfig{UsePublicURL: true}
			if origin, source, _ := restarted.sharingOriginTarget(); origin != hub.cfg.PublicURL || source != "default" {
				t.Fatalf("opted-in fallback: %q %q", origin, source)
			}
			restarted.cfg.Sharing.PublicOrigin = "https://configured.example.test"
			if origin, source, _ := restarted.sharingOriginTarget(); origin != restarted.cfg.Sharing.PublicOrigin || source != "config" {
				t.Fatalf("explicit origin: %q %q", origin, source)
			}
		})
	}
}

func TestSharingSiteSetInApp(t *testing.T) {
	ctx := context.Background()
	h, store, id, tok := firstShareHub(t)
	registerSharingOwner(t, store, h.hubID(), id)
	h.cfg.Sharing = &SharingConfig{UsePublicURL: true}

	code, view := shareSiteCall(t, h, http.MethodGet, "/api/v1/sharing/site", tok, "en", nil)
	if code != http.StatusOK || view["origin"] != "https://app.example.test" || view["default_origin"] != "https://app.example.test" ||
		view["source"] != "default" || view["ready"] != h.publicShareBuildExists() || view["private_network"] == true || view["can_edit"] != true {
		t.Fatalf("fresh public hub sharing site = %d %v", code, view)
	}
	if h.sharingOrigin() != "https://app.example.test" {
		t.Fatalf("default sharing origin = %q, want https://app.example.test", h.sharingOrigin())
	}
	if h.publicShareBuildExists() {
		if got := h.devicesConfigFor(devicesOwner).SharePublicOrigin; got != "https://app.example.test" {
			t.Fatalf("managers handed default origin %q", got)
		}
	}

	lanHost := netip.AddrFrom4([4]byte{192, 168, 1, 10}).String()
	cgnatHost := netip.AddrFrom4([4]byte{100, 64, 1, 2}).String()
	for _, tc := range []struct{ origin, code string }{
		{"not a url at all", "site_invalid"},
		{"https://share.example.test/path", "site_invalid"},
		{"ftp://share.example.test", "site_invalid"},
		{"http://" + lanHost + ":18660", "site_private_address"},
		{"http://127.0.0.1:18660", "site_private_address"},
		{"http://localhost:18660", "site_private_address"},
		{"http://" + cgnatHost + ":18660", "site_private_address"},
		{"https://my-mac.local", "site_private_address"},
		{"https://hub.internal", "site_private_address"},
		{"http://myhost:18660", "site_private_address"},
	} {
		code, out := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": tc.origin})
		if code != http.StatusBadRequest || out["code"] != tc.code {
			t.Fatalf("PUT %q = %d %v, want 400 %s", tc.origin, code, out, tc.code)
		}
		if msg, _ := out["error"].(string); msg == "" {
			t.Fatalf("PUT %q has no message: %v", tc.origin, out)
		}
	}
	if h.sharingOrigin() != "https://app.example.test" {
		t.Fatalf("a refused sharing site changed the default: %q", h.sharingOrigin())
	}

	// Setting an optional separate sharing address applies dedicated isolation at once.
	code, view = shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": " share.example.test/ "})
	if code != http.StatusOK || view["origin"] != "https://share.example.test" || view["default_origin"] != "https://app.example.test" ||
		view["source"] != "settings" || view["can_edit"] != true {
		t.Fatalf("PUT sharing site = %d %v", code, view)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://share.example.test" || src != "settings" || !dedicated {
		t.Fatalf("sharing origin target = (%q, %q, %v)", got, src, dedicated)
	}
	if b, err := store.OwnerBinding(ctx, h.hubID(), id); err != nil || b.Subject == nil {
		t.Fatalf("missing owner enrollment after saving: %+v, %v", b, err)
	}
	// Dedicated separate host returns 404 on non-share paths (never reaches the app).
	called := false
	handler := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://share.example.test/", nil))
	if called || w.Code != http.StatusNotFound {
		t.Fatalf("new sharing host fell through to the app: %d", w.Code)
	}
	if h.publicShareBuildExists() {
		if got := h.devicesConfigFor(devicesOwner).SharePublicOrigin; got != "https://share.example.test" {
			t.Fatalf("managers are handed %q", got)
		}
	}

	// A restart reads it back as dedicated.
	h2 := newTestHub(t)
	h2.store = store
	h2.cfg.PublicURL = h.cfg.PublicURL
	h2.loadSharingSite(ctx)
	if got, src, dedicated := h2.sharingOriginTarget(); got != "https://share.example.test" || src != "settings" || !dedicated {
		t.Fatalf("after a restart the sharing origin is (%q, %q, %v)", got, src, dedicated)
	}

	// Clearing it reverts to the hub's own public address by default.
	if code, view := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": ""}); code != http.StatusOK ||
		view["origin"] != "https://app.example.test" || view["source"] != "default" {
		t.Fatalf("clear = %d %v", code, view)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://app.example.test" || src != "default" || dedicated {
		t.Fatalf("after clear target = (%q, %q, %v)", got, src, dedicated)
	}

	// Setting the hub's own public address explicitly is allowed and stays same-origin (never locks out /).
	if code, view := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "app.example.test"}); code != http.StatusOK ||
		view["origin"] != "https://app.example.test" || view["source"] != "settings" {
		t.Fatalf("PUT own app origin = %d %v", code, view)
	}
	called = false
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil))
	if !called {
		t.Fatal("same-origin setting locked out the app root")
	}

	// hub.json wins and is changed there.
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "https://links.example.test"}
	_, view = shareSiteCall(t, h, http.MethodGet, "/api/v1/sharing/site", tok, "en", nil)
	if view["origin"] != "https://links.example.test" || view["source"] != "config" || view["can_edit"] != false || view["reason"] != "config" {
		t.Fatalf("hub.json sharing site view = %v", view)
	}
	if code, out := shareSiteCall(t, h, http.MethodPut, "/api/v1/sharing/site", tok, "en", map[string]string{"origin": "https://share.example.test"}); code != http.StatusForbidden || out["code"] != "site_config" {
		t.Fatalf("PUT over hub.json = %d %v", code, out)
	}
	h.cfg.Sharing = nil

	// Private network mode refuses public links altogether.
	h.cfg.Security.PrivateNetworkOnly = true
	if _, code := h.checkSharingSite("https://share.example.test"); code != "site_private_network" {
		t.Fatalf("sharing site in private network mode = %q, want site_private_network", code)
	}
	r := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/v1/sharing/site", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if release, reason := h.admitSharingSiteEditor(ctx, r); release != nil || reason != "private_network" {
		t.Fatalf("editor in private network mode = %v %q", release != nil, reason)
	}
	pv := h.sharingSiteView(ctx, r)
	if pv.Origin != "" || pv.Ready || !pv.PrivateNetwork || pv.CanEdit || pv.Reason != "private_network" {
		t.Fatalf("private network mode view = %+v", pv)
	}
	h.cfg.Security.PrivateNetworkOnly = false

}

// A hub configured only with a private address reports private_network=true and no default origin; saving the public
// reverse-proxy address the owner opened Persona with enables sharing in same-origin mode without locking out "/".
func TestSharingSitePrivateNetworkHubAndOneClickFix(t *testing.T) {
	ctx := context.Background()
	h, store, id, tok := firstShareHub(t)
	registerSharingOwner(t, store, h.hubID(), id)
	lanURL := "http://" + netip.AddrFrom4([4]byte{192, 168, 1, 10}).String() + ":18660"
	h.cfg.PublicURL = lanURL

	r := httptest.NewRequest(http.MethodGet, lanURL+"/api/v1/sharing/site", nil)
	r.RemoteAddr = netip.AddrFrom4([4]byte{192, 168, 1, 20}).String() + ":12345"
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, r)
	var view map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if w.Code != http.StatusOK || view["origin"] != "" || view["ready"] != false || view["private_network"] != true || view["can_edit"] != true {
		t.Fatalf("private hub GET sharing site = %d %v", w.Code, view)
	}

	// Saving the owner's public reverse-proxy address succeeds and stays same-origin (also after restart).
	putReq := httptest.NewRequest(http.MethodPut, "https://proxy.example.test/api/v1/sharing/site", bytes.NewReader([]byte(`{"origin":"https://proxy.example.test"}`)))
	putReq.Header.Set("Authorization", "Bearer "+tok)
	putReq.Header.Set("Origin", "https://proxy.example.test")
	putReq.Header.Set("Content-Type", "application/json")
	pw := httptest.NewRecorder()
	h.routes().ServeHTTP(pw, putReq)
	var out map[string]any
	_ = json.Unmarshal(pw.Body.Bytes(), &out)
	if pw.Code != http.StatusOK || out["origin"] != "https://proxy.example.test" || out["source"] != "settings" || out["private_network"] == true {
		t.Fatalf("PUT reverse-proxy origin = %d %v", pw.Code, out)
	}
	if got, src, dedicated := h.sharingOriginTarget(); got != "https://proxy.example.test" || src != "settings" || dedicated {
		t.Fatalf("reverse-proxy target = (%q, %q, %v), want same-origin", got, src, dedicated)
	}
	appCalled := false
	disp := h.sharingDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { appCalled = true; w.WriteHeader(http.StatusNoContent) }))
	rw := httptest.NewRecorder()
	disp.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "https://proxy.example.test/", nil))
	if !appCalled || rw.Code != http.StatusNoContent {
		t.Fatalf("same-origin reverse-proxy app root = %d (called=%v), want 204", rw.Code, appCalled)
	}

	// After a restart, the saved SameOrigin flag keeps "/" serving the app.
	h2 := newTestHub(t)
	h2.store = store
	h2.cfg.PublicURL = h.cfg.PublicURL
	h2.loadSharingSite(ctx)
	if got, src, dedicated := h2.sharingOriginTarget(); got != "https://proxy.example.test" || src != "settings" || dedicated {
		t.Fatalf("after restart reverse-proxy target = (%q, %q, %v), want same-origin", got, src, dedicated)
	}
}
