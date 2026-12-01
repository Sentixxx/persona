package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A card names where an item came from in words: a connector's label for it, else its source's name (a subscription's
// one row has no label, #5671), never the source's id.
func TestWorkbenchSourceIsAName(t *testing.T) {
	for _, c := range []struct {
		it   assistantwire.WorkbenchItem
		want string
	}{
		{assistantwire.WorkbenchItem{Source: "github", AccountName: "GitHub", Connector: true, ConnectorLabel: "Review requested"}, "Review requested"},
		{assistantwire.WorkbenchItem{Source: "sub_example", AccountName: "Example group", Connector: true}, "Example group"},
		{assistantwire.WorkbenchItem{Source: "sub_example", Connector: true}, "sub_example"},
	} {
		if got := wbSource(i18n.En, c.it); got != c.want {
			t.Errorf("%+v: %q, want %q", c.it, got, c.want)
		}
	}
}

// Sending a draft goes out under the owner's name: its button asks first in Feishu's dialog, Redraft does not.
func TestDraftCardSendAsksFirst(t *testing.T) {
	s := newTestService(t, newFakeHub())
	it := assistantwire.WorkbenchItem{ID: "i1", Source: "lark", Title: "项目群", Sender: "张三", Preview: "明天能发吗？"}
	js := s.sink().s.draftCard(context.Background(), it, "可以，明早发。", nil, "").JSON()
	if n := strings.Count(js, `"confirm":`); n != 1 || !strings.Contains(js, `"op":"send"`) || !strings.Contains(js, `"op":"redraft"`) {
		t.Fatalf("the draft card asks first %d times: %s", n, js)
	}
}

// Home card companion bot links must render as real open_url buttons (never inside the callback nav overflow menu),
// and inboxCard's mute overflow menu stays strictly callback-only.
func TestHomeCardCompanionsAndInboxCardNoDeadOverflowLinks(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	s.sink().s.book(ctx, func(b chatBook) {
		b.SetCompanions([]CompanionBot{
			{Kind: CompanionInbox, Name: "Inbox", AppID: "cli_inboxbot01"},
			{Kind: CompanionNotify, Name: "Notices", AppID: "cli_noticebot1"},
			{Kind: CompanionNotify, Name: "Digest", AppID: "cli_digestbot2"},
		})
	})
	features := assistantwire.FeishuFeatures{Main: true, Agents: true, Workbench: true}
	home, _, _ := s.sink().s.homeCard(ctx, features)
	homeJS := home.JSON()
	if err := botcard.ValidateOverflowActions(homeJS); err != nil {
		t.Fatalf("homeCard failed overflow invariant: %v\n%s", err, homeJS)
	}
	if strings.Contains(homeJS, `"multi_url"`) || strings.Contains(homeJS, `"_open"`) {
		t.Fatalf("homeCard contains dead overflow link payload:\n%s", homeJS)
	}
	// Verify all three companion bots render as real open_url buttons.
	var doc map[string]any
	if err := json.Unmarshal([]byte(homeJS), &doc); err != nil {
		t.Fatal(err)
	}
	openURLs := map[string]bool{}
	var walk func(any)
	walk = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			if v["tag"] == "button" {
				if behs, ok := v["behaviors"].([]any); ok {
					for _, raw := range behs {
						if b, ok := raw.(map[string]any); ok && b["type"] == "open_url" {
							if u, _ := b["default_url"].(string); u != "" {
								openURLs[u] = true
							}
						}
					}
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	for _, appID := range []string{"cli_inboxbot01", "cli_noticebot1", "cli_digestbot2"} {
		found := false
		for u := range openURLs {
			if strings.Contains(u, "appId="+appID) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("homeCard missing open_url button for %s; got open_url targets %v\n%s", appID, openURLs, homeJS)
		}
	}

	// Inbox card mute overflow stays callback-only with zero URL options.
	s.wb().inbox = []assistantwire.WorkbenchItem{
		{
			ID:     "ib_1",
			Source: "lark",
			Sender: "Alice",
			Title:  "Project chat",
			Tier:   tierAction,
			Lark:   true,
			Mutes:  []assistantwire.WorkbenchMute{{Tag: "sender", Value: "u1", Name: "Alice"}},
		},
	}
	inbox, _ := s.sink().s.inboxCard(ctx)
	inboxJS := inbox.JSON()
	if err := botcard.ValidateOverflowActions(inboxJS); err != nil {
		t.Fatalf("inboxCard failed overflow invariant: %v\n%s", err, inboxJS)
	}
	if !strings.Contains(inboxJS, `"tag":"overflow"`) || !strings.Contains(inboxJS, `op=mute`) {
		t.Fatalf("inboxCard missing callback mute overflow:\n%s", inboxJS)
	}
}
