package recordingwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Compile-time locks ensuring MeetingHandoff and MeetingFollowup keep their strong ID field types.
var (
	handoffFieldTypeCheck  MeetingHandoff
	followupFieldTypeCheck MeetingFollowup

	_ *MeetingHandoffID    = &handoffFieldTypeCheck.ID
	_ *wireids.MachineID   = &handoffFieldTypeCheck.MachineID
	_ *wireids.SessionID   = &handoffFieldTypeCheck.SessionID
	_ *wireids.MachineID   = &followupFieldTypeCheck.MachineID
	_ *wireids.SessionID   = &followupFieldTypeCheck.SessionID
	_ *MeetingFollowupOpID = &followupFieldTypeCheck.OpID
)

func TestMeetingHandoffJSONRoundTripAndZeroValue(t *testing.T) {
	at := time.Date(2026, 11, 10, 14, 30, 0, 0, time.UTC)

	full := MeetingHandoff{
		ID:         MeetingHandoffID("ho-123"),
		At:         at,
		MachineID:  wireids.MachineID("mac-1"),
		SessionID:  wireids.SessionID("sess-1"),
		Title:      "Site redesign",
		Transcript: true,
		State:      HandoffFailed,
		Problem:    "send_failed",
	}
	const wantFull = `{"id":"ho-123","at":"2026-11-10T14:30:00Z","machine_id":"mac-1","session_id":"sess-1","title":"Site redesign","transcript":true,"state":"failed","problem":"send_failed"}`

	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full MeetingHandoff: %v", err)
	}
	if string(raw) != wantFull {
		t.Fatalf("full MeetingHandoff JSON:\n got: %s\nwant: %s", raw, wantFull)
	}
	var back MeetingHandoff
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal full MeetingHandoff: %v", err)
	}
	if !reflect.DeepEqual(back, full) {
		t.Fatalf("round-trip MeetingHandoff mismatch:\n got: %+v\nwant: %+v", back, full)
	}
	if back.ID.String() != "ho-123" || back.MachineID.String() != "mac-1" || back.SessionID.String() != "sess-1" {
		t.Fatalf("unexpected String() values: id=%q machine=%q session=%q", back.ID.String(), back.MachineID.String(), back.SessionID.String())
	}

	// Optional fields (title, transcript, problem) must stay omitted when zero.
	minimal := MeetingHandoff{
		ID:        MeetingHandoffID("ho-min"),
		At:        at,
		MachineID: wireids.MachineID("mac-2"),
		SessionID: wireids.SessionID("sess-2"),
		State:     HandoffSent,
	}
	const wantMinimal = `{"id":"ho-min","at":"2026-11-10T14:30:00Z","machine_id":"mac-2","session_id":"sess-2","state":"sent"}`
	rawMinimal, err := json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal minimal MeetingHandoff: %v", err)
	}
	if string(rawMinimal) != wantMinimal {
		t.Fatalf("minimal MeetingHandoff JSON:\n got: %s\nwant: %s", rawMinimal, wantMinimal)
	}

	// Zero value keeps non-omitempty ID/state keys as empty strings and omits omitempty keys.
	rawZero, err := json.Marshal(MeetingHandoff{})
	if err != nil {
		t.Fatalf("marshal zero MeetingHandoff: %v", err)
	}
	const wantZero = `{"id":"","at":"0001-01-01T00:00:00Z","machine_id":"","session_id":"","state":""}`
	if string(rawZero) != wantZero {
		t.Fatalf("zero MeetingHandoff JSON:\n got: %s\nwant: %s", rawZero, wantZero)
	}
	var fromEmptyObj MeetingHandoff
	if err := json.Unmarshal([]byte(`{}`), &fromEmptyObj); err != nil {
		t.Fatalf("unmarshal empty object into MeetingHandoff: %v", err)
	}
	if fromEmptyObj != (MeetingHandoff{}) {
		t.Fatalf("empty object MeetingHandoff = %+v, want zero value", fromEmptyObj)
	}
}

func TestMeetingFollowupJSONRoundTripAndZeroValue(t *testing.T) {
	full := MeetingFollowup{
		MachineID: wireids.MachineID("server"),
		SessionID: wireids.SessionID("fu-1"),
		Pending:   true,
		OpID:      MeetingFollowupOpID("a0000000-0000-4000-8000-000000000001"),
	}
	const wantFull = `{"machine_id":"server","session_id":"fu-1","pending":true,"op_id":"a0000000-0000-4000-8000-000000000001"}`

	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full MeetingFollowup: %v", err)
	}
	if string(raw) != wantFull {
		t.Fatalf("full MeetingFollowup JSON:\n got: %s\nwant: %s", raw, wantFull)
	}
	var back MeetingFollowup
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal full MeetingFollowup: %v", err)
	}
	if back != full {
		t.Fatalf("round-trip MeetingFollowup mismatch:\n got: %+v\nwant: %+v", back, full)
	}
	if back.MachineID.String() != "server" || back.SessionID.String() != "fu-1" || back.OpID.String() != "a0000000-0000-4000-8000-000000000001" {
		t.Fatalf("unexpected String() values: machine=%q session=%q op=%q", back.MachineID.String(), back.SessionID.String(), back.OpID.String())
	}

	// All fields have omitempty: zero value must marshal as "{}".
	rawZero, err := json.Marshal(MeetingFollowup{})
	if err != nil {
		t.Fatalf("marshal zero MeetingFollowup: %v", err)
	}
	if string(rawZero) != `{}` {
		t.Fatalf("zero MeetingFollowup JSON = %s, want {}", rawZero)
	}
	var fromEmptyObj MeetingFollowup
	if err := json.Unmarshal([]byte(`{}`), &fromEmptyObj); err != nil {
		t.Fatalf("unmarshal empty object into MeetingFollowup: %v", err)
	}
	if fromEmptyObj != (MeetingFollowup{}) {
		t.Fatalf("empty object MeetingFollowup = %+v, want zero value", fromEmptyObj)
	}

	// Settled follow-up omits pending and exposes ConvView through FollowupView().
	settled := MeetingFollowup{
		MachineID: wireids.MachineID("server"),
		SessionID: wireids.SessionID("fu-2"),
		OpID:      MeetingFollowupOpID("b0000000-0000-4000-8000-000000000002"),
	}
	rawSettled, err := json.Marshal(settled)
	if err != nil {
		t.Fatalf("marshal settled MeetingFollowup: %v", err)
	}
	const wantSettled = `{"machine_id":"server","session_id":"fu-2","op_id":"b0000000-0000-4000-8000-000000000002"}`
	if string(rawSettled) != wantSettled {
		t.Fatalf("settled MeetingFollowup JSON:\n got: %s\nwant: %s", rawSettled, wantSettled)
	}
	view := (Meeting{Followup: &settled}).FollowupView()
	if view == nil || *view != (ConvView{MachineID: "server", SessionID: "fu-2"}) {
		t.Fatalf("FollowupView() = %+v, want {server fu-2}", view)
	}
	if pendingView := (Meeting{Followup: &full}).FollowupView(); pendingView != nil {
		t.Fatalf("pending FollowupView() = %+v, want nil", pendingView)
	}
	if emptySessionView := (Meeting{Followup: &MeetingFollowup{MachineID: "server"}}).FollowupView(); emptySessionView != nil {
		t.Fatalf("empty session FollowupView() = %+v, want nil", emptySessionView)
	}
}

func TestMeetingJSONKeepsHandoffsAndFollowupBytes(t *testing.T) {
	at := time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)
	m := Meeting{
		Followup: &MeetingFollowup{
			MachineID: wireids.MachineID("server"),
			SessionID: wireids.SessionID("fu-1"),
			OpID:      MeetingFollowupOpID("op-1"),
		},
		Handoffs: []MeetingHandoff{
			{
				ID:        MeetingHandoffID("ho-1"),
				At:        at,
				MachineID: wireids.MachineID("mac-1"),
				SessionID: wireids.SessionID("agent-1"),
				Title:     "Design review",
				State:     HandoffSent,
			},
		},
	}
	const want = `{
  "followup": {
    "machine_id": "server",
    "session_id": "fu-1",
    "op_id": "op-1"
  },
  "handoffs": [
    {
      "id": "ho-1",
      "at": "2026-11-10T15:00:00Z",
      "machine_id": "mac-1",
      "session_id": "agent-1",
      "title": "Design review",
      "state": "sent"
    }
  ]
}
`
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal Meeting: %v", err)
	}
	if string(raw)+"\n" != want {
		t.Fatalf("meeting.json changed:\n%s", raw)
	}
	var back Meeting
	if err := json.Unmarshal([]byte(want), &back); err != nil {
		t.Fatalf("unmarshal Meeting: %v", err)
	}
	if !reflect.DeepEqual(back, m) {
		t.Fatalf("Meeting round-trip mismatch:\n got: %+v\nwant: %+v", back, m)
	}
	cloned := m.Clone()
	if !reflect.DeepEqual(cloned, m) {
		t.Fatalf("Meeting.Clone() mismatch:\n got: %+v\nwant: %+v", cloned, m)
	}
	cloned.Followup.OpID = "op-2"
	cloned.Handoffs[0].ID = "ho-2"
	if m.Followup.OpID != "op-1" || m.Handoffs[0].ID != "ho-1" {
		t.Fatalf("Clone mutated original: %+v", m)
	}
}
