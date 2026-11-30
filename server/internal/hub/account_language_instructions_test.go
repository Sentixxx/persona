package hub

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/i18n"
)

const accountLanguagePath = "/api/v1/settings/account-language"

// The account language must reach the manager's real prepare renderer, whose text the node writes to both CLAUDE.md
// and AGENTS.md. A connected but unpaired browser and a paired full-role device may change their own locale without
// changing those files; only the explicit API does.
func TestAccountLanguageControlsPreparedInstructions(t *testing.T) {
	h, node := conversationsHub(t)
	a := assistantOf(t, h)
	mux := h.routes()
	ctx := context.Background()

	managerLanguage := func(want i18n.Lang) {
		t.Helper()
		eventually(t, 5*time.Second, "manager receives the account language", func() bool {
			hello, err := a.bh.Hello(ctx)
			return err == nil && hello.Locale == string(want)
		})
	}
	instructions := func() string {
		t.Helper()
		node.mu.Lock()
		node.instructions = ""
		node.mu.Unlock()
		if _, err := a.svc.Start(ctx, assistant.StartParams{Text: "Fixture message", Untitled: true}); err != nil {
			t.Fatal(err)
		}
		node.mu.Lock()
		defer node.mu.Unlock()
		if node.instructions == "" {
			t.Fatal("assistant.prepare received no instructions")
		}
		return node.instructions
	}
	assertSaved := func(want i18n.Lang) {
		t.Helper()
		var saved i18n.Lang
		if found, err := h.store.Setting(ctx, userLocaleSetting, &saved); err != nil || !found || saved != want {
			t.Fatalf("stored locale = %q, found = %t, error = %v, want %q", saved, found, err, want)
		}
		if got := h.userLang(); got != want {
			t.Fatalf("effective locale = %q, want %q", got, want)
		}
	}

	paired := helloFrom(h, "dev_phone", `{"locale":"en"}`)
	browser := helloFrom(h, "", `{"device_id":"web-test","locale":"en"}`)
	assertSaved(i18n.En)
	managerLanguage(i18n.En)
	before := instructions()
	if !strings.Contains(before, "用English回答") {
		t.Fatalf("generated instructions should ask for English: %q", before)
	}

	for _, tc := range []struct {
		client *client
		hello  string
	}{
		{browser, `{"device_id":"web-test","locale":"ja"}`},
		{paired, `{"locale":"ja"}`},
	} {
		h.onClientHello(tc.client, []byte(tc.hello))
		if got := tc.client.lang(); got != i18n.Ja {
			t.Fatalf("connection locale = %q, want ja", got)
		}
		h.waitHelloWrites()
		assertSaved(i18n.En)
		if got := instructions(); got != before {
			t.Fatalf("a client locale changed CLAUDE.md/AGENTS.md instructions:\n%s\n---\n%s", before, got)
		}
	}

	if code, body := call(t, mux, http.MethodPut, accountLanguagePath, h.cfg.Token, `{"locale":"ja"}`); code != http.StatusOK ||
		body["locale"] != "ja" || body["configured"] != true {
		t.Fatalf("PUT account language: %d %v", code, body)
	}
	assertSaved(i18n.Ja)
	managerLanguage(i18n.Ja)
	if got := instructions(); !strings.Contains(got, "用日本語回答") || strings.Contains(got, "用English回答") {
		t.Fatalf("generated instructions should now ask for Japanese: %q", got)
	}
}
