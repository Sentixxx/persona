package proto

import (
	"encoding/json"
	"testing"
)

func TestUserInputPositionJSONCompatibility(t *testing.T) {
	type oldPosition struct {
		ID  string `json:"id"`
		Seq int    `json:"seq"`
	}
	const oldJSON = `{"id":"input#0","seq":3}`
	var current UserInputPosition
	if err := json.Unmarshal([]byte(oldJSON), &current); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(current)
	if err != nil || string(encoded) != oldJSON {
		t.Fatalf("old position round trip: %s, %v", encoded, err)
	}
	const newJSON = `{"id":"input#0","seq":3,"preview":"Question","answer":"Answer","attachments":2}`
	original := UserInputPosition{ID: "input#0", Seq: 3, Preview: "Question", Answer: "Answer", Attachments: 2}
	encoded, err = json.Marshal(original)
	if err != nil || string(encoded) != newJSON {
		t.Fatalf("new position: %s, %v", encoded, err)
	}
	var old oldPosition
	if err := json.Unmarshal(encoded, &old); err != nil || old != (oldPosition{"input#0", 3}) {
		t.Fatalf("old client read: %+v, %v", old, err)
	}

	highlighted := UserInputPosition{
		ID:           "turn#0",
		Seq:          7,
		Preview:      "Ship release",
		Answer:       "Updated 3 files.",
		Marks:        MergeHighlightMarks([]string{MarkDelivered}, MarkStarred, MarkNeedsYou, MarkDelivered),
		Origin:       OriginSupervision,
		ChangedFiles: 3,
	}
	const wantHighlighted = `{"id":"turn#0","seq":7,"preview":"Ship release","answer":"Updated 3 files.","marks":["needs_you","starred","delivered"],"origin":"supervision","changed_files":3}`
	encoded, err = json.Marshal(highlighted)
	if err != nil || string(encoded) != wantHighlighted {
		t.Fatalf("highlighted position: %s, %v", encoded, err)
	}
	if err := json.Unmarshal(encoded, &old); err != nil || old != (oldPosition{"turn#0", 7}) {
		t.Fatalf("old client read highlighted: %+v, %v", old, err)
	}
	stripped := highlighted.WithoutExcerpts()
	wantStripped := UserInputPosition{
		ID:           "turn#0",
		Seq:          7,
		Marks:        []string{MarkNeedsYou, MarkStarred, MarkDelivered},
		Origin:       OriginSupervision,
		ChangedFiles: 3,
	}
	if !stripped.Equal(wantStripped) {
		t.Fatalf("WithoutExcerpts: got %+v, want %+v", stripped, wantStripped)
	}
}
