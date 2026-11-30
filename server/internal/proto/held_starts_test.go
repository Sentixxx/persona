package proto_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Compile-time locks pinning the strongly typed ID and state fields in held_starts.go.
var (
	_ proto.StartOpID      = proto.HeldStart{}.OpID
	_ wireids.MachineID    = proto.HeldStart{}.MachineID
	_ wireids.TodoID       = proto.HeldStart{}.TodoID
	_ proto.HeldStartState = proto.HeldStart{}.State
	_ wireids.SessionID    = proto.HeldStart{}.SessionID
	_ wireids.MachineID    = proto.HeldStartList{}.MachineID
	_ proto.StartOpID      = proto.StartStatusParams{}.OpID
	_ wireids.SessionID    = proto.StartStatus{}.SessionID

	_ func(proto.HeldStartState) bool = proto.HeldStartState.Valid
	_ func(proto.StartOpID) string    = proto.StartOpID.String
)

func TestHeldStartStateClosedSet(t *testing.T) {
	want := []struct {
		state proto.HeldStartState
		wire  string
	}{
		{proto.HeldStartWaiting, "waiting"},
		{proto.HeldStartStarting, "starting"},
		{proto.HeldStartFailed, "failed"},
		{proto.HeldStartStarted, "started"},
		{proto.HeldStartDeleted, "deleted"},
	}
	if len(proto.HeldStartStates) != len(want) {
		t.Fatalf("HeldStartStates has %d entries, want %d: %v", len(proto.HeldStartStates), len(want), proto.HeldStartStates)
	}
	seen := make(map[proto.HeldStartState]bool, len(want))
	for i, tc := range want {
		if proto.HeldStartStates[i] != tc.state {
			t.Errorf("HeldStartStates[%d] = %q, want %q", i, proto.HeldStartStates[i], tc.state)
		}
		if string(tc.state) != tc.wire {
			t.Errorf("state wire value = %q, want %q", tc.state, tc.wire)
		}
		if !tc.state.Valid() {
			t.Errorf("%q.Valid() = false, want true", tc.state)
		}
		if seen[tc.state] {
			t.Errorf("duplicate state %q in HeldStartStates", tc.state)
		}
		seen[tc.state] = true
	}

	for _, bad := range []proto.HeldStartState{"", "WAITING", " waiting", "pending", "future_state"} {
		if bad.Valid() {
			t.Errorf("%q.Valid() = true, want false", bad)
		}
	}
}

func TestHeldStartJSONRoundTripAndUnknownState(t *testing.T) {
	sentAt := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	heldAt := time.Date(2026, 11, 28, 10, 0, 5, 0, time.UTC)

	full := proto.HeldStart{
		OpID:        proto.StartOpID("11111111-1111-4111-8111-111111111111"),
		MachineID:   wireids.MachineID("mac-1"),
		Computer:    "Studio Mac",
		Cwd:         "/work/repo",
		Launcher:    "claude",
		AgentType:   "claude",
		Model:       "opus",
		Host:        "local",
		TabName:     "main",
		TodoID:      wireids.TodoID("todo-42"),
		WorkSession: true,
		Prompt:      "fix tests",
		Images:      2,
		State:       proto.HeldStartStarted,
		Failure:     "",
		Error:       "",
		DeleteOnly:  false,
		SessionID:   wireids.SessionID("sess-9"),
		SentAt:      sentAt,
		HeldAt:      heldAt,
		CanRetry:    false,
		CanCancel:   true,
	}

	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full HeldStart: %v", err)
	}
	const wantFull = `{"op_id":"11111111-1111-4111-8111-111111111111","machine_id":"mac-1","computer":"Studio Mac","cwd":"/work/repo","launcher":"claude","agent_type":"claude","model":"opus","host":"local","tab_name":"main","todo_id":"todo-42","work_session":true,"prompt":"fix tests","images":2,"state":"started","session_id":"sess-9","sent_at":"2026-11-28T10:00:00Z","held_at":"2026-11-28T10:00:05Z","can_cancel":true}`
	if string(raw) != wantFull {
		t.Fatalf("full JSON =\n  %s\nwant\n  %s", raw, wantFull)
	}

	var decoded proto.HeldStart
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal full HeldStart: %v", err)
	}
	if decoded != full {
		t.Fatalf("round-trip mismatch:\n got  %+v\n want %+v", decoded, full)
	}
	if decoded.OpID.String() != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("OpID.String() = %q", decoded.OpID.String())
	}

	// Unknown state from a newer peer must unmarshal and re-marshal losslessly while Valid() reports false.
	const unknownJSON = `{"op_id":"op-future","machine_id":"mac-1","state":"future_state","sent_at":"2026-11-28T10:00:00Z","held_at":"2026-11-28T10:00:05Z"}`
	var future proto.HeldStart
	if err := json.Unmarshal([]byte(unknownJSON), &future); err != nil {
		t.Fatalf("unmarshal unknown state: %v", err)
	}
	if future.State != "future_state" || future.State.Valid() {
		t.Fatalf("unknown state = %q, Valid = %v", future.State, future.State.Valid())
	}
	reencoded, err := json.Marshal(future)
	if err != nil {
		t.Fatalf("re-marshal unknown state: %v", err)
	}
	if string(reencoded) != unknownJSON {
		t.Fatalf("unknown state round-trip = %s, want %s", reencoded, unknownJSON)
	}

	// Non-string state must still be rejected by encoding/json.
	var bad proto.HeldStart
	if err := json.Unmarshal([]byte(`{"op_id":"op-1","machine_id":"mac-1","state":123}`), &bad); err == nil {
		t.Fatal("non-string state was accepted")
	}
}

func TestHeldStartZeroValueAndOmitEmpty(t *testing.T) {
	var zero proto.HeldStart
	if zero.State.Valid() {
		t.Fatalf("zero State.Valid() = true, want false")
	}
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshal zero HeldStart: %v", err)
	}
	const wantZero = `{"op_id":"","machine_id":"","state":"","sent_at":"0001-01-01T00:00:00Z","held_at":"0001-01-01T00:00:00Z"}`
	if string(raw) != wantZero {
		t.Fatalf("zero HeldStart JSON = %s, want %s", raw, wantZero)
	}
	for _, omitted := range []string{`"todo_id"`, `"session_id"`, `"computer"`, `"failure"`, `"error"`, `"can_retry"`, `"can_cancel"`} {
		if strings.Contains(string(raw), omitted) {
			t.Errorf("zero HeldStart unexpectedly kept %s in %s", omitted, raw)
		}
	}

	// HeldStartList preserves machine_id and omits empty computer.
	list := proto.HeldStartList{
		MachineID: wireids.MachineID("mac-1"),
		Starts:    []proto.HeldStart{},
	}
	listRaw, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal HeldStartList: %v", err)
	}
	const wantList = `{"machine_id":"mac-1","starts":[]}`
	if string(listRaw) != wantList {
		t.Fatalf("HeldStartList JSON = %s, want %s", listRaw, wantList)
	}
	var listBack proto.HeldStartList
	if err := json.Unmarshal(listRaw, &listBack); err != nil {
		t.Fatalf("unmarshal HeldStartList: %v", err)
	}
	if listBack.MachineID != wireids.MachineID("mac-1") || len(listBack.Starts) != 0 {
		t.Fatalf("HeldStartList round-trip = %+v", listBack)
	}
}

func TestStartStatusWireJSONCompatibility(t *testing.T) {
	params := proto.StartStatusParams{OpID: proto.StartOpID("22222222-2222-4222-8222-222222222222")}
	pRaw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal StartStatusParams: %v", err)
	}
	const wantParams = `{"op_id":"22222222-2222-4222-8222-222222222222"}`
	if string(pRaw) != wantParams {
		t.Fatalf("StartStatusParams JSON = %s, want %s", pRaw, wantParams)
	}
	var pBack proto.StartStatusParams
	if err := json.Unmarshal(pRaw, &pBack); err != nil || pBack != params {
		t.Fatalf("StartStatusParams round-trip = %+v, err=%v", pBack, err)
	}

	// Pending omits empty session_id; started carries session_id.
	pendingRaw, err := json.Marshal(proto.StartStatus{State: proto.StartStatusPending})
	if err != nil {
		t.Fatalf("marshal pending StartStatus: %v", err)
	}
	if string(pendingRaw) != `{"state":"pending"}` {
		t.Fatalf("pending StartStatus JSON = %s", pendingRaw)
	}

	started := proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("sess-1")}
	startedRaw, err := json.Marshal(started)
	if err != nil {
		t.Fatalf("marshal started StartStatus: %v", err)
	}
	const wantStarted = `{"state":"started","session_id":"sess-1"}`
	if string(startedRaw) != wantStarted {
		t.Fatalf("started StartStatus JSON = %s, want %s", startedRaw, wantStarted)
	}
	var sBack proto.StartStatus
	if err := json.Unmarshal(startedRaw, &sBack); err != nil || sBack != started {
		t.Fatalf("StartStatus round-trip = %+v, err=%v", sBack, err)
	}
}
