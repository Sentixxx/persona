package extwire

const ScopeAssistantEntriesRead = "assistant.entries.read"

// ScopeAssistantEntriesWrite lets an extension write and withdraw managed rulebook rules only (assistant.entries.write,
// assistant.entries.withdraw); it opens no route and never another kind of entry.
const ScopeAssistantEntriesWrite = "assistant.entries.write"

func init() {
	addRouteScopes(map[string]string{"GET /api/v1/assistant/entries": ScopeAssistantEntriesRead})
}
