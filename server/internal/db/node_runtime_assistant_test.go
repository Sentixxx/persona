package db

import (
	"context"
	"encoding/json"
	"testing"
)

func TestNodeRuntimeAssistantIsPersistedAndLatched(t *testing.T) {
	var state NodeSession
	if err := json.Unmarshal([]byte(`{"launcher":"agy","cwd":"/work/project","runtime_assistant":true}`), &state); err != nil {
		t.Fatal(err)
	}
	d, ctx := open(t), context.Background()
	if err := d.PutNodeSession(ctx, "machine", "assistant", state); err != nil {
		t.Fatal(err)
	}
	// An older node omits the role on a subsequent state.put.
	legacy := NodeSession{Launcher: state.Launcher, Cwd: state.Cwd}
	if err := d.PutNodeSession(ctx, "machine", "assistant", legacy); err != nil {
		t.Fatal(err)
	}
	if err := d.PutNodeSession(ctx, "machine", "agent", legacy); err != nil {
		t.Fatal(err)
	}
	sessions, err := d.NodeSessions(ctx, "machine")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"assistant": true, "agent": false} {
		session, ok := sessions[id]
		if !ok {
			t.Fatalf("state.load omitted %s", id)
		}
		raw, err := json.Marshal(session)
		if err != nil {
			t.Fatal(err)
		}
		var restored struct {
			RuntimeAssistant bool `json:"runtime_assistant"`
		}
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		if restored.RuntimeAssistant != want {
			t.Errorf("state.load for %s = %s, want runtime_assistant %t", id, raw, want)
		}
	}
}

// The manager-reserved start id of an Assistant conversation (a leader's, which runs in its project folder) comes back
// with state.load, so a node that started again still knows it as the assistant's. Once recorded it stays: neither an
// older node's put without it nor another id replaces it.
func TestNodeAssistantStartIDIsPersistedAndImmutable(t *testing.T) {
	const startID = "11111111-1111-4111-8111-111111111111"
	var state NodeSession
	if err := json.Unmarshal([]byte(`{"launcher":"claude","cwd":"/work/project","assistant_start_id":"`+startID+`"}`), &state); err != nil {
		t.Fatal(err)
	}
	d, ctx := open(t), context.Background()
	if err := d.PutNodeSession(ctx, "machine", "leader", state); err != nil {
		t.Fatal(err)
	}
	for _, later := range []NodeSession{
		{Launcher: state.Launcher, Cwd: state.Cwd},
		{Launcher: state.Launcher, Cwd: state.Cwd, AssistantStartID: "22222222-2222-4222-8222-222222222222"},
	} {
		if err := d.PutNodeSession(ctx, "machine", "leader", later); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.PutNodeSession(ctx, "machine", "agent", NodeSession{Launcher: state.Launcher, Cwd: state.Cwd}); err != nil {
		t.Fatal(err)
	}
	sessions, err := d.NodeSessions(ctx, "machine")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"leader": startID, "agent": ""} {
		session, ok := sessions[id]
		if !ok {
			t.Fatalf("state.load omitted %s", id)
		}
		raw, err := json.Marshal(session)
		if err != nil {
			t.Fatal(err)
		}
		var restored struct {
			AssistantStartID string `json:"assistant_start_id"`
		}
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		if restored.AssistantStartID != want {
			t.Errorf("state.load for %s = %s, want assistant_start_id %q", id, raw, want)
		}
	}
}
