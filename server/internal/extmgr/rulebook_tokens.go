package extmgr

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Managed rulebook writes (docs/assistant/rulebooks.md). An extension granted assistant.entries.write may write and
// withdraw rules of the rulebooks the owner set up; the assistant decides everything else. A write is the owner's own
// only when it carries a token this hub handed that extension with a ui.action the owner made on a full-access
// device: one use, ownerUITokenTTL. Without one it is stored as the extension's (by enkeep, agent trust).

// ownerUITokenTTL is how long an owner token stays good.
const ownerUITokenTTL = 30 * time.Second

// ownerUITokens are the tokens issued and not yet used or expired, by token.
type ownerUITokens struct {
	mu  sync.Mutex
	all map[string]ownerUIToken
}

type ownerUIToken struct {
	extension string
	expires   time.Time
}

// issue is a new token for extension id, good until now+ownerUITokenTTL.
func (t *ownerUITokens) issue(id string, now time.Time) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.all == nil {
		t.all = map[string]ownerUIToken{}
	}
	for k, v := range t.all {
		if !now.Before(v.expires) {
			delete(t.all, k)
		}
	}
	t.all[token] = ownerUIToken{extension: id, expires: now.Add(ownerUITokenTTL)}
	return token
}

// consume says whether token is one issued to extension id that has not expired, and uses it up. A token presented
// by another extension is left alone (it proves nothing about that extension's caller).
func (t *ownerUITokens) consume(id, token string, now time.Time) bool {
	if token == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.all[token]
	if !ok || v.extension != id {
		return false
	}
	delete(t.all, token)
	return now.Before(v.expires)
}

// ownerUITokenFor is the token a ui.action to extension id carries: one when it is granted assistant.entries.write by
// name, "" otherwise.
func (h *Manager) ownerUITokenFor(id string) string {
	if h.extensions == nil || h.extensions.reg == nil || !h.extensions.reg.HubScopeGranted(id, extension.ScopeAssistantEntriesWrite) {
		return ""
	}
	return h.ownerUITokens.issue(id, time.Now())
}

// extensionRulebookCall relays assistant.entries.write and assistant.entries.withdraw from extension id to the
// assistant, after checking its live grant by name and spending the owner token it presents.
func (ps *extensions) extensionRulebookCall(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	if ps.reg == nil || !ps.reg.HubScopeGranted(id, extension.ScopeAssistantEntriesWrite) {
		data, _ := json.Marshal(map[string]string{"scope": extension.ScopeAssistantEntriesWrite})
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": requires " + extension.ScopeAssistantEntriesWrite, Data: data}
	}
	if ps.h == nil {
		return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	var token struct {
		OwnerUIToken string `json:"owner_ui_token"`
	}
	_ = json.Unmarshal(params, &token)
	owner := ps.h.ownerUITokens.consume(id, token.OwnerUIToken, time.Now())
	var out json.RawMessage
	if err := ps.h.kbAsk(assistantwire.WithEntriesWriter(ctx, id, owner), method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}
