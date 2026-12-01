package extension

import (
	"slices"
	"testing"
)

func TestAssistantEntriesWriteScope(t *testing.T) {
	if !slices.Contains(HubScopes, ScopeAssistantEntriesWrite) {
		t.Fatal("assistant.entries.write is not a hub scope")
	}
	if InEveryScope(ScopeAssistantEntriesWrite) || slices.Contains(EveryScope(), ScopeAssistantEntriesWrite) {
		t.Fatal("the legacy full-hub grant must not cover assistant.entries.write")
	}
	if _, ok := ScopeTitle(ScopeAssistantEntriesWrite); !ok {
		t.Fatal("assistant.entries.write has no title")
	}
	full := Permissions{HubAPI: true}
	if full.coversScopeConsent(ScopeAssistantEntriesWrite) {
		t.Fatal("a full-hub grant consents to assistant.entries.write")
	}
}
