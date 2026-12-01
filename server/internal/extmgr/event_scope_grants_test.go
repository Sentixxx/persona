package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// installEventPackage installs the test UI package as extension id (only example-ui's program runs: it says it is that one) with these permissions and subscriptions.
func installEventPackage(t *testing.T, h *Manager, id string, permissions map[string]any, subscribe []string) {
	t.Helper()
	dir := uiPackage(t)
	path := filepath.Join(dir, extension.ManifestFile)
	raw, _ := os.ReadFile(path)
	var manifest map[string]any
	_ = json.Unmarshal(raw, &manifest)
	manifest["id"] = id
	permissions["launcher_keys"] = true
	manifest["permissions"] = permissions
	manifest["contributes"] = map[string]any{"ui": []any{map[string]any{"id": "home", "title": "Home", "placement": "plugin_page"}},
		"events": []any{map[string]any{"id": id, "subscribe": subscribe}}}
	raw, _ = json.Marshal(manifest)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source":"dir:`+dir+`"}`)
	if code != 200 {
		t.Fatalf("preview %s: %d %v", id, code, pv)
	}
	if id != "example-declared" && !strings.Contains(fmt.Sprint(pv["warnings"]), "contributes.events") && permissions["hub_api"] == nil {
		t.Fatalf("%s: a subscription without its scope is warned of before installing: %v", id, pv["warnings"])
	}
	if code, out := call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("install %s: %d %v", id, code, out)
	}
}

// eventAudits are the implied-grant audit rows of extension id, as "action topics".
func eventAudits(store *extensionStore, id string) []string {
	var out []string
	for _, a := range store.audits() {
		if a.plugin == id && strings.HasPrefix(a.action, "event_scope_implied") {
			var d struct {
				Topics []string `json:"topics"`
			}
			_ = json.Unmarshal(a.detail, &d)
			out = append(out, a.action+" "+strings.Join(d.Topics, ","))
		}
	}
	return out
}

// restartEventGrants reads the grants again as a new start of the manager does, after a Load that listed every row.
func restartEventGrants(ps *extensions) { restartEventGrantsListed(ps, true) }

// restartEventGrantsListed is a new start whose registry Load did (listed) or did not list every row.
func restartEventGrantsListed(ps *extensions, listed bool) {
	ps.eventGrants.mu.Lock()
	ps.eventGrants.settings = eventGrantSettings{}
	ps.eventGrants.audits = nil
	ps.eventGrants.mu.Unlock()
	ps.loadEventGrants(context.Background(), listed)
}

// storedEventGrants is the setting as the database has it.
func storedEventGrants(t *testing.T, store *extensionStore) eventGrantSettings {
	t.Helper()
	var saved eventGrantSettings
	if _, err := store.Setting(context.Background(), extensionEventGrantsKey, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

// editEventGrants changes the stored setting, as another start (or another manager) left it.
func editEventGrants(t *testing.T, store *extensionStore, edit func(*eventGrantSettings)) {
	t.Helper()
	saved := storedEventGrants(t, store)
	if saved.Considered == nil {
		saved.Considered = map[string]installRevision{}
	}
	if saved.Grants == nil {
		saved.Grants = map[string]impliedGrant{}
	}
	edit(&saved)
	if err := store.PutSetting(context.Background(), extensionEventGrantsKey, saved); err != nil {
		t.Fatal(err)
	}
}

// #19435: an extension installed before agent.needs_you, agent.finished and inbox.changed needed a scope keeps hearing
// what it subscribed to through a one-time implied grant: recorded and audited once, idempotent across restarts,
// shown with its permissions, revocable (and then not told), forgotten with the extension. One installed after, one
// that declares a scope and a legacy full-hub one are given none, and the full-hub one is told as before.
func TestImpliedEventGrantsForOlderInstalls(t *testing.T) {
	h, store := extensionTestHub(t)
	ps := h.extensions
	ctx := context.Background()
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	installEventPackage(t, h, "example-ui", map[string]any{}, all)
	installEventPackage(t, h, "example-kb", map[string]any{"hub": []any{"kb.read"}}, []string{"agent.finished"})
	installEventPackage(t, h, "example-declared", map[string]any{"hub": []any{"agents.attention", "inbox.read"}}, all)
	installEventPackage(t, h, "example-legacy", map[string]any{"hub_api": true}, all)

	told := func(topic string) []string { return ps.eventSubscribers(topic) }
	// As a hub of this change first starts: nothing was seeded yet.
	if err := store.PutSetting(ctx, extensionEventGrantsKey, eventGrantSettings{}); err != nil {
		t.Fatal(err)
	}
	restartEventGrants(ps)
	for _, topic := range all {
		want := []string{"example-declared", "example-legacy", "example-ui"}
		if topic == "agent.finished" {
			want = []string{"example-declared", "example-kb", "example-legacy", "example-ui"}
		}
		if got := told(topic); !slices.Equal(got, want) {
			t.Errorf("%s: told %v, want %v", topic, got, want)
		}
	}
	if got := eventAudits(store, "example-ui"); !slices.Equal(got, []string{"event_scope_implied agent.needs_you,agent.finished,inbox.changed"}) {
		t.Fatalf("the implied grant's audit: %v", got)
	}
	if got := eventAudits(store, "example-kb"); !slices.Equal(got, []string{"event_scope_implied agent.finished"}) {
		t.Fatalf("the implied grant's audit: %v", got)
	}
	for _, id := range []string{"example-declared", "example-legacy"} {
		if got := eventAudits(store, id); len(got) != 0 {
			t.Fatalf("%s holds a scope and needs no implied grant: %v", id, got)
		}
	}
	if saved := storedEventGrants(t, store); len(saved.Grants["example-ui"].Topics) != 3 || len(saved.Considered) != 4 {
		t.Fatalf("saved %+v", saved)
	}

	// A restart grants nothing again, and keeps what it granted.
	restartEventGrants(ps)
	restartEventGrants(ps)
	if got := eventAudits(store, "example-ui"); len(got) != 1 {
		t.Fatalf("granted again on a restart: %v", got)
	}
	if !slices.Contains(told("inbox.changed"), "example-ui") {
		t.Fatal("a restart dropped the implied grant")
	}

	// Shown with its permissions, in the request's language.
	mux := h.routes()
	master := h.cfg.Token
	implied := func() string {
		_, d := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", master, "")
		for _, line := range d["permissions"].([]any) {
			if l := line.(map[string]any); l["key"] == "implied_events" {
				return fmt.Sprint(l["detail"])
			}
		}
		return ""
	}
	if got := implied(); !strings.Contains(got, "Agent") || !strings.Contains(got, "收件箱") { // the hub's default language in tests
		t.Fatalf("the implied grant is shown with its permissions: %q", got)
	}
	if _, d := call(t, mux, "GET", "/api/v1/extensions/example-declared/-/", master, ""); strings.Contains(fmt.Sprint(d["permissions"]), "implied_events") {
		t.Fatal("an extension granted its scopes shows no implied grant")
	}

	// Delivered to the program as it was before.
	waitLong(t, "example-ui running", func() bool { p := ps.get("example-ui"); return p != nil && p.proc != nil && p.proc.Ready() })
	b1Emit(h, "agent.finished", map[string]any{"machine_id": "mac", "session_id": "s1", "title": "Done"})
	waitLong(t, "agent.finished told through the implied grant", func() bool {
		_, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/home", master, `{}`)
		return strings.Contains(fmt.Sprint(out["view"]), "value:1")
	})

	// Revoked by the owner: one topic, then the rest. A device that can only read cannot.
	if code, _ := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=inbox.changed", deviceToken("dev_watch", "readonly"), ""); code == 200 {
		t.Fatal("a read-only device revoked a grant")
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=kb.changed", master, ""); code != 400 {
		t.Fatalf("revoking what no implied grant holds: %d %v", code, out)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=inbox.changed", deviceToken("dev_phone", roleFull), ""); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if slices.Contains(told("inbox.changed"), "example-ui") || !slices.Contains(told("agent.finished"), "example-ui") {
		t.Fatal("revoking one topic stops that one only")
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events", master, ""); code != 200 {
		t.Fatalf("revoke all: %d %v", code, out)
	}
	for _, topic := range all {
		if slices.Contains(told(topic), "example-ui") {
			t.Errorf("%s: still told after the revoke", topic)
		}
	}
	if got := implied(); got != "" {
		t.Fatalf("a revoked grant is still shown: %q", got)
	}
	// Revoking again changes nothing and writes nothing.
	call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events", master, "")
	got := eventAudits(store, "example-ui")
	if len(got) != 3 || got[1] != "event_scope_implied_revoke inbox.changed" || got[2] != "event_scope_implied_revoke agent.needs_you,agent.finished" {
		t.Fatalf("the audit of the revokes: %v", got)
	}
	// A restart does not grant it again.
	restartEventGrants(ps)
	if slices.Contains(told("agent.finished"), "example-ui") || len(eventAudits(store, "example-ui")) != 3 {
		t.Fatal("a restart gave back a revoked grant")
	}

	// Installed after the one-time pass: never given one, restart or not.
	installEventPackage(t, h, "example-newer", map[string]any{}, all)
	restartEventGrants(ps)
	for _, topic := range all {
		if slices.Contains(told(topic), "example-newer") {
			t.Errorf("%s: a new install without the scope is told", topic)
		}
	}

	// Uninstalled, its grant goes with it.
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-kb/-/", master, ""); code != 200 {
		t.Fatalf("uninstall: %d %v", code, out)
	}
	after := storedEventGrants(t, store)
	if _, ok := after.Grants["example-kb"]; ok {
		t.Fatalf("an uninstalled extension's grant stays: %+v", after)
	}
	if _, ok := after.Considered["example-kb"]; ok {
		t.Fatalf("an uninstalled extension stays considered: %+v", after)
	}
}

// The check is kept per install, not as one flag for the hub (#19435): a start whose Load failed checks nothing and
// leaves the rows to the next; an install written by a manager without this code (rolled back to) is checked at the
// next start; a grant made for an earlier install of the id holds nothing for a new one, and one of a key installed no
// more is dropped; an update of this manager's ends the grant (audited); a revoked topic stays revoked when the install
// is checked again; and an install whose note could not be saved is not granted at the next start.
func TestImpliedEventGrantsArePerInstall(t *testing.T) {
	retry := eventGrantsRetry
	eventGrantsRetry = 10 * time.Millisecond
	t.Cleanup(func() { eventGrantsRetry = retry })
	h, store := extensionTestHub(t)
	ps := h.extensions
	ctx := context.Background()
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	told := func(topic, id string) bool { return slices.Contains(ps.eventSubscribers(topic), id) }
	installEventPackage(t, h, "example-ui", map[string]any{}, all)
	if told("agent.finished", "example-ui") {
		t.Fatal("installed by this manager without a scope, and told")
	}

	// As before the change: nothing considered. A start whose Load failed grants nothing and marks nothing.
	editEventGrants(t, store, func(s *eventGrantSettings) { *s = eventGrantSettings{} })
	restartEventGrantsListed(ps, false)
	if told("agent.finished", "example-ui") || len(eventAudits(store, "example-ui")) != 0 || len(storedEventGrants(t, store).Considered) != 0 {
		t.Fatalf("a start that did not list every row granted or marked: %+v", storedEventGrants(t, store))
	}
	restartEventGrants(ps)
	if !told("agent.finished", "example-ui") || len(eventAudits(store, "example-ui")) != 1 {
		t.Fatal("the next start that listed it did not grant it")
	}

	// Installed by an older manager after a rollback (this code never noted it): granted at the next start, once.
	installEventPackage(t, h, "example-late", map[string]any{}, all)
	editEventGrants(t, store, func(s *eventGrantSettings) { delete(s.Considered, "example-late") })
	restartEventGrants(ps)
	restartEventGrants(ps)
	if !told("inbox.changed", "example-late") || len(eventAudits(store, "example-late")) != 1 {
		t.Fatalf("an install by an older manager is granted once: %v", eventAudits(store, "example-late"))
	}
	// Revoked, then written again by an older manager (same install): checked again, the revoked topic stays revoked.
	if err := ps.revokeImpliedEvents(ctx, ps.reg.Snapshot("example-late"), "inbox.changed", "owner"); err != nil {
		t.Fatal(err)
	}
	editEventGrants(t, store, func(s *eventGrantSettings) { delete(s.Considered, "example-late") })
	restartEventGrants(ps)
	if told("inbox.changed", "example-late") || !told("agent.finished", "example-late") {
		t.Fatal("a check of the same install gave back a revoked topic")
	}

	// A grant made for an earlier install of the id holds nothing for this one; one of a key not installed is dropped.
	editEventGrants(t, store, func(s *eventGrantSettings) {
		g := s.Grants["example-ui"]
		g.Rev.InstalledAt -= 3600
		s.Grants["example-ui"] = g
		s.Grants["example-gone"] = impliedGrant{Rev: installRevision{InstalledAt: 1, Version: "1.0.0"}, Topics: []impliedEvent{{Topic: "inbox.changed"}}}
		s.Considered["example-gone"] = installRevision{InstalledAt: 1, Version: "1.0.0"}
	})
	restartEventGrants(ps)
	if told("agent.finished", "example-ui") {
		t.Fatal("a grant of an earlier install of the id is inherited")
	}
	if saved := storedEventGrants(t, store); saved.Grants["example-gone"].Topics != nil || saved.Considered["example-gone"] != (installRevision{}) {
		t.Fatalf("the grant of an extension installed no more stays: %+v", saved)
	}

	// An update of this manager's that still declares no scope ends the grant, audited; the update is never checked.
	p := ps.reg.Snapshot("example-late")
	old := *p
	old.Record.Version = "0.9.0"
	ps.eventGrants.mu.Lock()
	g := ps.eventGrants.settings.Grants["example-late"]
	g.Rev.Version = "0.9.0"
	ps.eventGrants.settings.Grants["example-late"] = g
	ps.eventGrants.settings.Considered["example-late"] = g.Rev
	ps.eventGrants.mu.Unlock()
	ps.eventGrantsChanged(ctx, extension.Change{ID: "example-late", Kind: "upgraded", Old: &old})
	if told("agent.finished", "example-late") {
		t.Fatal("an update without the scope is still told")
	}
	if got := eventAudits(store, "example-late"); got[len(got)-1] != "event_scope_implied_ended agent.needs_you,agent.finished" {
		t.Fatalf("the end of the grant with the update is audited: %v", got)
	}
	restartEventGrants(ps)
	if told("agent.finished", "example-late") {
		t.Fatal("the update was checked at the next start and granted")
	}

	// An install whose note could not be written is kept by the retry, and not granted at the next start.
	store.mu.Lock()
	store.failSetting = extensionEventGrantsKey
	store.mu.Unlock()
	installEventPackage(t, h, "example-y", map[string]any{}, all)
	if _, ok := storedEventGrants(t, store).Considered["example-y"]; ok {
		t.Fatal("written while the database refused")
	}
	store.mu.Lock()
	store.failSetting = ""
	store.mu.Unlock()
	waitLong(t, "the note kept by the retry", func() bool { _, ok := storedEventGrants(t, store).Considered["example-y"]; return ok })
	restartEventGrants(ps)
	if told("inbox.changed", "example-y") || len(eventAudits(store, "example-y")) != 0 {
		t.Fatal("an install of this manager's was granted after its note failed to save")
	}
}
