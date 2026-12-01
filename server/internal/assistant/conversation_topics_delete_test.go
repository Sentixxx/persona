package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestConversationTopicsInvalidationIsConversationContent(t *testing.T) {
	if !conversationContentEvent(string(assistantwire.ConversationTopicsChanged)) {
		t.Fatal("a deleted conversation could replay its review invalidation")
	}
}
