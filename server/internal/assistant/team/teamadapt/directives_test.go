package teamadapt_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/team/teamadapt"
)

func TestParseDirectives(t *testing.T) {
	empty, problems := teamadapt.ParseDirectives(`{"v":1,"directives":[]}`, false)
	if len(empty) != 0 || len(problems) != 0 {
		t.Fatalf("empty turn: %v, %v", empty, problems)
	}
	input := `{"v":1,"future":1,"directives":[
		{"id":"A-_0","op":"delegate","route":"main","brief":"  check  ","unknown":true},
		{"id":"p","op":"delegate","route":"project:X.:/_-1","reuse":"new","intent":"write","project":"X","todo_id":"todo","brief":"edit"},
		{"id":"q","op":"ask_user","question":"  What? ","options":[" one","two "]},
		{"id":"r","op":"ask_user","question":"Why?"}]}`
	want := []teamadapt.Record{
		{ID: "A-_0", Op: "delegate", Route: "main", Reuse: "auto", Intent: "chat", Brief: "check"},
		{ID: "p", Op: "delegate", Route: "project:X.:/_-1", Reuse: "new", Intent: "write", Project: "X", TodoID: "todo", Brief: "edit"},
		{ID: "q", Op: "ask_user", Question: "What?", Options: []string{"one", "two"}},
		{ID: "r", Op: "ask_user", Question: "Why?"},
	}
	got, problems := teamadapt.ParseDirectives(input, false)
	if len(problems) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %+v, problems %v", got, problems)
	}
	for _, route := range []string{"0", "a.-_/9", strings.Repeat("z", 64)} {
		raw := fmt.Sprintf(`{"v":1,"directives":[{"id":"a","op":"delegate","brief":"ok","route":%q}]}`, route)
		if _, problems := teamadapt.ParseDirectives(raw, true); len(problems) != 0 {
			t.Errorf("allowed slug %q: %v", route, problems)
		}
		if _, problems := teamadapt.ParseDirectives(raw, false); len(problems) != 1 || !strings.Contains(problems[0].Error(), "Phase 1 can only delegate to main or project:<id>") {
			t.Errorf("disabled slug %q: %v", route, problems)
		}
	}
}

func TestDirectiveStructureAndAllErrors(t *testing.T) {
	for _, input := range []string{"", "{", "null", "[]", `"text"`, `{"v":1}[]`, `{}`, `{"directives":[]}`,
		`{"v":"1","directives":[]}`, `{"v":1,"directives":{}}`, `{"v":1,"directives":null}`,
		`{"v":1,"directives":[null]}`, `{"v":1,"directives":[1]}`, `{"v":1,"directives":[[],[],[],[],[]]}`} {
		records, problems := teamadapt.ParseDirectives(input, false)
		if records != nil || len(problems) == 0 {
			t.Errorf("accepted %q", input)
		}
	}
	input := `{"v":2,"directives":[
		{"id":"d","op":"delegate","route":"other","brief":" ","reuse":null,"intent":3,"project":false,"todo_id":[]},
		{"id":"d","op":"ask_user","question":null,"options":["a"," a "," ",null,1,"b","c"]},
		{"id":"bad.id","op":"cancel"},{"op":"todo"},{"id":"f","op":"other"}]}`
	records, problems := teamadapt.ParseDirectives(input, false)
	want := []string{"v must", "at most 4", "directives[0] (id=d).brief", ".route", ".reuse", ".intent", ".project", ".todo_id",
		"directives[1] (id=d).id", ".question", ".options:", ".options[1]", ".options[2]", ".options[3]", ".options[4]",
		"directives[2].id", ".op: cancel is not supported yet", "directives[3].id", ".op: todo is not supported yet", "directives[4] (id=f).op: unknown"}
	if records != nil || len(problems) != len(want) {
		t.Fatalf("got %+v, %v", records, problems)
	}
	for index, part := range want {
		if !strings.Contains(problems[index].Error(), part) {
			t.Errorf("problem %d: got %v, want %s", index, problems[index], part)
		}
	}
}

func TestDirectiveFields(t *testing.T) {
	for _, test := range []struct {
		field string
		valid any
		bad   []any
	}{
		{"id", strings.Repeat("A", 32), []any{"", "a b", "!", "ø", strings.Repeat("A", 33), nil, 1}},
		{"op", "delegate", []any{"", "todo", "cancel", "other", nil, 1}},
		{"brief", strings.Repeat("🚲", 8000), []any{"", " \t", strings.Repeat("🚲", 8001), nil, false}},
		{"route", "project:" + strings.Repeat("A", 128), []any{"", "project:", "project:?", "project:" + strings.Repeat("A", 129), "Upper", "_x", "a:b", strings.Repeat("s", 65), nil, false}},
		{"reuse", "route:" + strings.Repeat("🚲", 64), []any{"", "route:", "route: ", "other", "route:" + strings.Repeat("🚲", 65), nil, false}},
		{"intent", "readonly", []any{"", "admin", nil, false}},
		{"intent", "ops", nil},
		{"project", strings.Repeat("🚲", 128), []any{strings.Repeat("🚲", 129), nil, false}},
		{"todo_id", strings.Repeat("🚲", 128), []any{strings.Repeat("🚲", 129), nil, false}},
		{"question", strings.Repeat("🚲", 2000), []any{"", " \n", strings.Repeat("🚲", 2001), nil, false}},
		{"options", []string{}, []any{nil, 5, "a", []string{"one", " one "}, []string{" "}, []string{strings.Repeat("🚲", 201)}}},
		{"options", []string{"a", "b", "c", "d", "e", strings.Repeat("🚲", 200)}, []any{[]string{"1", "2", "3", "4", "5", "6", "7"}}},
	} {
		t.Run(test.field, func(t *testing.T) {
			entry := map[string]any{"id": "a", "op": "delegate", "route": "main", "brief": "ok"}
			if test.field == "question" || test.field == "options" {
				entry["op"], entry["question"] = "ask_user", "Which?"
			}
			for index, value := range append([]any{test.valid}, test.bad...) {
				entry[test.field] = value
				raw, err := json.Marshal(entry)
				if err != nil {
					t.Fatal(err)
				}
				records, problems := teamadapt.ParseDirectives(`{"v":1,"directives":[`+string(raw)+`]}`, true)
				if index == 0 {
					if len(records) != 1 || len(problems) != 0 {
						t.Errorf("valid boundary: %v", problems)
					}
				} else if records != nil || len(problems) == 0 || !strings.Contains(errors.Join(problems...).Error(), "."+test.field) {
					t.Errorf("invalid case %d: %v", index, problems)
				}
			}
		})
	}
}

func TestDirectiveKey(t *testing.T) {
	for _, turn := range []int64{0, 42, 1<<63 - 1} {
		key, err := teamadapt.Key("chat:one", turn, "d_1")
		if err != nil || key.Key != fmt.Sprintf("teamdir:chat:one:%d:d_1", turn) {
			t.Fatalf("key = %+v, %v", key, err)
		}
		if back, err := teamadapt.ParseKey(key.Key); err != nil || !reflect.DeepEqual(back, key) {
			t.Fatalf("decoded %+v, %v", back, err)
		}
	}
	for _, raw := range []string{"", "key:c:2:x", "teamdir:c:x", "teamdir::1:x", "teamdir:c:x:a", "teamdir:c:01:x",
		"teamdir:c:1:!", "teamdir:c:1:", "teamdir:c:9223372036854775808:x"} {
		if _, err := teamadapt.ParseKey(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
