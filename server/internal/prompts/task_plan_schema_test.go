package prompts

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTaskPlanWorkspaceSchema(t *testing.T) {
	type variant struct {
		Type                 string   `json:"type"`
		Required             []string `json:"required"`
		Enum                 []string `json:"enum"`
		AdditionalProperties *bool    `json:"additionalProperties"`
		Properties           map[string]struct {
			Type  string `json:"type"`
			Const bool   `json:"const"`
		} `json:"properties"`
	}
	var schema struct {
		Properties struct {
			Tasks struct {
				Items struct {
					Properties struct {
						Workspace struct {
							OneOf []variant `json:"oneOf"`
						} `json:"workspace"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"tasks"`
		} `json:"properties"`
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if err := json.Unmarshal(Tool("task_plan", lang).InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		var modes, objects []string
		for _, choice := range schema.Properties.Tasks.Items.Properties.Workspace.OneOf {
			if choice.Type == "string" {
				modes = append(modes, choice.Enum...)
				continue
			}
			if choice.Type != "object" || len(choice.Required) != 1 || choice.AdditionalProperties == nil || *choice.AdditionalProperties {
				t.Fatalf("%s invalid workspace object: %+v", lang, choice)
			}
			key := choice.Required[0]
			objects = append(objects, key)
			field := choice.Properties[key]
			if (key == "none" || key == "scratch") && (field.Type != "boolean" || !field.Const || len(choice.Properties) != 1) {
				t.Errorf("%s workspace %q must require true: %+v", lang, key, choice)
			}
		}
		slices.Sort(modes)
		slices.Sort(objects)
		if !slices.Equal(modes, []string{"new", "none", "scratch"}) ||
			!slices.Equal(objects, []string{"backend", "container", "existing", "new", "none", "scratch"}) {
			t.Errorf("%s workspace modes %v, objects %v", lang, modes, objects)
		}
	}
}
