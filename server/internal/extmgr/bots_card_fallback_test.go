package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
)

type fallbackCardClient struct {
	botport.Client
	rejectCard bool
	patches    int
}

func (client *fallbackCardClient) Send(_ context.Context, _, _, kind, _, _ string) (string, error) {
	if client.rejectCard && kind == botcard.TypeInteractive {
		return "", &botcard.APIError{Op: "send", Code: 230099, Msg: "card table limit exceeded"}
	}
	return "om_ok", nil
}

func (client *fallbackCardClient) UpdateCard(context.Context, string, string) error {
	client.patches++
	return &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card"}
}

func newFallbackCardManager(t *testing.T, client *fallbackCardClient) *Manager {
	t.Helper()
	manager := newTestManager(t)
	manager.bots.mu.Lock()
	defer manager.bots.mu.Unlock()
	manager.bots.loaded = true
	manager.bots.api = client
	manager.bots.set.Enabled = true
	manager.bots.set.Owner = &BotOwner{OpenID: "ou_1", ChatID: "oc_dm"}
	return manager
}

func checkNonCardUpdate(t *testing.T, manager *Manager, client *fallbackCardClient, id string, wantPatches int) {
	t.Helper()
	card := botcard.NewCard("Verify", botcard.Blue, "Verify").Link("Open", "https://example.com").JSON()
	params, _ := json.Marshal(map[string]string{"message_id": id, "card": card})
	_, err := manager.feishuCall(t.Context(), assistantwire.FeishuUpdateCard, params)
	if !botcard.NotCard(err) || botcard.CardRejected(err) || botcard.PostRejected(err) {
		t.Fatalf("expected a non-card target error, got %v", err)
	}
	if client.patches != wantPatches {
		t.Fatalf("PATCH calls = %d, want %d", client.patches, wantPatches)
	}
}

func TestFeishuUpdateCardNotCardWordingHasNoContentRetries(t *testing.T) {
	client := &fallbackCardClient{}
	checkNonCardUpdate(t, newFallbackCardManager(t, client), client, "om_unknown", 1)
}

func TestFeishuUpdateCardKnownFallbackKindNeverPatched(t *testing.T) {
	client := &fallbackCardClient{rejectCard: true}
	manager := newFallbackCardManager(t, client)
	id, err := manager.botPostJSONKeyedOpt(t.Context(), client, "oc_dm", "", "{}", "rich fallback body", "", false, false)
	if err != nil || id != "om_ok" || manager.messageKind(id) != botcard.TypePost {
		t.Fatalf("fallback id=%q kind=%q err=%v", id, manager.messageKind(id), err)
	}
	checkNonCardUpdate(t, manager, client, id, 0)
}

func TestMessageKindRingRecordsInteractiveCard(t *testing.T) {
	client := &fallbackCardClient{}
	manager := newFallbackCardManager(t, client)
	id, err := manager.botPostJSONKeyedOpt(t.Context(), client, "oc_dm", "", "{}", "fallback", "key", false, false)
	if err != nil || id != "om_ok" || manager.messageKind(id) != botcard.TypeInteractive {
		t.Fatalf("card id=%q kind=%q err=%v", id, manager.messageKind(id), err)
	}
	checkNonCardUpdate(t, manager, client, id, 1)
}
