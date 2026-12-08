package prompts

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The full discovery test needs optional modules. Pin this core tool's schema
// and translations even in builds that cannot run that whole-list golden.
func TestTreeSpawnMatchesDiscoveryGoldens(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		t.Run(language, func(t *testing.T) {
			data, err := os.ReadFile("../assistant/testdata/prompts/mcp_language.agent." + language + ".golden")
			if err != nil {
				t.Fatal(err)
			}
			var tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"input_schema"`
			}
			if err := json.Unmarshal(data, &tools); err != nil {
				t.Fatal(err)
			}
			actual := Tool("tree_spawn", language)
			for _, expected := range tools {
				if expected.Name != "tree_spawn" {
					continue
				}
				var got, want map[string]any
				if err := json.Unmarshal(actual.InputSchema, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(expected.InputSchema, &want); err != nil {
					t.Fatal(err)
				}
				if actual.Description != expected.Description || !reflect.DeepEqual(got, want) {
					t.Fatal("tree_spawn differs from the discovery golden")
				}
				for _, required := range got["required"].([]any) {
					if required == "todo_id" {
						t.Fatal("tree_spawn must keep todo_id optional")
					}
				}
				return
			}
			t.Fatal("discovery golden has no tree_spawn")
		})
	}
}
