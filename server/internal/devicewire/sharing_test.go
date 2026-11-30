package devicewire_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// The public share page is a published contract: typing PublicShareMessage.ID
// and .Role must keep the exact JSON field names and values they had as plain
// strings (#15397, #18363).
func TestPublicShareRoleClosedSet(t *testing.T) {
	if devicewire.PublicShareRoleUser != "user" || devicewire.PublicShareRoleAssistant != "assistant" {
		t.Fatalf("wire values changed: user=%q assistant=%q", devicewire.PublicShareRoleUser, devicewire.PublicShareRoleAssistant)
	}
	for _, role := range []devicewire.PublicShareRole{devicewire.PublicShareRoleUser, devicewire.PublicShareRoleAssistant} {
		if !role.Valid() {
			t.Errorf("Valid(%q) = false, want true", role)
		}
	}
	for _, role := range []devicewire.PublicShareRole{"", "tool", "system", "User", "USER", " user", "assistant ", "unknown"} {
		if role.Valid() {
			t.Errorf("Valid(%q) = true, want false", role)
		}
	}
}

func TestPublicShareMessageIDValid(t *testing.T) {
	if devicewire.PublicShareMessageID("").Valid() {
		t.Error("the zero ID is not valid: it marks a message whose public ID is not assigned yet")
	}
	for _, id := range []devicewire.PublicShareMessageID{"selection-one", "0e1f2a3b4c5d6e7f8091a2b3c4d5e6f7", "random-token"} {
		if !id.Valid() {
			t.Errorf("Valid(%q) = false, want true", id)
		}
	}
}

func TestPublicShareMessageJSONKeepsLegacyBytes(t *testing.T) {
	got, err := json.Marshal(devicewire.PublicShareMessage{ID: "m-1", Role: devicewire.PublicShareRoleUser, Text: "hello"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"message_id":"m-1","role":"user","text":"hello"}`
	if string(got) != want {
		t.Errorf("marshal = %s, want the legacy bytes %s", got, want)
	}
	full := devicewire.PublicShareMessage{
		ID:   "m-2",
		Role: devicewire.PublicShareRoleAssistant,
		Text: "answer",
		Execution: []devicewire.ShareExecution{{
			Kind: "tool", ToolID: "t-1", Name: "command", Arguments: "ls",
			Results: []devicewire.ShareResult{{Text: "ok"}},
		}},
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal with execution: %v", err)
	}
	var back devicewire.PublicShareMessage
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal round trip: %v", err)
	}
	if !reflect.DeepEqual(back, full) {
		t.Errorf("round trip = %+v, want %+v", back, full)
	}
}

func TestPublicShareMessageDecodesLegacyJSON(t *testing.T) {
	legacy := `{"message_id":"m-9","role":"assistant","text":"reply","execution":[{"kind":"tool","tool_id":"t","name":"command","arguments":"a","results":[{"text":"r"}]}]}`
	var m devicewire.PublicShareMessage
	if err := json.Unmarshal([]byte(legacy), &m); err != nil {
		t.Fatalf("legacy payload must still decode: %v", err)
	}
	if m.ID != "m-9" || m.Role != devicewire.PublicShareRoleAssistant || !m.ID.Valid() || !m.Role.Valid() {
		t.Errorf("legacy payload decoded to %+v, want ID m-9 and a valid assistant role", m)
	}
	// A role outside the closed set still decodes for wire compatibility; only
	// Valid reports it as undefined, and re-encoding keeps the original string.
	var odd devicewire.PublicShareMessage
	if err := json.Unmarshal([]byte(`{"message_id":"m-10","role":"system","text":"old"}`), &odd); err != nil {
		t.Fatalf("unknown role must still decode: %v", err)
	}
	if odd.Role.Valid() {
		t.Error("Valid(system) = true, want false")
	}
	raw, err := json.Marshal(odd)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if string(raw) != `{"message_id":"m-10","role":"system","text":"old"}` {
		t.Errorf("unknown role re-encoded as %s, want the original string preserved", raw)
	}
}
