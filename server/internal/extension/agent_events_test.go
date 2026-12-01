package extension

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// agent.changed (docs/extensions/extensions.md "Agent changes") is told to the extensions that subscribed AND hold
// agents.read: the grant counts, not what the manifest declares. agents.control alone, another scope or none hears
// nothing; the legacy full grant covers agents.read, as it does on the routes.
func TestAgentChangedSubscribersNeedAgentsRead(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for _, tc := range []struct {
		id        string
		grant     Permissions
		subscribe string
	}{
		{"read", Permissions{Hub: []string{ScopeAgentsRead}}, `"agent.changed"`},
		{"read-and-control", Permissions{Hub: []string{ScopeAgentsRead, ScopeAgentsControl}}, `"agent.changed","agent.finished"`},
		{"control", Permissions{Hub: []string{ScopeAgentsControl}}, `"agent.changed"`},
		{"declared-not-granted", Permissions{}, `"agent.changed"`},
		{"kb-only", Permissions{Hub: []string{ScopeKBRead}}, `"agent.changed"`},
		{"legacy", Permissions{HubAPI: true}, `"agent.changed"`},
		{"not-subscribed", Permissions{Hub: []string{ScopeAgentsRead}}, `"agent.finished","agent.needs_you"`},
	} {
		m := &Manifest{ID: tc.id, Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeAgentsRead}},
			Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"example","subscribe":[` + tc.subscribe + `]}]`)}}
		if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[tc.id].Record.Granted = tc.grant
		r.mu.Unlock()
	}
	if !slices.Equal(EventScopes["agent.changed"], []string{ScopeAgentsRead}) || !InEveryScope(ScopeAgentsRead) {
		t.Fatalf("agent.changed needs %q", EventScopes["agent.changed"])
	}
	want := []string{"legacy", "read", "read-and-control"}
	if got := r.EventSubscribers("agent.changed", EventScopes["agent.changed"]); !reflect.DeepEqual(got, want) {
		t.Fatalf("agent.changed: told %v, want %v", got, want)
	}
}

// Subscribing to agent.changed is asked about at install, and again when an upgrade adds it, in every language.
func TestAgentChangedIsDeclaredAndRequiresConsent(t *testing.T) {
	old := with(t, func(m map[string]any) {
		m["activation_events"] = []any{"on_startup"}
		m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "agents", "subscribe": []any{"agent.finished"}}}}
	})
	next := with(t, func(m map[string]any) {
		m["activation_events"] = []any{"on_startup"}
		m["permissions"] = map[string]any{"hub": []any{"agents.read"}}
		m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "agents", "subscribe": []any{"agent.finished", "agent.changed"}}}}
	})
	before, err := Parse(old)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text := permissionText(l, "event_agent_changed")
		if text == "" || strings.Contains(text, "extension-permissions.") {
			t.Fatalf("%s: agent.changed has no install text: %q", l, text)
		}
		b, _ := json.Marshal(AddedIn(l, before, after))
		if !strings.Contains(string(b), text) {
			t.Fatalf("%s: the new subscription needs consent: %s", l, b)
		}
	}
}

// agent.needs_you and agent.finished (#19435) are told to the extensions that subscribed AND hold agents.attention or
// agents.read; inbox.changed to those that hold inbox.read. The grant counts, not the declaration; the legacy full grant
// covers each as before. agents.attention tells nothing of agent.changed, and opens no route.
func TestAttentionAndInboxEventsNeedTheirScopes(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	all := `"agent.needs_you","agent.finished","agent.changed","inbox.changed"`
	for _, tc := range []struct {
		id    string
		grant Permissions
	}{
		{"attention", Permissions{Hub: []string{ScopeAgentsAttention}}},
		{"agents-read", Permissions{Hub: []string{ScopeAgentsRead}}},
		{"both", Permissions{Hub: []string{ScopeAgentsAttention, ScopeAgentsRead}}},
		{"control", Permissions{Hub: []string{ScopeAgentsControl}}},
		{"inbox-read", Permissions{Hub: []string{ScopeInboxRead}}},
		{"inbox-write", Permissions{Hub: []string{ScopeInboxWrite}}},
		{"none", Permissions{}},
		{"legacy", Permissions{HubAPI: true}},
		{"legacy-with-scopes", Permissions{HubAPI: true, Hub: []string{ScopeKBRead}}},
	} {
		m := &Manifest{ID: tc.id, Version: "1.0.0",
			Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"example","subscribe":[` + all + `]}]`)}}
		if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[tc.id].Record.Granted = tc.grant
		r.mu.Unlock()
	}
	for topic, want := range map[string][]string{
		"agent.needs_you": {"agents-read", "attention", "both", "legacy"},
		"agent.finished":  {"agents-read", "attention", "both", "legacy"},
		"agent.changed":   {"agents-read", "both", "legacy"},
		"inbox.changed":   {"inbox-read", "legacy"},
	} {
		if got := r.EventSubscribers(topic, EventScopes[topic]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: told %v, want %v", topic, got, want)
		}
	}
	if !slices.Contains(HubScopes, ScopeAgentsAttention) || !InEveryScope(ScopeAgentsAttention) {
		t.Fatal("agents.attention is a scope the install screen lists, in every scope")
	}
	for route, scope := range extwire.RouteScopes {
		if scope == ScopeAgentsAttention {
			t.Errorf("agents.attention is event-only, yet opens %s", route)
		}
	}
	if !slices.Equal(EventsScopedLater, []string{"agent.needs_you", "agent.finished", "inbox.changed"}) {
		t.Fatalf("the topics given an implied grant: %v", EventsScopedLater)
	}
}

// agents.attention is said on the install screen in every language, and asked about when an upgrade adds it.
func TestAgentsAttentionIsExplainedAndRequiresConsent(t *testing.T) {
	old := with(t, func(m map[string]any) {
		m["activation_events"] = []any{"on_startup"}
		m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "agents", "subscribe": []any{"agent.finished"}}}}
	})
	next := with(t, func(m map[string]any) {
		m["activation_events"] = []any{"on_startup"}
		m["permissions"] = map[string]any{"hub": []any{"agents.attention"}}
		m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "agents", "subscribe": []any{"agent.finished"}}}}
	})
	before, err := Parse(old)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	if before.Permissions.Covers(after.Permissions) {
		t.Fatal("an upgrade adding agents.attention needs consent")
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		title, ok := ScopeTitleIn(l, ScopeAgentsAttention)
		if !ok || title == "" || strings.Contains(title, "extension-permissions.") {
			t.Fatalf("%s: agents.attention has no install text: %q", l, title)
		}
		b, _ := json.Marshal(AddedIn(l, before, after))
		if !strings.Contains(string(b), title) {
			t.Fatalf("%s: the new scope needs consent: %s", l, b)
		}
		line := ImpliedEventsLine(l, []string{"agent.finished", "inbox.changed"})
		if line.Key != "implied_events" || strings.Contains(line.Title+line.Detail, "extension-permissions.") ||
			!strings.Contains(line.Detail, permissionText(l, "event_agent_finished")) || !strings.Contains(line.Detail, permissionText(l, "event_inbox_changed")) {
			t.Fatalf("%s: the implied grant's line: %+v", l, line)
		}
	}
}

// A subscription without a scope that would let it be told parses (an older package still installs) and is warned
// about; with one of the scopes, or the legacy full grant, it is not.
func TestLintWarnsOfASubscriptionWithoutItsScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		permissions map[string]any
		subscribe   []any
		warn        []string
	}{
		{"none", nil, []any{"agent.finished", "inbox.changed"}, []string{"agent.finished", "inbox.changed"}},
		{"attention", map[string]any{"hub": []any{"agents.attention"}}, []any{"agent.needs_you", "agent.finished"}, nil},
		{"agents-read", map[string]any{"hub": []any{"agents.read"}}, []any{"agent.needs_you"}, nil},
		{"attention-not-changed", map[string]any{"hub": []any{"agents.attention"}}, []any{"agent.changed"}, []string{"agent.changed"}},
		{"inbox", map[string]any{"hub": []any{"inbox.read"}}, []any{"inbox.changed"}, nil},
		{"legacy", map[string]any{"hub_api": true}, []any{"agent.finished", "inbox.changed"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := Parse(with(t, func(m map[string]any) {
				m["activation_events"] = []any{"on_startup"}
				if tc.permissions != nil {
					m["permissions"] = tc.permissions
				}
				m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "events", "subscribe": tc.subscribe}}}
			}))
			if err != nil {
				t.Fatalf("a subscription without its scope must still parse: %v", err)
			}
			var got []string
			for _, w := range m.Lint() {
				if strings.HasPrefix(w, "contributes.events: ") {
					got = append(got, strings.Fields(strings.TrimPrefix(w, "contributes.events: "))[0])
				}
			}
			if !slices.Equal(got, tc.warn) {
				t.Fatalf("warned of %v, want %v: %v", got, tc.warn, m.Lint())
			}
		})
	}
}

// Narrowing from agents.read to agents.attention asks nothing new: agents.read covers it (#19435).
func TestAgentsReadCoversAttentionConsent(t *testing.T) {
	read := Permissions{Hub: []string{ScopeAgentsRead}}
	if !read.Covers(Permissions{Hub: []string{ScopeAgentsAttention}}) {
		t.Fatal("agents.read does not cover agents.attention")
	}
	if (Permissions{Hub: []string{ScopeAgentsAttention}}).Covers(read) {
		t.Fatal("agents.attention covers agents.read")
	}
}
