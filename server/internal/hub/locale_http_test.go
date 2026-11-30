package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func accountLanguageCall(t *testing.T, h *Hub, method, body string) (*httptest.ResponseRecorder, map[string]any) {
	return accountLanguageCallInLanguage(t, h, method, body, "")
}

func accountLanguageCallInLanguage(t *testing.T, h *Hub, method, body string, lang i18n.Lang) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	h.accountLanguageRoutes(mux)
	r := httptest.NewRequest(method, "/api/v1/settings/account-language", strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{ID: "dev", Role: roleFull}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(&routeLanguageWriter{ResponseWriter: w, language: lang}, r)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: invalid JSON %q: %v", method, w.Body.String(), err)
		}
	}
	return w, out
}

func TestAccountLanguageAPIInvalidLocaleIsLocalized(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		w, got := accountLanguageCallInLanguage(t, h, http.MethodPut, `{"locale":"fr"}`, lang)
		if w.Code != http.StatusBadRequest || got["code"] != "invalid_locale" ||
			!strings.Contains(w.Body.String(), i18n.T(lang, "hub-locale.invalid_locale")) {
			t.Errorf("%s invalid locale: %d %s", lang, w.Code, w.Body.String())
		}
	}
}

func TestAccountLanguageAPIRecoversCorruptStoredValue(t *testing.T) {
	for _, raw := range []string{`{"locale":"ja"}`, `42`} {
		t.Run(raw, func(t *testing.T) {
			h := newTestHub(t)
			h.cfg.InitialLocale = i18n.En
			store := &settingsStore{vals: map[string][]byte{userLocaleSetting: []byte(raw)}}
			h.store = store

			w, got := accountLanguageCallInLanguage(t, h, http.MethodGet, "", i18n.En)
			if w.Code != http.StatusOK || got["locale"] != string(i18n.En) || got["configured"] != true {
				t.Fatalf("corrupt GET: %d %s", w.Code, w.Body.String())
			}
			w, got = accountLanguageCallInLanguage(t, h, http.MethodPut, `{"locale":"ja"}`, i18n.En)
			if w.Code != http.StatusOK || got["locale"] != string(i18n.Ja) || got["configured"] != true {
				t.Fatalf("repair PUT: %d %s", w.Code, w.Body.String())
			}
			if h.userLang() != i18n.Ja || string(store.vals[userLocaleSetting]) != `"ja"` {
				t.Fatalf("repair stored %s, effective %s", store.vals[userLocaleSetting], h.userLang())
			}
		})
	}
}

func TestAccountLanguageAPIReadFailureRemainsUnavailable(t *testing.T) {
	broken := &unreadableSettings{
		settingsStore: &settingsStore{vals: map[string][]byte{userLocaleSetting: []byte(`"ja"`)}},
	}
	broken.fail.Store(true)
	h := newTestHub(t)
	h.cfg.InitialLocale = i18n.En
	h.store = broken
	var logs bytes.Buffer
	h.logger = log.New(&logs, "", 0)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		logs.Reset()
		w, got := accountLanguageCallInLanguage(t, h, method, `{"locale":"en"}`, i18n.En)
		if w.Code != http.StatusServiceUnavailable || got["code"] != "internal" ||
			!strings.Contains(w.Body.String(), i18n.T(i18n.En, "http-status.unavailable")) ||
			strings.Contains(w.Body.String(), "database unavailable") ||
			!strings.Contains(logs.String(), "database unavailable") {
			t.Fatalf("%s with unreadable store: %d %s (logs: %q)", method, w.Code, w.Body.String(), logs.String())
		}
	}
}

func TestAccountLanguageAPISeedUpdateAndValidation(t *testing.T) {
	h := newTestHub(t)
	store := &settingsStore{vals: map[string][]byte{}}
	h.store = store

	w, got := accountLanguageCall(t, h, http.MethodGet, "")
	if w.Code != http.StatusOK || got["locale"] != string(i18n.ZhHans) || got["configured"] != false {
		t.Fatalf("fresh GET: %d %s", w.Code, w.Body.String())
	}
	w, got = accountLanguageCall(t, h, http.MethodPut, `{"locale":"en"}`)
	if w.Code != http.StatusOK || got["locale"] != string(i18n.En) || got["configured"] != true ||
		string(store.vals[userLocaleSetting]) != `"en"` || h.userLang() != i18n.En {
		t.Fatalf("PUT en: %d %s, stored %s, effective %s", w.Code, w.Body.String(), store.vals[userLocaleSetting], h.userLang())
	}
	writes := store.puts

	w, _ = accountLanguageCall(t, h, http.MethodPut, `{"locale":"en"}`)
	if w.Code != http.StatusOK || store.puts != writes {
		t.Fatalf("same-language PUT wrote again: %d %s, writes %d -> %d", w.Code, w.Body.String(), writes, store.puts)
	}
	w, _ = accountLanguageCall(t, h, http.MethodPut, `{"locale":"fr"}`)
	if w.Code != http.StatusBadRequest || string(store.vals[userLocaleSetting]) != `"en"` || h.userLang() != i18n.En {
		t.Fatalf("invalid PUT: %d %s, stored %s, effective %s", w.Code, w.Body.String(), store.vals[userLocaleSetting], h.userLang())
	}
}

type accountLanguageFailingStore struct {
	*settingsStore
	failWrite bool
}

func (s *accountLanguageFailingStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.failWrite {
		return errors.New("database unavailable")
	}
	return s.settingsStore.PutSetting(ctx, key, value)
}

func TestAccountLanguageAPIWriteFailureLeavesLanguageUnchanged(t *testing.T) {
	store := &accountLanguageFailingStore{settingsStore: &settingsStore{vals: map[string][]byte{userLocaleSetting: []byte(`"en"`)}}}
	h := newTestHub(t)
	h.store = store
	h.loadUserLang(context.Background())
	var logs bytes.Buffer
	h.logger = log.New(&logs, "", 0)

	store.failWrite = true
	w, _ := accountLanguageCallInLanguage(t, h, http.MethodPut, `{"locale":"ja"}`, i18n.En)
	if w.Code != http.StatusServiceUnavailable || h.userLang() != i18n.En || string(store.vals[userLocaleSetting]) != `"en"` ||
		!strings.Contains(w.Body.String(), i18n.T(i18n.En, "http-status.unavailable")) ||
		strings.Contains(w.Body.String(), "database unavailable") || !strings.Contains(logs.String(), "database unavailable") {
		t.Fatalf("failed PUT: %d %s, effective %s, stored %s", w.Code, w.Body.String(), h.userLang(), store.vals[userLocaleSetting])
	}
	store.failWrite = false
	w, got := accountLanguageCall(t, h, http.MethodPut, `{"locale":"ja"}`)
	if w.Code != http.StatusOK || got["locale"] != string(i18n.Ja) || h.userLang() != i18n.Ja {
		t.Fatalf("PUT after recovery: %d %s, effective %s", w.Code, w.Body.String(), h.userLang())
	}
}

func TestAccountLanguageExplicitWriteWinsAQueuedHelloSeed(t *testing.T) {
	h := newTestHub(t)
	store := &settingsStore{vals: map[string][]byte{}}
	h.store = store
	h.loadUserLang(context.Background())

	h.noteUserLang("dev_phone", i18n.En)
	state, changed, err := h.setAccountLanguage(context.Background(), i18n.Ja)
	if err != nil || !changed || state.Locale != i18n.Ja {
		t.Fatalf("explicit write: %+v changed=%v err=%v", state, changed, err)
	}
	h.waitHelloWrites()
	if h.userLang() != i18n.Ja || string(store.vals[userLocaleSetting]) != `"ja"` {
		t.Fatalf("queued hello overwrote the explicit language: %s / %s", h.userLang(), store.vals[userLocaleSetting])
	}
}

// The explicit setting refreshes the manager's hello, from which the assistant regenerates its CLAUDE.md. A client's
// later locale must leave both the stored account language and the hello unchanged.
func TestAccountLanguageAPIUpdatesAndNotifiesAssistant(t *testing.T) {
	h := newTestHub(t)
	store := &settingsStore{vals: map[string][]byte{}}
	h.store = store
	a := connectAssistant(t, h)
	ctx := context.Background()

	w, _ := accountLanguageCall(t, h, http.MethodPut, `{"locale":"en"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
	}
	eventually(t, 5*time.Second, "the assistant receives the account language change", func() bool {
		hello, _ := a.bh.Hello(ctx)
		return hello.Locale == string(i18n.En)
	})
	if got := h.assistantHelloFor(ctx, assistantwire.AssistantID).Locale; got != string(i18n.En) {
		t.Fatalf("assistant hello locale = %q, want en", got)
	}

	helloFrom(h, "dev_phone", `{"locale":"ja"}`)
	if h.userLang() != i18n.En || string(store.vals[userLocaleSetting]) != `"en"` {
		t.Fatalf("client locale moved the account: %s / %s", h.userLang(), store.vals[userLocaleSetting])
	}
	if got := h.assistantHelloFor(ctx, assistantwire.AssistantID).Locale; got != string(i18n.En) {
		t.Fatalf("client locale changed the instruction language: %q", got)
	}
}
