package prompts

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestMCPScheduleRoutineGoldens(t *testing.T) {
	const name = "schedule_routine"
	const hubGolden = "../hub/testdata/prompts/mcp_tools/assistant/schedule_routine.golden"
	var contract struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	raw, err := os.ReadFile(hubGolden)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	var schema bytes.Buffer
	if err := json.Compact(&schema, contract.InputSchema); err != nil {
		t.Fatal(err)
	}
	legacy := Tool(name)
	wireSchema, err := json.Marshal(legacy.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Name != contract.Name || legacy.Description != contract.Description || !bytes.Equal(wireSchema, schema.Bytes()) {
		t.Fatal("schedule_routine differs from its hub tool golden")
	}

	descriptions := make(map[string]string)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		got := Tool(name, lang)
		if !bytes.Equal(got.InputSchema, legacy.InputSchema) {
			t.Errorf("schedule_routine/%s changed the schema", lang)
		}
		descriptions[lang] = got.Description
	}
	const localizedGolden = "testdata/mcp_schedule_routine.json"
	got, err := json.MarshalIndent(descriptions, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(localizedGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(localizedGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("schedule_routine descriptions changed; regenerate with UPDATE_GOLDEN=1 and review the diff")
	}
}
