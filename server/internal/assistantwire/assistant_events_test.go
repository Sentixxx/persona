package assistantwire

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The typed assistant events marshal to the bytes of the maps they replace (typed core plan P7, #15397).
func TestAssistantEventsMatchTheirMapBytes(t *testing.T) {
	res := proto.Resolution{Answers: map[string]string{"q": "a"}}
	view := wire.AssistantView{ID: "v1", Conversation: "c1", Version: 2, CreatedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	cases := []struct {
		name  string
		typed any
		old   map[string]any
	}{
		{"todos", ChangedEvent{Type: TodosChanged}, map[string]any{"type": "todos"}},
		{"directions", ChangedEvent{Type: DirectionsChanged}, map[string]any{"type": "directions"}},
		{"session_tree", ChangedEvent{Type: SessionTreeChanged}, map[string]any{"type": "session_tree"}},
		{"interaction_reanswered", InteractionReansweredEvent{ID: "ix-1", Resolution: res, Type: InteractionReanswered},
			map[string]any{"type": "interaction_reanswered", "id": "ix-1", "resolution": res}},
		{"assistant_view", AssistantViewEvent{Conversation: "c1", Type: AssistantViewChanged, View: view},
			map[string]any{"type": "assistant_view", "conversation": "c1", "view": view}},
	}
	for _, tc := range cases {
		got, _ := json.Marshal(tc.typed)
		want, _ := json.Marshal(tc.old)
		if string(got) != string(want) {
			t.Errorf("%s:\n typed %s\n map   %s", tc.name, got, want)
		}
	}
}
