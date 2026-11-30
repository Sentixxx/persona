package assistantwire_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCallRingWireJSONCompatibility(t *testing.T) {
	const original = `{"id":"call-1","title":"Reminder","conversation_id":"conv-1","attempt":1}`
	var ring assistantwire.CallRing
	if err := json.Unmarshal([]byte(original), &ring); err != nil {
		t.Fatal(err)
	}
	if ring.ID != assistantwire.UrgentCallID("call-1") {
		t.Fatalf("ID = %q", ring.ID)
	}
	if ring.ConversationID != wireids.ConversationID("conv-1") {
		t.Fatalf("ConversationID = %q", ring.ConversationID)
	}
	encoded, err := json.Marshal(ring)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != original {
		t.Fatalf("round trip = %s, want %s", encoded, original)
	}
}

func TestCallRingFailureReasonClosedSet(t *testing.T) {
	for _, tc := range []struct {
		reason assistantwire.CallRingFailureReason
		wire   string
	}{
		{assistantwire.CallNoPhone, `{"devices":0,"reason":"no_phone"}`},
		{assistantwire.CallRefused, `{"devices":0,"reason":"refused"}`},
	} {
		if !tc.reason.Valid() {
			t.Errorf("%q is not valid", tc.reason)
		}
		encoded, err := json.Marshal(assistantwire.CallRingResult{Reason: tc.reason})
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != tc.wire {
			t.Errorf("round trip = %s, want %s", encoded, tc.wire)
		}
	}

	const future = `{"devices":0,"reason":"future_reason"}`
	var result assistantwire.CallRingResult
	if err := json.Unmarshal([]byte(future), &result); err != nil {
		t.Fatal(err)
	}
	if result.Reason.Valid() || result.Reason != "future_reason" {
		t.Fatalf("unknown reason = %q, Valid = %v", result.Reason, result.Reason.Valid())
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != future {
		t.Fatalf("unknown round trip = %s, want %s", encoded, future)
	}
	if err := json.Unmarshal([]byte(`{"devices":0,"reason":42}`), &result); err == nil {
		t.Fatal("non-string reason was accepted")
	}

	encoded, err = json.Marshal(assistantwire.CallRingResult{Devices: 2})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"devices":2}` {
		t.Fatalf("empty reason was not omitted: %s", encoded)
	}
}
