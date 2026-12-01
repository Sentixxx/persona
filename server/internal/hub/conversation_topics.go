package hub

import "github.com/nwverse/persona/server/internal/assistantwire"

// featureConversationTopics is present only while the default manager can persist and serve review boards. Older
// managers and extension reports cannot turn an unavailable board into an empty one.
const featureConversationTopics = assistantwire.CapabilityConversationTopics

func (h *Hub) conversationTopicsFeatures() []string {
	if !h.defaultManagerNames(assistantwire.CapabilityConversationTopics) {
		return nil
	}
	return []string{featureConversationTopics}
}
