package taskworkspace

import (
	"encoding/json"
	"fmt"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"strings"
	"testing"
)

func TestSelectionShorthandAndExamples(t *testing.T) {
	for _, tc := range []struct {
		input string
		mode  string
	}{
		{`"none"`, workspaceNone},
		{`"scratch"`, workspaceScratch},
		{`{"none":true}`, workspaceNone},
		{`{"scratch":true}`, workspaceScratch},
		{`{"new":{"branch":"task/example"}}`, workspaceNew},
		{`{"existing":"/path/to/checkout","queue":false}`, workspaceExisting},
		{`{"backend":{"operation_id":"op-example"}}`, workspaceBackend},
		{`{"container":{"selected_repo_ids":["repo-example"]}}`, workspaceContainer},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var ws selection
			if err := json.Unmarshal([]byte(tc.input), &ws); err != nil || ws.Mode != tc.mode {
				t.Fatalf("workspace = %+v, err = %v; want %s", ws, err, tc.mode)
			}
			if tc.mode == workspaceNone || tc.mode == workspaceScratch {
				raw, err := json.Marshal(ws)
				if err != nil || string(raw) != `"`+tc.mode+`"` {
					t.Fatalf("canonical workspace = %s, err = %v", raw, err)
				}
			}
		})
	}
	for _, input := range []string{
		`{"none":false}`, `{"scratch":null}`, `{"none":"true"}`, `{"none":true,"scratch":true}`,
		`{"none":true,"existing":"/path/to/checkout"}`, `{"none":true,"queue":false}`,
		`{"none":false,"none":true}`, `{"scratch":true,"unknown":null}`, `"existing"`, `[]`,
		`{"new":"main"}`, `{"backend":{}}`, `{"container":{}}`,
	} {
		t.Run(input, func(t *testing.T) {
			var ws selection
			err := json.Unmarshal([]byte(input), &ws)
			if err == nil || !strings.Contains(err.Error(), `Examples: "none", "scratch", {"new":`) {
				t.Fatalf("want an invalid workspace error with examples, got %v", err)
			}
		})
	}
}

func TestSelectionQueueJSONValidation(t *testing.T) {
	var w selection
	if err := json.Unmarshal([]byte(`{"existing":"/code/app","queue":true}`), &w); err != nil {
		t.Fatalf("unmarshal valid queued existing: %v", err)
	}
	if w.Mode != workspaceExisting || w.Existing != "/code/app" || !w.Queue {
		t.Fatalf("got %+v", w)
	}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"existing":"/code/app"`) || !strings.Contains(string(raw), `"queue":true`) {
		t.Fatalf("marshal queued existing = %s", raw)
	}
	w.Queue = false
	raw, err = json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"existing":"/code/app"}` {
		t.Fatalf("non-queued existing must keep exact legacy JSON, got %s", raw)
	}
	for _, invalid := range []string{`{"queue":true}`, `{"new":{"branch":"a"},"queue":true}`, `{"backend":{"operation_id":"op_1"},"queue":true}`, `{"container":{"selected_repo_ids":["r1"]},"queue":true}`} {
		var bad selection
		if err := json.Unmarshal([]byte(invalid), &bad); err == nil {
			t.Fatalf("%s should be rejected", invalid)
		}
	}
}

func TestSelectionScratchJSONRoundTrip(t *testing.T) {
	var ws selection
	if err := json.Unmarshal([]byte(`"scratch"`), &ws); err != nil {
		t.Fatalf("unmarshal scratch: %v", err)
	}
	if ws.Mode != workspaceScratch {
		t.Fatalf("mode = %q, want %q", ws.Mode, workspaceScratch)
	}
	encoded, err := json.Marshal(ws)
	if err != nil || string(encoded) != `"scratch"` {
		t.Fatalf("marshal scratch = %s, %v", encoded, err)
	}
	// Existing modes continue to round-trip unchanged.
	for _, raw := range []string{`"new"`, `"none"`, `{"existing":"/code/app"}`, `{"existing":"/code/app","queue":true}`, `{"new":{"branch":"task/demo"}}`} {
		var cur selection
		if err := json.Unmarshal([]byte(raw), &cur); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		out, err := json.Marshal(cur)
		if err != nil || string(out) != raw {
			t.Fatalf("roundtrip %s -> %s, %v", raw, out, err)
		}
	}
	var bad selection
	if err := json.Unmarshal([]byte(`"unknown"`), &bad); err == nil {
		t.Fatal("accepted unknown string workspace mode")
	}
}

func TestSelectionContainerJSONValidation(t *testing.T) {
	validCases := []struct {
		name string
		raw  string
		mode string
	}{
		{"selected repos", `{"container":{"selected_repo_ids":["repo_web","repo_api"]}}`, workspaceContainer},
		{"existing operation", `{"container":{"operation_id":"op_existing","host":"herdr"}}`, workspaceContainer},
		{"repos plus operation", `{"container":{"selected_repo_ids":["repo_web"],"operation_id":"op_pin","host":"orca"}}`, workspaceContainer},
		{"legacy new", `"new"`, workspaceNew},
		{"legacy none", `"none"`, workspaceNone},
		{"legacy existing", `{"existing":"/code/app"}`, workspaceExisting},
		{"legacy new branch", `{"new":{"branch":"task/demo"}}`, workspaceNew},
		{"legacy backend", `{"backend":{"operation_id":"op_saved","host":"herdr"}}`, workspaceBackend},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			var w selection
			if err := json.Unmarshal([]byte(tc.raw), &w); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.raw, err)
			}
			if w.Mode != tc.mode {
				t.Fatalf("mode = %q, want %q", w.Mode, tc.mode)
			}
			encoded, err := json.Marshal(w)
			if err != nil {
				t.Fatalf("marshal %+v: %v", w, err)
			}
			var roundTrip selection
			if err := json.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("round-trip %s: %v", encoded, err)
			}
			if roundTrip.Mode != tc.mode {
				t.Fatalf("round-trip mode = %q, want %q", roundTrip.Mode, tc.mode)
			}
		})
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{"empty container", `{"container":{}}`},
		{"empty selected list", `{"container":{"selected_repo_ids":[]}}`},
		{"blank repo id", `{"container":{"selected_repo_ids":["repo_web","  "]}}`},
		{"duplicate repo id", `{"container":{"selected_repo_ids":["repo_web","repo_web"]}}`},
		{"invalid operation id", `{"container":{"operation_id":"bad/op"}}`},
		{"mixed with backend", `{"container":{"selected_repo_ids":["repo_web"]},"backend":{"operation_id":"op_1"}}`},
		{"mixed with existing", `{"container":{"selected_repo_ids":["repo_web"]},"existing":"/code/app"}`},
		{"mixed with new", `{"container":{"selected_repo_ids":["repo_web"]},"new":{"branch":"b"}}`},
		{"unknown field inside container", `{"container":{"selected_repo_ids":["repo_web"],"bogus":true}}`},
		{"too many repos", func() string {
			ids := make([]string, repository.MaxTaskRepositories+1)
			for i := range ids {
				ids[i] = fmt.Sprintf("repo_%d", i)
			}
			b, _ := json.Marshal(map[string]any{"container": map[string]any{"selected_repo_ids": ids}})
			return string(b)
		}()},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			var w selection
			if err := json.Unmarshal([]byte(tc.raw), &w); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.raw, w)
			}
		})
	}
}
