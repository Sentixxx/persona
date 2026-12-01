package assistantwire

import (
	"encoding/json"
	"testing"
)

// TodoCounts.sections was a map, which encoding/json writes in the order of its keys. The struct it became writes the
// same bytes (MarshalJSON), so a manager's counts, and the hub's merge of them, read byte for byte as before.
func TestTodoCountsSectionsBytesUnchanged(t *testing.T) {
	c := TodoCounts{Open: 7, NeedsYou: 2, InProgress: 3}
	for i, s := range TodoListSections {
		if !c.Sections.Add(s, i+1) {
			t.Fatalf("Add(%s) refused", s)
		}
	}
	old := map[string]int{}
	for i, s := range TodoListSections {
		old[string(s)] = i + 1
	}
	want, err := json.Marshal(struct {
		Open       int            `json:"open"`
		NeedsYou   int            `json:"needs_you"`
		InProgress int            `json:"in_progress"`
		Sections   map[string]int `json:"sections"`
	}{7, 2, 3, old})
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("bytes changed\n want %s\n got  %s", want, got)
	}
	const pinned = `{"open":7,"needs_you":2,"in_progress":3,"sections":{"can_wait":2,"done":8,"just_finished":6,` +
		`"needs_you":1,"someday":7,"todo":5,"waiting":4,"working":3}}`
	if string(got) != pinned {
		t.Fatalf("got %s, want %s", got, pinned)
	}
	var back TodoCounts
	if err := json.Unmarshal(got, &back); err != nil || back != c {
		t.Fatalf("read back %+v, %v; want %+v", back, err, c)
	}
	for i, s := range TodoListSections {
		if back.Sections.Of(s) != i+1 {
			t.Errorf("Of(%s) = %d", s, back.Sections.Of(s))
		}
	}
}

// A section this side does not know is not counted and Add says so; Of reads 0 for it.
func TestTodoCountsSectionsUnknown(t *testing.T) {
	var s TodoCountsSections
	if s.Add(TodoListSection("later_section"), 1) || s != (TodoCountsSections{}) || s.Of("later_section") != 0 {
		t.Fatalf("unknown section counted: %+v", s)
	}
}

func TestTodoLineHasKey(t *testing.T) {
	var none *TodoLine
	if none.HasKey(TodoLineKeyAccepted) || !(&TodoLine{Key: "accepted"}).HasKey(TodoLineKeyAccepted) {
		t.Fatal("HasKey")
	}
}
