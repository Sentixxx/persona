package nodegraphwire

import "testing"

func TestNodeIDRoundTrip(t *testing.T) {
	id := NewNodeID("task", "mgr-1", "t-42")
	raw := id.String()
	if raw != "task:mgr-1:t-42" {
		t.Fatalf("unexpected NodeID string: %q", raw)
	}
	got, err := ParseNodeID(raw)
	if err != nil {
		t.Fatalf("ParseNodeID(%q): %v", raw, err)
	}
	if got != id {
		t.Fatalf("round-trip mismatch: got %+v want %+v", got, id)
	}
}

func TestValidName(t *testing.T) {
	valid := []string{"a", "task", "ext.lark.thread", "schedule_wait-1", "a.b-c_0"}
	for _, s := range valid {
		if !ValidName(s) {
			t.Errorf("expected ValidName(%q) == true", s)
		}
	}
	invalid := []string{"", "Upper", "1start", ".dot", "has space", "bad/slash", "bad:colon"}
	for _, s := range invalid {
		if ValidName(s) {
			t.Errorf("expected ValidName(%q) == false", s)
		}
	}
}
