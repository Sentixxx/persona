package assistantwire

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/wireids"
)

// These assignments lock each contract field to its named wire type at compile time.
var (
	_ TodoEventChatID          = TodoEventThread{}.ChatID
	_ TodoEventThreadID        = TodoEventThread{}.ThreadID
	_ TodoEventResponsibleKind = TodoEventResponsible{}.Kind
	_ wireids.MachineID        = TodoEventResponsible{}.MachineID
	_ wireids.SessionID        = TodoEventResponsible{}.SessionID
	_ wireids.TodoID           = TodoChangedEvent{}.ID
	_ TodoChangedEventKind     = TodoChangedEvent{}.Kind
	_ TodoEventDecisionID      = TodoEventDecision{}.ID
	_ TodoEventDecisionID      = TodoEventDecision{}.SupersedesID
	_ wireids.TodoID           = TodoDecisionEvent{}.ID
)

func TestTodoEventJSONExactBytesRoundTrip(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		target any
	}{
		{
			name:   "changed with known kinds and all thread and responsible IDs",
			raw:    `{"id":"todo-neutral","title":"A title","thread":{"channel":"channel","chat_id":"chat-neutral","thread_id":"thread-neutral","title":"A thread"},"done":true,"supervisor":"supervisor-neutral","kind":"concern","responsible":{"kind":"session","name":"A responsible party","machine_id":"machine-neutral","session_id":"session-neutral"},"what":"updated"}`,
			target: new(TodoChangedEvent),
		},
		{
			name:   "changed with empty optional kind",
			raw:    `{"id":"todo-empty","title":"A title","what":"updated"}`,
			target: new(TodoChangedEvent),
		},
		{
			name:   "decision with all IDs",
			raw:    `{"id":"todo-neutral","title":"A title","thread":{"channel":"channel","chat_id":"chat-neutral","thread_id":"thread-neutral","title":"A thread"},"decision":{"id":"decision-neutral","question":"A question","choice":"A choice","reason":"A reason","source":"manual","supersedes_id":"decision-previous"}}`,
			target: new(TodoDecisionEvent),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.raw), tc.target); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(tc.target)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.raw {
				t.Fatalf("JSON bytes changed:\n got: %s\nwant: %s", got, tc.raw)
			}
		})
	}
}

func TestTodoEventUnknownEnumsRemainCompatible(t *testing.T) {
	const raw = `{"id":"todo-unknown","title":"A title","kind":"future-todo-kind","responsible":{"kind":"future-responsible-kind","name":"A responsible party"},"what":"updated"}`
	var event TodoChangedEvent
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatalf("an unknown enum must decode: %v", err)
	}
	if event.Kind != TodoChangedEventKind("future-todo-kind") {
		t.Fatalf("todo kind changed: %q", event.Kind)
	}
	if event.Responsible == nil || event.Responsible.Kind != TodoEventResponsibleKind("future-responsible-kind") {
		t.Fatalf("responsible kind changed: %+v", event.Responsible)
	}
	if event.Kind.Valid() || event.Responsible.Kind.Valid() {
		t.Fatal("unknown enum values must not be Valid")
	}
	got, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != raw {
		t.Fatalf("unknown enums did not survive exactly:\n got: %s\nwant: %s", got, raw)
	}
}

func TestTodoEventKindsValid(t *testing.T) {
	for _, tc := range []struct {
		kind TodoEventResponsibleKind
		want bool
	}{
		{TodoEventResponsibleKindSession, true},
		{TodoEventResponsibleKindPerson, true},
		{TodoEventResponsibleKind(""), false},
		{TodoEventResponsibleKind("future-responsible-kind"), false},
	} {
		if got := tc.kind.Valid(); got != tc.want {
			t.Errorf("TodoEventResponsibleKind(%q).Valid() = %v, want %v", tc.kind, got, tc.want)
		}
	}
	for _, tc := range []struct {
		kind TodoChangedEventKind
		want bool
	}{
		{TodoChangedEventKindDefault, true},
		{TodoChangedEventKindConcern, true},
		{TodoChangedEventKind("task"), false},
		{TodoChangedEventKind("future-todo-kind"), false},
	} {
		if got := tc.kind.Valid(); got != tc.want {
			t.Errorf("TodoChangedEventKind(%q).Valid() = %v, want %v", tc.kind, got, tc.want)
		}
	}
}
