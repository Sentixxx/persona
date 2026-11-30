package hub

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The user's language (docs/protocol/i18n.md "Protocol"): the account-wide language the user chose, kept in Postgres
// settings. Whatever the hub writes for people without a request in front of it reads in it: pushes to a device that
// gave no locale of its own, the assistant's answers, injected messages, task notifications, the bots' replies. Until
// a client says one it is the language the hub was installed in (hub.json initial_locale, #5519), else zh-Hans, what
// the hub wrote before.
//
// client_hello.locale scopes its value to that connection and may seed this account-wide value only when it has never
// been set. After that, only the explicit account-language setting changes it. Each full-role device's last locale is
// still kept (deviceLocalesSetting) for compatibility, but it no longer decides the account-wide language: a Mac in
// English and an iPhone in Chinese must not flip it, or the Inbox summaries and generated instructions, at reconnect.

const (
	userLocaleSetting    = "user_locale"
	deviceLocalesSetting = "hub.device_locales"
	deviceLocalesMax     = 64  // the devices whose language changed last (or which were seen first last) are kept
	deviceLangKeyMax     = 128 // a hello's device_id longer than this is not a device to remember
)

// deviceLocale is what one device last said in client_hello.locale, and when that changed (or was first said).
type deviceLocale struct {
	Locale i18n.Lang `json:"locale"`
	At     time.Time `json:"at"`
}

// userLangs is the state behind the user's language; mu serializes the hellos that decide it.
type userLangs struct {
	mu         sync.Mutex
	userLoaded bool                    // user_locale was read (or there is no store)
	userSet    bool                    // user_locale exists in the store; only the explicit setting may change it from now on
	loaded     bool                    // byDevice was read from the store
	byDevice   map[string]deviceLocale // deviceLangKey -> its last locale
	pendingMu  sync.Mutex
	pending    []userLangUpdate
	flushing   bool
	changed    chan struct{}
}

func (h *Hub) loadUserLang(ctx context.Context) {
	h.langs.mu.Lock()
	defer h.langs.mu.Unlock()
	h.loadUserLangLocked(ctx)
}

func (h *Hub) loadUserLangLocked(ctx context.Context) bool {
	if h.store == nil {
		h.langs.userLoaded = true
		return true
	}
	var raw json.RawMessage
	ok, err := h.store.Setting(ctx, userLocaleSetting, &raw)
	if err != nil {
		h.logf("load %s: %v", userLocaleSetting, err)
		return false // read again at the next hello, before any decides it
	}
	h.langs.userLoaded = true
	// Existence is the seed boundary. A corrupt stored value is still not permission for the next client_hello to
	// replace it; an explicit account-language write repairs it.
	h.langs.userSet = ok
	if !ok {
		return true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		h.logf("ignoring %s: stored value is not a string", userLocaleSetting)
		return true
	}
	if l := i18n.Lang(s); ok && i18n.Valid(l) {
		h.userLocale.Store(l)
	} else {
		h.logf("ignoring invalid %s: %q", userLocaleSetting, s)
	}
	return true
}

func (h *Hub) loadDeviceLocalesLocked(ctx context.Context) bool {
	g := &h.langs
	if g.loaded {
		return true
	}
	if h.store == nil {
		if g.byDevice == nil {
			g.byDevice = map[string]deviceLocale{}
		}
		g.loaded = true
		return true
	}
	var stored map[string]deviceLocale
	if _, err := h.store.Setting(ctx, deviceLocalesSetting, &stored); err != nil {
		h.logf("load %s: %v", deviceLocalesSetting, err)
		return false // read again at the next hello, without treating an error as no known devices
	}
	byDevice := make(map[string]deviceLocale, len(stored))
	for k, v := range stored {
		if i18n.Valid(v.Locale) {
			byDevice[k] = v
		}
	}
	g.byDevice = byDevice
	g.loaded = true
	return true
}

// userLang is the user's language; until a device says one, the language the hub was installed in (hub.json
// initial_locale), else zh-Hans.
func (h *Hub) userLang() i18n.Lang {
	if l, ok := h.userLocale.Load().(i18n.Lang); ok && i18n.Valid(l) {
		return l
	}
	if h.cfg != nil && i18n.Valid(h.cfg.InitialLocale) {
		return h.cfg.InitialLocale
	}
	return i18n.Default
}

// noteUserLang records the language l a full-role client said in client_hello from the device key (deviceLangKey).
// The language is scoped to this connection. It seeds the account-wide user language only when user_locale has never
// been set; after that only the explicit account-language setting changes it. A key of "" (a client that names no
// device) may still provide the first-device seed.
// The consumer applies reports in their hub-wide message order and saves at most one snapshot per locale setting.
// The connection's own c.meta.Locale was already updated, so its replies never wait for this persistence (#6889).
func (h *Hub) noteUserLang(key string, l i18n.Lang) {
	if !i18n.Valid(l) {
		return
	}
	update := userLangUpdate{key: key, lang: l, at: time.Now().UTC().Truncate(time.Second)}
	if h.store == nil {
		h.writeUserLangs([]userLangUpdate{update})
		return
	}
	g := &h.langs
	h.startHelloWriters()
	if !h.admitHelloReport(h.helloWrites.langsSlot, helloStoreTimeout, &h.helloWrites.langsDrop, deviceLocalesSetting) {
		return
	}
	g.pendingMu.Lock()
	g.pending = append(g.pending, update)
	g.pendingMu.Unlock()
	wakeHelloWriter(h.helloWrites.langsWake)
}

// writeUserLangs applies batch in order. Both required settings must load before any report is applied: in particular,
// an absent user locale plus a failed device-locale read must not save a first device's language over what is stored.
func (h *Hub) writeUserLangs(batch []userLangUpdate) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !h.prepareUserLangs(ctx, batch) {
		return
	}
	h.writeUserLangsLoaded(ctx, batch)
}

func (h *Hub) prepareUserLangs(ctx context.Context, batch []userLangUpdate) bool {
	g := &h.langs
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.userLoaded && !h.loadUserLangLocked(ctx) {
		return false
	}
	needDevices := false
	for _, update := range batch {
		needDevices = needDevices || update.key != ""
	}
	return !needDevices || h.loadDeviceLocalesLocked(ctx)
}

func (h *Hub) writeUserLangsLoaded(ctx context.Context, batch []userLangUpdate) {
	g := &h.langs
	g.mu.Lock()
	deviceDirty := false
	var seed i18n.Lang
	wantsSeed := false
	for _, update := range batch {
		key, l := update.key, update.lang
		if key != "" {
			var prev deviceLocale
			prev, known := g.byDevice[key]
			same := known && prev.Locale == l
			if !same {
				g.byDevice[key] = deviceLocale{Locale: l, At: update.at}
				pruneDeviceLocales(g.byDevice)
				deviceDirty = true
			}
		}
		if !g.userSet && !wantsSeed {
			seed, wantsSeed = l, true
		}
	}
	// Persist the first seed under the same lock an explicit update takes. Otherwise an explicit language that lands
	// while this batch waits to write could be overwritten by the older client_hello value afterwards.
	seeded := false
	if wantsSeed {
		savable := true
		if h.store != nil {
			if err := h.store.PutSetting(ctx, userLocaleSetting, string(seed)); err != nil {
				h.logf("save %s: %v", userLocaleSetting, err)
				savable = false // leave it unset so the next hello can retry
			}
		}
		if savable {
			h.userLocale.Store(seed)
			g.userSet = true
			seeded = true
		}
	}
	var deviceSnapshot map[string]deviceLocale
	if deviceDirty {
		deviceSnapshot = maps.Clone(g.byDevice)
	}
	g.mu.Unlock()

	if deviceDirty && h.store != nil {
		if err := h.store.PutSetting(ctx, deviceLocalesSetting, deviceSnapshot); err != nil {
			h.logf("save %s: %v", deviceLocalesSetting, err)
		}
	}
	if seeded {
		h.logf("user language: %s", seed)
		h.assistantUpdated() // its CLAUDE.md asks it to answer in this language
	}
}

// deviceLangKey is the device c speaks for, for its language: its device credential, else (the main token, or a
// pairing token about to be traded for a credential) the device_id its hello gave; "" when it names neither.
func deviceLangKey(c *client, meta clientMeta) string {
	if c.device != "" && !strings.HasPrefix(c.device, "pair_") {
		return c.device
	}
	if id := strings.TrimSpace(meta.DeviceID); id != "" && len(id) <= deviceLangKeyMax {
		return "hello:" + id
	}
	return ""
}

// pruneDeviceLocales keeps the deviceLocalesMax devices whose language was said or changed last.
func pruneDeviceLocales(m map[string]deviceLocale) {
	if len(m) <= deviceLocalesMax {
		return
	}
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, func(a, b string) int {
		if c := m[b].At.Compare(m[a].At); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, k := range keys[deviceLocalesMax:] {
		delete(m, k)
	}
}

// requestLang is the language of a request's response: its Accept-Language, else the user's.
func (h *Hub) requestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	return i18n.FromRequest(r).Or(h.userLang())
}

// lang is the language of what goes to this connection: what it said in client_hello, else its upgrade request's
// Accept-Language, else the user's.
func (c *client) lang() i18n.Lang {
	c.mu.Lock()
	l := i18n.Lang(c.meta.Locale)
	c.mu.Unlock()
	if i18n.Valid(l) {
		return l
	}
	if i18n.Valid(c.acceptLang) {
		return c.acceptLang
	}
	if c.hub != nil {
		return c.hub.userLang()
	}
	return i18n.Default
}

// contextLang is the language of what ctx is doing for people: its request's (i18n.With), else the user's.
func (h *Hub) contextLang(ctx context.Context) i18n.Lang {
	if l := i18n.From(ctx); i18n.Valid(l) {
		return l
	}
	if h == nil {
		return i18n.Default
	}
	return h.userLang()
}
