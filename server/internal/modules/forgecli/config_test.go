package forgecli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

const exampleConfig = `{
	"providers": [{
		"id": "sample",
		"title": "Sample Forge",
		"list_events": ["forge", "notifications", "--json"],
		"fetch_ci_log": ["forge", "ci-log", "--", "{thread}"],
		"post_comment": ["forge", "comment", "--", "{thread}", "{body}"],
		"timeout_seconds": 5,
		"max_concurrency": 2,
		"mapping": {
			"items": "$.items[*]", "id": ".id", "repo": ".repo.full_name",
			"author": ".author.login", "updated_at": ".updated_at",
			"url": ".url", "kind": ".kind", "thread": ".thread"
		},
		"auth_expired_patterns": ["login expired", "regex:HTTP 40[13]"],
		"self_logins": ["owner"], "bot_logins": ["ci-service"],
		"mode": "notify",
		"session_subscriptions": [{"thread": "team/project#1", "machine_id": "machine", "session_id": "session"}]
	}]
}`

func exampleProvider(t *testing.T) provider {
	t.Helper()
	cfg, err := parseConfig([]byte(exampleConfig))
	if err != nil {
		t.Fatal(err)
	}
	return cfg[0]
}

func TestConfigValidatesEveryInvalidField(t *testing.T) {
	raw := `{"providers":[
		{"id":"Bad id","title":null,"list_events":["sh", "-c", "{thread}"],
		 "fetch_ci_log": [], "post_comment":["forge","comment","value","{body}","{thread}"],
		 "timeout_seconds":0,"max_concurrency":"many","mode":"other",
		 "mapping":{"items":"$.items[0]","id":".id","repo":".repo..name","author":".actor",
		   "updated_at":".timestamp","url":".url","kind":".kind","thread":".thread","unknown":true},
		 "auth_expired_patterns":["regex:(","regex:.*","",123],"Title":"mixed case",
		 "self_logins":["","good",false],"bot_logins":null,
		 "session_subscriptions":[{"thread":"-flag","machine_id":"","extra":1}],"id":"duplicate"},
		null
	],"unexpected":true}`
	_, err := parseConfig([]byte(raw))
	if err == nil {
		t.Fatal("invalid config was accepted")
	}
	for _, path := range []string{
		".id", ".title", ".list_events[0]", ".list_events[2]", ".fetch_ci_log", ".post_comment[3]",
		".timeout_seconds", ".max_concurrency", ".mode", ".mapping.items", ".mapping.repo", ".mapping.unknown",
		".auth_expired_patterns[0]", ".auth_expired_patterns[1]", ".auth_expired_patterns[2]", ".auth_expired_patterns[3]",
		".Title", ".self_logins[0]", ".self_logins[2]", ".bot_logins",
		".session_subscriptions[0].thread", ".session_subscriptions[0].machine_id",
		".session_subscriptions[0].session_id", ".session_subscriptions[0].extra",
	} {
		if !strings.Contains(err.Error(), "$.providers[0]"+path+":") {
			t.Errorf("missing validation for %s in %v", path, err)
		}
	}
	for _, fragment := range []string{"$.unexpected:", "$.providers[1]:", "duplicate field"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("missing %q in %v", fragment, err)
		}
	}
	if _, err := parseConfig([]byte(exampleConfig + " null")); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}

func TestConfigRequiresProtectedArgumentPlaceholders(t *testing.T) {
	for _, tt := range []struct {
		name, operation, args, invalidPath string
	}{
		{"comment bound as flag value", "post_comment", `["forge","comment","-t","{thread}","--body={body}"]`, ""},
		{"comment positional after separator", "post_comment", `["forge","comment","--","{thread}","{body}"]`, ""},
		{"CI log flag", "fetch_ci_log", `["forge","ci-log","--thread","{thread}"]`, ""},
		{"CI log positional after separator", "fetch_ci_log", `["forge","ci-log","--","{thread}"]`, ""},
		{"comment body without flag", "post_comment", `["forge","comment","--thread","{thread}","{body}"]`, "post_comment[4]"},
		{"comment body after assigned flag", "post_comment", `["forge","comment","--thread","{thread}","--format=plain","{body}"]`, "post_comment[5]"},
		{"CI log thread before separator", "fetch_ci_log", `["forge","ci-log","{thread}","--"]`, "fetch_ci_log[2]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var root struct {
				Providers []map[string]json.RawMessage `json:"providers"`
			}
			if err := json.Unmarshal([]byte(exampleConfig), &root); err != nil {
				t.Fatal(err)
			}
			root.Providers[0][tt.operation] = json.RawMessage(tt.args)
			raw, err := json.Marshal(root)
			if err != nil {
				t.Fatal(err)
			}
			_, err = parseConfig(raw)
			if tt.invalidPath == "" {
				if err != nil {
					t.Fatalf("valid arguments rejected: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "$.providers[0]."+tt.invalidPath+":") {
				t.Fatalf("wanted an error at %s, got %v", tt.invalidPath, err)
			}
		})
	}
}

func TestDuplicateProviderIDs(t *testing.T) {
	var root struct{ Providers []json.RawMessage }
	if err := json.Unmarshal([]byte(exampleConfig), &root); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string][]json.RawMessage{"providers": {root.Providers[0], root.Providers[0]}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseConfig(raw); err == nil || !strings.Contains(err.Error(), "$.providers[1].id: duplicate provider id") {
		t.Fatalf("duplicate provider error = %v", err)
	}
}

func TestPathsAndEventDecoding(t *testing.T) {
	for _, tt := range []struct {
		path string
		list bool
		want []string
		ok   bool
	}{
		{"$[*]", true, nil, true},
		{"$.results.items[*]", true, []string{"results", "items"}, true},
		{".repo.full_name", false, []string{"repo", "full_name"}, true},
		{"$.items[1]", true, nil, false},
		{"$.items[*].id", true, nil, false},
		{".a..b", false, nil, false},
		{".items[*]", false, nil, false},
		{"$.author", false, nil, false},
	} {
		got, ok := parsePath(tt.path, tt.list)
		if ok != tt.ok || !slices.Equal(got, tt.want) {
			t.Errorf("parsePath(%q, %v) = %v, %v", tt.path, tt.list, got, ok)
		}
	}
	p := exampleProvider(t)
	raw := []byte(`{"items":[{"id":9007199254740993,"repo":{"full_name":"team/project"},"author":{"login":"reviewer"},
		"updated_at":"2026-10-15T12:00:00.100-04:00","url":"https://example.com/team/project/pull/1","kind":"review","thread":"team/project#1"}]}`)
	events, err := readEvents(raw, p.mapping)
	if err != nil || len(events) != 1 {
		t.Fatalf("readEvents = %v, %v", events, err)
	}
	e := events[0]
	if e.ID != "9007199254740993" || e.Repo != "team/project" || e.Author != "reviewer" ||
		e.UpdatedAt.Format(time.RFC3339Nano) != "2026-10-15T16:00:00.1Z" || e.Thread != "team/project#1" {
		t.Fatalf("event = %+v", e)
	}
	if _, err := readEvents([]byte(`{"items":{"id":1}}`), p.mapping); err == nil {
		t.Fatal("accepted a non-array")
	}
	if _, err := readEvents([]byte(`{"items":[{}]}`), p.mapping); err == nil || !strings.Contains(err.Error(), "event [0]: mapping.id") {
		t.Fatalf("missing mapped field error = %v", err)
	}
}

func TestModeRouting(t *testing.T) {
	for _, tt := range []struct {
		name       string
		mode       mode
		subscribed bool
		want       delivery
	}{
		{"notify", modeNotify, false, deliverNotice},
		{"notify ignores bound session", modeNotify, true, deliverNotice},
		{"advise", modeAdvise, false, deliverAdvice},
		{"advise ignores bound session", modeAdvise, true, deliverAdvice},
		{"agent with subscription", modeAgent, true, deliverSession},
		{"agent falls back to advise", modeAgent, false, deliverAdvice},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := route(tt.mode, tt.subscribed); got != tt.want {
				t.Fatalf("route = %v, want %v", got, tt.want)
			}
		})
	}
}
