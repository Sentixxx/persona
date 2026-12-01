package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/extwire"
)

type viewLinkStubHub struct {
	next  Host
	token string
	err   error
	calls atomic.Int32
}

func (s *viewLinkStubHub) Call(ctx context.Context, method string, params, out any) error {
	if method == assistantwire.MethodApp {
		if ac, ok := params.(assistantwire.AppCall); ok && ac.AppID == extwire.AppHub && ac.Method == extwire.HubViewLinkMint {
			s.calls.Add(1)
			if s.err != nil {
				return s.err
			}
			raw, _ := json.Marshal(viewLinkMintReply{
				Token:     s.token,
				ExpiresAt: time.Now().UTC().Add(4 * time.Hour),
			})
			if dst, ok := out.(*json.RawMessage); ok {
				*dst = raw
				return nil
			}
			return json.Unmarshal(raw, out)
		}
	}
	if s.next != nil {
		return s.next.Call(ctx, method, params, out)
	}
	return nil
}

func (s *viewLinkStubHub) Notify(event string, params any) error {
	if s.next != nil {
		return s.next.Notify(event, params)
	}
	return nil
}

func TestFeishuDMCardDecoratesOnlyOwnerDM(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	w.h.cfg.PublicURL = "https://hub.example.test"

	// Add an opted-in topic group chat beside the owner's DM.
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"topic_chats":[{"chat_id":"oc_group1","name":"Team"}]}`); code != 200 {
		t.Fatalf("add topic chat: %d %v", code, out)
	}

	stub := &viewLinkStubHub{next: w.h.opts.Hub, token: "jv_deadbeef0123456789"}
	w.h.opts.Hub = stub

	card := botcard.NewCard("PR Update", botcard.Blue, "PR Update").
		Markdown("See [Todo](https://hub.example.test/todos/t1) and [GitHub](https://github.com/nwverse/persona) and [Admin](https://hub.example.test/admin).").
		Buttons(
			botcard.PageBtn("Open conversation", "https://hub.example.test/persona/c1"),
			botcard.LinkBtn("External", "https://example.org/docs"),
			botcard.Overflow(map[string]any{"a": "nop"},
				botcard.MenuItem{Label: "Dismiss", Value: map[string]any{"choice": "dismiss"}},
			),
		)

	// The owner DM gets tokens on Persona Web buttons and Markdown links.
	beforeDM := w.api.total()
	res := w.feishu(t, assistantwire.FeishuPost, map[string]any{"card": card.JSON()})
	dmMsgID, _ := res["message_id"].(string)
	if dmMsgID == "" {
		t.Fatalf("missing DM message_id: %v", res)
	}
	dmCalls := w.api.since(beforeDM)
	if !strings.Contains(dmCalls, "https://hub.example.test/persona/c1#token=jv_deadbeef0123456789") {
		t.Fatalf("DM card missing view token on direct link: %s", dmCalls)
	}
	wantSidebarInner := url.QueryEscape("https://hub.example.test/persona/c1#token=jv_deadbeef0123456789")
	if !strings.Contains(dmCalls, wantSidebarInner) {
		t.Fatalf("DM card missing view token inside SidebarURL: %s", dmCalls)
	}
	if !strings.Contains(dmCalls, "[Todo](https://hub.example.test/todos/t1#token=jv_deadbeef0123456789)") {
		t.Fatalf("DM card missing view token on Markdown link: %s", dmCalls)
	}
	if strings.Contains(dmCalls, "github.com/nwverse/persona#token=") || strings.Contains(dmCalls, "example.org/docs#token=") {
		t.Fatalf("external link must not receive view token: %s", dmCalls)
	}
	if strings.Contains(dmCalls, "/admin#token=") {
		t.Fatalf("admin link must not receive view token: %s", dmCalls)
	}
	if stub.calls.Load() != 1 {
		t.Fatalf("hub view link mint calls = %d, want 1 (reused within card)", stub.calls.Load())
	}

	// 2. Topic group post MUST NEVER carry any view token.
	beforeGroup := w.api.total()
	_ = w.feishu(t, assistantwire.FeishuPost, map[string]any{"chat_id": "oc_group1", "card": card.JSON()})
	groupCalls := w.api.since(beforeGroup)
	if strings.Contains(groupCalls, "jv_deadbeef") || strings.Contains(groupCalls, "#token=") {
		t.Fatalf("group chat card leaked view token: %s", groupCalls)
	}

	// 3. Updating a remembered DM card attaches the token; updating an unknown message does not.
	beforeUpdateDM := w.api.total()
	_ = w.feishu(t, assistantwire.FeishuUpdateCard, map[string]any{"message_id": dmMsgID, "card": card.JSON()})
	if updated := w.api.since(beforeUpdateDM); !strings.Contains(updated, "jv_deadbeef0123456789") {
		t.Fatalf("updated DM card missing view token: %s", updated)
	}
	beforeUpdateUnknown := w.api.total()
	_ = w.feishu(t, assistantwire.FeishuUpdateCard, map[string]any{"message_id": "om_unknown_chat", "card": card.JSON()})
	if updated := w.api.since(beforeUpdateUnknown); strings.Contains(updated, "jv_deadbeef") {
		t.Fatalf("updated unknown-chat card leaked view token: %s", updated)
	}
}

func TestRewriteCardNodeLinksLegacyMultiURL(t *testing.T) {
	const link = "https://hub.example.test/todos/t1"
	const token = "jv_legacy"
	base := &url.URL{Scheme: "https", Host: "hub.example.test"}

	// An option from a legacy raw card, before Overflow became callback-only.
	links := map[string]any{"url": link, "pc_url": botcard.SidebarURL(link)}
	option := map[string]any{"multi_url": links}
	if !rewriteCardNodeLinks(option, base, func() string { return token }) {
		t.Fatal("legacy multi_url was not rewritten")
	}
	want := link + "#token=" + token
	if got := links["url"]; got != want {
		t.Errorf("legacy multi_url url = %q, want %q", got, want)
	}
	if got, want := links["pc_url"], botcard.SidebarURL(want); got != want {
		t.Errorf("legacy multi_url pc_url = %q, want %q", got, want)
	}
}

func TestFeishuDMCardFallsBackWhenHubLacksViewLink(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	w.h.cfg.PublicURL = "https://hub.example.test"
	w.h.opts.Hub = &viewLinkStubHub{next: w.h.opts.Hub, err: errors.New("hub: no method auth.view_link")}

	card := botcard.NewCard("Notice", botcard.Blue, "Notice").
		Buttons(botcard.PageBtn("打开会话", "https://hub.example.test/persona/c2"))
	before := w.api.total()
	_ = w.feishu(t, assistantwire.FeishuPost, map[string]any{"card": card.JSON()})
	calls := w.api.since(before)
	if !strings.Contains(calls, "https://hub.example.test/persona/c2") {
		t.Fatalf("fallback card missing original link: %s", calls)
	}
	if strings.Contains(calls, "#token=") {
		t.Fatalf("fallback card should not add empty token: %s", calls)
	}
}
