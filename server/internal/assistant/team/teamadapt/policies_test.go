package teamadapt_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/team/teamadapt"
)

func TestMainPolicy(t *testing.T) {
	var registry teamadapt.Registry
	for _, test := range []struct {
		route, reuse, intent, state string
		leader, allowNew, readonly  bool
		kind, reason                string
	}{
		{"main", "route:r", "write", "idle", false, false, true, "reuse", "idle"},
		{"other", "route:r", "chat", "starting", false, false, false, "queue", "starting"},
		{"main", "route:r", "chat", "busy", false, false, false, "queue", "busy"},
		{"main", "route:r", "chat", "closed", false, true, false, "reject", "closed"},
		{"main", "route:r", "chat", "broken", false, true, false, "reject", "broken"},
		{"main", "route:missing", "chat", "idle", false, false, false, "reject", "missing"},
		{"main", "new", "write", "idle", false, false, true, "reuse", "idle"},
		{"main", "auto", "chat", "busy", false, false, false, "queue", "busy"},
		{"main", "auto", "chat", "starting", false, false, false, "queue", "starting"},
		{"main", "auto", "chat", "closed", true, true, false, "reject", "main route missing"},
		{"main", "auto", "chat", "", false, true, false, "reject", "main route missing"},
		{"main", "auto", "chat", "future", false, true, false, "reject", "main route missing"},
		{"project:p", "new", "chat", "idle", false, false, false, "reuse", "idle"},
		{"project:p", "auto", "write", "starting", true, false, true, "queue", "starting"},
		{"project:p", "auto", "ops", "busy", false, false, false, "queue", "busy"},
		{"project:p", "auto", "chat", "broken", true, false, false, "new", "existing project leader"},
		{"project:p", "new", "write", "", false, true, false, "reject", "create the project"},
		{"other", "auto", "chat", "idle", false, false, false, "reject", "disabled"},
		{"other", "new", "chat", "idle", false, true, false, "new", "requested"},
		{"other", "auto", "write", "idle", false, true, true, "new", "no compatible"},
		{"other", "auto", "write", "idle", false, true, false, "reuse", "idle"},
		{"other", "auto", "readonly", "busy", false, true, true, "queue", "busy"},
		{"other", "auto", "chat", "starting", false, true, false, "queue", "starting"},
		{"other", "auto", "chat", "closed", true, true, false, "new", "no compatible"},
		{"other", "auto", "ops", "", true, true, true, "new", "no compatible"},
		{"invalid!", "auto", "chat", "", false, true, false, "reject", "invalid"},
	} {
		input := teamadapt.Record{Route: test.route, Reuse: test.reuse, Intent: test.intent, HasLeader: test.leader, AllowNew: test.allowNew}
		input.Candidates = []teamadapt.Record{{RouteKey: "elsewhere", RouteID: "another", State: "idle"}}
		if test.state != "" {
			key := test.route
			if test.reuse == "route:r" {
				key = "different"
			}
			input.Candidates = append(input.Candidates, teamadapt.Record{RouteKey: key, RouteID: "r", State: test.state, Readonly: test.readonly})
		}
		result := registry.Decide("default-main", input)
		wantID := ""
		if test.kind == "queue" || test.kind == "reuse" {
			wantID = "r"
		}
		if result.Fallback || result.Kind != test.kind || result.RouteID != wantID || !strings.Contains(result.Reason, test.reason) {
			t.Errorf("%+v: got %q %q %q", test, result.Kind, result.RouteID, result.Reason)
		}
	}
	input := teamadapt.Record{Route: "build", Intent: "write", AllowNew: true, Candidates: []teamadapt.Record{
		{RouteID: "one", RouteKey: "build", State: "closed"},
		{RouteID: "two", RouteKey: "build", State: "idle", Readonly: true},
		{RouteID: "three", RouteKey: "build", State: "busy"},
		{RouteID: "four", RouteKey: "build", State: "idle"},
	}}
	if result := registry.Decide("", input); result.Kind != "queue" || result.RouteID != "three" || result.Fallback {
		t.Errorf("expected first compatible route, got %+v", result)
	}
}

func TestHarnessPolicies(t *testing.T) {
	var registry teamadapt.Registry
	for _, test := range []struct {
		intent                       string
		project, directory, isolated bool
		purpose, workspace, approval string
		readonly                     bool
	}{
		{"readonly", true, true, false, "assistant.main", "existing", "auto", true},
		{"readonly", true, false, true, "assistant.main", "scratch", "auto", true},
		{"chat", true, true, true, "assistant.main", "existing", "auto", true},
		{"chat", false, false, false, "assistant.main", "scratch", "auto", true},
		{"write", true, true, true, "project", "new", "auto", false},
		{"write", true, false, false, "project", "new", "auto", false},
		{"write", false, false, false, "project", "scratch", "confirm", false},
		{"ops", true, true, false, "deploy", "existing", "confirm", false},
		{"ops", true, false, true, "deploy", "none", "confirm", false},
	} {
		input := teamadapt.Record{Intent: test.intent, HasProject: test.project, HasDirectory: test.directory, CanIsolate: test.isolated}
		for _, name := range []string{"", "off", "unknown"} {
			result := registry.Resolve(name, input)
			if result.Allowed || result.Reason != "new execution layers are disabled" || result.Fallback != (name == "unknown") {
				t.Errorf("%q: %+v", name, result)
			}
		}
		result := registry.Resolve("default", input)
		if !result.Allowed || result.Fallback || result.Purpose != test.purpose || result.Workspace != test.workspace ||
			result.Approval != test.approval || result.Readonly != test.readonly {
			t.Errorf("%+v: %+v", test, result)
		}
	}
	if result := registry.Resolve("default", teamadapt.Record{Intent: "unknown"}); result.Allowed {
		t.Fatal("unknown intent was allowed")
	}
}

func TestDefaultDigest(t *testing.T) {
	var registry teamadapt.Registry
	if got := registry.Build("", teamadapt.Record{Status: "needs_you_later"}); got.Status != "unknown" {
		t.Fatalf("unexpected status mapping: %q", got.Status)
	}
	for _, status := range []string{"done", "needs_you", "working", "failed"} {
		input := teamadapt.Record{RouteKey: "main", Status: status, Text: "answer", Links: []string{"first", "first", "second"}}
		result := registry.Build("default", input)
		if result.Truncated || result.Fallback || result.RouteKey != "main" || result.Status != status ||
			result.Text != "answer" || !slices.Equal(result.Links, []string{"first", "second"}) {
			t.Fatalf("digest = %+v", result)
		}
		want := "[digest route=main status=" + status + "]\nanswer\nLink: first\nLink: second"
		if got := teamadapt.RenderDigest(result); got.Text != want || got.Truncated {
			t.Errorf("rendered = %q", got.Text)
		}
	}
	input := teamadapt.Record{RouteKey: "main", Status: "done", Text: strings.Repeat("🚲", 1500)}
	if result := registry.Build("", input); result.Truncated || result.Text != input.Text {
		t.Fatal("exact boundary was clipped")
	}
	input.Text = strings.Repeat("🌏", 900) + strings.Repeat("x", 101) + strings.Repeat("🚲", 500)
	result := registry.Build("", input)
	if !result.Truncated || result.Text != strings.Repeat("🌏", 900)+"\n…\n"+strings.Repeat("🚲", 500) {
		t.Fatal("wrong head or tail")
	}
	input.Text = strings.Repeat("a", 1500)
	long := strings.Repeat("🌏", 300)
	input.Links = []string{long + "a", long + "b", "a", "a", "b", "c", "d", "e"}
	if got := registry.Build("", input); !got.Truncated || !slices.Equal(got.Links, []string{long, "a", "b", "c", "d"}) {
		t.Fatalf("links = %q", got.Links)
	}
}

func TestDigestSizeUnderWorstCaseEscaping(t *testing.T) {
	var registry teamadapt.Registry
	for _, char := range []string{"a", "🌻", "<", "\x00", "\u2028"} {
		input := teamadapt.Record{RouteKey: "project:" + strings.Repeat("a", 128), Status: "needs_you", Text: strings.Repeat(char, 1500)}
		for index := range 5 {
			input.Links = append(input.Links, fmt.Sprint(index)+strings.Repeat(char, 299))
		}
		result := registry.Build("", input)
		encoded, err := json.Marshal(result)
		if err != nil || len(encoded) >= 8<<10 || !utf8.ValidString(result.Text) || utf8.RuneCountInString(result.Text) > 1500 {
			t.Errorf("digest of %q: %d bytes, %v", char, len(encoded), err)
		}
		for _, link := range result.Links {
			if !utf8.ValidString(link) || utf8.RuneCountInString(link) > 300 {
				t.Fatalf("invalid link %q", link)
			}
		}
		rendered := teamadapt.RenderDigest(result)
		if !utf8.ValidString(rendered.Text) || utf8.RuneCountInString(rendered.Text) > 2000 || !rendered.Truncated {
			t.Errorf("prompt size for %q = %d", char, utf8.RuneCountInString(rendered.Text))
		}
	}
}

type custom struct{}

func (custom) Decide(input teamadapt.Record) teamadapt.Record {
	return teamadapt.Record{Kind: "reuse", RouteID: input.Project, Reason: input.TodoID}
}

func (custom) Resolve(input teamadapt.Record) (teamadapt.Record, bool) {
	return teamadapt.Record{Purpose: "custom"}, input.CanIsolate
}

func (custom) Build(input teamadapt.Record) teamadapt.Record {
	return teamadapt.Record{Text: "custom " + input.Text}
}

func TestPolicyRegistrationAndFallback(t *testing.T) {
	var registry, separate teamadapt.Registry
	for _, err := range []error{
		registry.RegisterReuse("custom", custom{}),
		registry.RegisterHarness("custom", custom{}),
		registry.RegisterDigest("custom", custom{}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{
		registry.RegisterReuse("custom", custom{}), registry.RegisterHarness("off", custom{}),
		registry.RegisterDigest("default", custom{}), registry.RegisterReuse("default-main", custom{}),
		registry.RegisterHarness("", custom{}), registry.RegisterDigest("empty", nil),
	} {
		if err == nil {
			t.Fatal("accepted an invalid registration")
		}
	}
	input := teamadapt.Record{Project: "p", TodoID: "t", CanIsolate: true, Text: "ok", Route: "main"}
	if result := registry.Decide("custom", input); result.RouteID != "p" || result.Reason != "t" || result.Fallback {
		t.Errorf("custom reuse = %+v", result)
	}
	if result := registry.Resolve("custom", input); result.Purpose != "custom" || !result.Allowed || result.Fallback {
		t.Errorf("custom harness = %+v", result)
	}
	if result := registry.Build("custom", input); result.Text != "custom ok" || result.Fallback {
		t.Errorf("custom digest = %+v", result)
	}
	for _, lookup := range []func(string, teamadapt.Record) teamadapt.Record{separate.Decide, separate.Resolve, separate.Build} {
		want := lookup("", input)
		want.Fallback = true
		if result := lookup("custom", input); !reflect.DeepEqual(result, want) {
			t.Errorf("fallback = %+v, want %+v", result, want)
		}
	}
}
