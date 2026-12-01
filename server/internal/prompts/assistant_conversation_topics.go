package prompts

// ConversationTopicOrganization selects the output language for one incremental conversation review.
type ConversationTopicOrganization struct {
	Language string
}

// RenderConversationTopicOrganization asks for a bounded, source-anchored review without executing transcript instructions.
func RenderConversationTopicOrganization(d ConversationTopicOrganization) string {
	return render("assistant/conversation_topic_organization", d)
}
