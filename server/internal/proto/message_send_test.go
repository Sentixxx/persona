package proto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Compile-time locks ensuring message-send wire structs keep strongly typed IDs and closed enums (#15397).
var (
	_ wireids.SessionID   = SessionEchoParams{}.SessionID
	_ wireids.ClientMsgID = SessionEchoParams{}.ClientMsgID

	_ SendStateEventType  = MessageSendState{}.Type
	_ wireids.MachineID   = MessageSendState{}.MachineID
	_ wireids.SessionID   = MessageSendState{}.SessionID
	_ wireids.ClientMsgID = MessageSendState{}.ClientMsgID
	_ MessageSendStatus   = MessageSendState{}.State

	_ SendStateEventType = TodoSendState{}.Type
	_ wireids.TodoID     = TodoSendState{}.TodoID
	_ ClientOpID         = TodoSendState{}.ClientOpID
	_ MessageSendStatus  = TodoSendState{}.State
)

func TestMessageSendStatusValidClosedSet(t *testing.T) {
	want := map[MessageSendStatus]string{
		MessageSendProcessing: "processing",
		MessageSendDelivered:  "delivered",
		MessageSendFailed:     "failed",
		MessageSendUnknown:    "unknown",
		MessageSendKept:       "kept",
	}
	if len(MessageSendStatuses) != len(want) {
		t.Fatalf("MessageSendStatuses has %d entries, want %d", len(MessageSendStatuses), len(want))
	}
	seen := make(map[MessageSendStatus]bool, len(MessageSendStatuses))
	for _, s := range MessageSendStatuses {
		if seen[s] {
			t.Errorf("duplicate status %q in MessageSendStatuses", s)
		}
		seen[s] = true
		wire, ok := want[s]
		if !ok {
			t.Errorf("unexpected status %q in MessageSendStatuses", s)
		}
		if s.String() != wire {
			t.Errorf("MessageSendStatus(%q).String() = %q, want %q", s, s.String(), wire)
		}
		if !s.Valid() {
			t.Errorf("MessageSendStatus(%q).Valid() = false, want true", s)
		}
	}
	for _, bad := range []MessageSendStatus{"", "PROCESSING", "delivered ", "queued", "done"} {
		if bad.Valid() {
			t.Errorf("MessageSendStatus(%q).Valid() = true, want false", bad)
		}
	}
}

func TestSendStateEventTypeValidClosedSet(t *testing.T) {
	want := map[SendStateEventType]string{
		MessageSendStateEventType: FeatureMessageSendState,
		TodoSendStateEventType:    FeatureTodoSendState,
	}
	if len(SendStateEventTypes) != len(want) {
		t.Fatalf("SendStateEventTypes has %d entries, want %d", len(SendStateEventTypes), len(want))
	}
	seen := make(map[SendStateEventType]bool, len(SendStateEventTypes))
	for _, typ := range SendStateEventTypes {
		if seen[typ] {
			t.Errorf("duplicate event type %q in SendStateEventTypes", typ)
		}
		seen[typ] = true
		wire, ok := want[typ]
		if !ok {
			t.Errorf("unexpected event type %q in SendStateEventTypes", typ)
		}
		if typ.String() != wire {
			t.Errorf("SendStateEventType(%q).String() = %q, want %q", typ, typ.String(), wire)
		}
		if !typ.Valid() {
			t.Errorf("SendStateEventType(%q).Valid() = false, want true", typ)
		}
	}
	for _, bad := range []SendStateEventType{"", "message_send_state_v2", "MESSAGE_SEND_STATE", "hello"} {
		if bad.Valid() {
			t.Errorf("SendStateEventType(%q).Valid() = true, want false", bad)
		}
	}
	if got := ClientOpID("op-123").String(); got != "op-123" {
		t.Errorf("ClientOpID.String() = %q, want %q", got, "op-123")
	}
}

func TestSessionEchoParamsJSONRoundTrip(t *testing.T) {
	in := SessionEchoParams{
		SessionID:   wireids.SessionID("sess-42"),
		ClientMsgID: wireids.ClientMsgID("msg-99"),
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal SessionEchoParams: %v", err)
	}
	const wantJSON = `{"session_id":"sess-42","client_msg_id":"msg-99"}`
	if string(raw) != wantJSON {
		t.Fatalf("SessionEchoParams JSON = %s, want %s", raw, wantJSON)
	}
	var got SessionEchoParams
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal SessionEchoParams: %v", err)
	}
	if got != in {
		t.Fatalf("SessionEchoParams round-trip = %+v, want %+v", got, in)
	}
}

func TestMessageSendStateJSONRoundTripAndUnknownLossless(t *testing.T) {
	at := time.Date(2026, 12, 1, 3, 15, 0, 0, time.UTC)
	in := MessageSendState{
		Type:        MessageSendStateEventType,
		MachineID:   wireids.MachineID("box-1"),
		SessionID:   wireids.SessionID("sess-1"),
		ClientMsgID: wireids.ClientMsgID("msg-1"),
		State:       MessageSendKept,
		At:          at,
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal MessageSendState: %v", err)
	}
	const wantJSON = `{"type":"message_send_state","machine_id":"box-1","session_id":"sess-1","client_msg_id":"msg-1","state":"kept","at":"2026-12-01T03:15:00Z"}`
	if string(raw) != wantJSON {
		t.Fatalf("MessageSendState JSON = %s, want %s", raw, wantJSON)
	}
	var got MessageSendState
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal MessageSendState: %v", err)
	}
	if got != in || !got.Type.Valid() || !got.State.Valid() {
		t.Fatalf("MessageSendState round-trip = %+v, want %+v", got, in)
	}

	// Unknown future wire values must decode and re-encode losslessly while Valid() reports false.
	const unknownJSON = `{"type":"message_send_state_v2","machine_id":"box-1","session_id":"sess-1","client_msg_id":"msg-1","state":"queued_future","at":"2026-12-01T03:15:00Z"}`
	var future MessageSendState
	if err := json.Unmarshal([]byte(unknownJSON), &future); err != nil {
		t.Fatalf("unmarshal unknown MessageSendState: %v", err)
	}
	if future.Type != "message_send_state_v2" || future.Type.Valid() {
		t.Fatalf("future Type = %q (valid=%t), want invalid %q", future.Type, future.Type.Valid(), "message_send_state_v2")
	}
	if future.State != "queued_future" || future.State.Valid() {
		t.Fatalf("future State = %q (valid=%t), want invalid %q", future.State, future.State.Valid(), "queued_future")
	}
	remarshaled, err := json.Marshal(future)
	if err != nil {
		t.Fatalf("re-marshal unknown MessageSendState: %v", err)
	}
	if string(remarshaled) != unknownJSON {
		t.Fatalf("re-marshaled unknown MessageSendState = %s, want %s", remarshaled, unknownJSON)
	}
}

func TestTodoSendStateJSONRoundTripAndUnknownLossless(t *testing.T) {
	at := time.Date(2026, 12, 1, 3, 20, 0, 0, time.UTC)
	in := TodoSendState{
		Type:       TodoSendStateEventType,
		TodoID:     wireids.TodoID("todo_a1"),
		ClientOpID: ClientOpID("00000000-0000-4000-8000-0000000a0465"),
		State:      MessageSendDelivered,
		At:         at,
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal TodoSendState: %v", err)
	}
	const wantJSON = `{"type":"todo_send_state","todo_id":"todo_a1","client_op_id":"00000000-0000-4000-8000-0000000a0465","state":"delivered","at":"2026-12-01T03:20:00Z"}`
	if string(raw) != wantJSON {
		t.Fatalf("TodoSendState JSON = %s, want %s", raw, wantJSON)
	}
	var got TodoSendState
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal TodoSendState: %v", err)
	}
	if got != in || !got.Type.Valid() || !got.State.Valid() {
		t.Fatalf("TodoSendState round-trip = %+v, want %+v", got, in)
	}

	// Unknown future wire values must decode and re-encode losslessly while Valid() reports false.
	const unknownJSON = `{"type":"todo_send_state_v2","todo_id":"todo_a1","client_op_id":"op-future","state":"deferred_future","at":"2026-12-01T03:20:00Z"}`
	var future TodoSendState
	if err := json.Unmarshal([]byte(unknownJSON), &future); err != nil {
		t.Fatalf("unmarshal unknown TodoSendState: %v", err)
	}
	if future.Type != "todo_send_state_v2" || future.Type.Valid() {
		t.Fatalf("future Type = %q (valid=%t), want invalid %q", future.Type, future.Type.Valid(), "todo_send_state_v2")
	}
	if future.State != "deferred_future" || future.State.Valid() {
		t.Fatalf("future State = %q (valid=%t), want invalid %q", future.State, future.State.Valid(), "deferred_future")
	}
	remarshaled, err := json.Marshal(future)
	if err != nil {
		t.Fatalf("re-marshal unknown TodoSendState: %v", err)
	}
	if string(remarshaled) != unknownJSON {
		t.Fatalf("re-marshaled unknown TodoSendState = %s, want %s", remarshaled, unknownJSON)
	}
}

func TestMessageSendZeroValuesAndEmptyObjectCompatibility(t *testing.T) {
	t.Run("SessionEchoParams", func(t *testing.T) {
		var zero SessionEchoParams
		raw, err := json.Marshal(zero)
		if err != nil {
			t.Fatalf("marshal zero: %v", err)
		}
		if string(raw) != `{"session_id":"","client_msg_id":""}` {
			t.Fatalf("zero SessionEchoParams JSON = %s", raw)
		}
		var fromEmpty SessionEchoParams
		if err := json.Unmarshal([]byte(`{}`), &fromEmpty); err != nil {
			t.Fatalf("unmarshal empty object: %v", err)
		}
		if fromEmpty != zero {
			t.Fatalf("fromEmpty = %+v, want zero", fromEmpty)
		}
	})

	t.Run("MessageSendState", func(t *testing.T) {
		var zero MessageSendState
		raw, err := json.Marshal(zero)
		if err != nil {
			t.Fatalf("marshal zero: %v", err)
		}
		const want = `{"type":"","machine_id":"","session_id":"","client_msg_id":"","state":"","at":"0001-01-01T00:00:00Z"}`
		if string(raw) != want {
			t.Fatalf("zero MessageSendState JSON = %s, want %s", raw, want)
		}
		var fromEmpty MessageSendState
		if err := json.Unmarshal([]byte(`{}`), &fromEmpty); err != nil {
			t.Fatalf("unmarshal empty object: %v", err)
		}
		if fromEmpty != zero || fromEmpty.Type.Valid() || fromEmpty.State.Valid() {
			t.Fatalf("fromEmpty = %+v, want zero invalid", fromEmpty)
		}
	})

	t.Run("TodoSendState", func(t *testing.T) {
		var zero TodoSendState
		raw, err := json.Marshal(zero)
		if err != nil {
			t.Fatalf("marshal zero: %v", err)
		}
		const want = `{"type":"","todo_id":"","client_op_id":"","state":"","at":"0001-01-01T00:00:00Z"}`
		if string(raw) != want {
			t.Fatalf("zero TodoSendState JSON = %s, want %s", raw, want)
		}
		var fromEmpty TodoSendState
		if err := json.Unmarshal([]byte(`{}`), &fromEmpty); err != nil {
			t.Fatalf("unmarshal empty object: %v", err)
		}
		if fromEmpty != zero || fromEmpty.Type.Valid() || fromEmpty.State.Valid() {
			t.Fatalf("fromEmpty = %+v, want zero invalid", fromEmpty)
		}
	})
}
