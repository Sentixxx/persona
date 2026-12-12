package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Trying triage on a dry run's items (#5278): each is asked about as the Inbox would be handed it, under its rules
// and its kind's words, at most three; nothing becomes an item or is written.
func TestInboxTriagePreviewKeepsNothing(t *testing.T) {
	h := newInboxHub(t)
	model, client := newTriageModel(t, "ok", `{"tier":"noise","summary":"A newsletter","reason":"bulk"}`)
	h.in.setModel(client)
	thing := func(title string) connector.InboxThing {
		return connector.InboxThing{Thread: "sub:x:" + title, Kind: "sub_notice", Title: title, Context: title + "\nnews@example.com · 11-12 09:00",
			At: time.Now(), Last: title, Rules: "Newsletters are noise"}
	}
	v := h.InboxTriagePreview(context.Background(), assistantwire.InboxTriagePreview{Name: "News",
		Kinds:  map[string]string{"sub_notice": "A notice from the News subscription"},
		Things: []connector.InboxThing{thing("one"), thing("two"), thing("three"), thing("four")}})
	if len(v) != 3 || v[0].Tier != "noise" || v[0].Summary != "A newsletter" || v[2].Reason != "bulk" {
		t.Fatalf("verdicts: %+v", v)
	}
	calls := model.asked()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	for _, c := range calls {
		if !strings.Contains(c.System, "Newsletters are noise") || !strings.Contains(c.User, "A notice from the News subscription") {
			t.Errorf("asked without its rules or its kind's words: %+v", c)
		}
	}
	h.inbox.mu.Lock()
	n := len(h.inbox.items)
	h.inbox.mu.Unlock()
	h.st.imu.Lock()
	stored := len(h.st.rows)
	h.st.imu.Unlock()
	if n != 0 || stored != 0 {
		t.Errorf("a preview left %d items, %d stored", n, stored)
	}
	model.mode.Store("quota")
	if v := h.InboxTriagePreview(context.Background(), assistantwire.InboxTriagePreview{Things: []connector.InboxThing{thing("x")}}); len(v) != 1 ||
		v[0].Tier != "" || v[0].State != triagePaused || v[0].Why == "" {
		t.Errorf("a model out of quota says why: %+v", v)
	}
}

// The Inbox Sources pages read a source's mutes and unmute one through the bus, as the Muted list does.
func TestInboxSourceMutes(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	m, _, err := h.addMute(ctx, InboxMute{Source: "mail", Tag: connector.TagSender, Value: "shop@example.com", Name: "Shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.addMute(ctx, InboxMute{Source: "github", Tag: connector.TagRepo, Value: "example/site", Name: "example/site"}); err != nil {
		t.Fatal(err)
	}
	mail, err := h.InboxSourceMutes(ctx, "mail")
	if err != nil || len(mail) != 1 || mail[0].ID != m.ID || mail[0].Name != "Shop" {
		t.Fatalf("mail's mutes: %+v %v", mail, err)
	}
	if all, _ := h.InboxSourceMutes(ctx, ""); len(all) != 2 {
		t.Errorf("every source's: %+v", all)
	}
	if err := h.InboxUnmute(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if mail, _ := h.InboxSourceMutes(ctx, "mail"); len(mail) != 0 {
		t.Errorf("unmuted, still: %+v", mail)
	}
}

// #25957: a non-larkcli connector chat (the larkx connector) bundles the earlier
// conversation in Context while Preview is only the newest message. Triage must
// put that newest message under the prompt's Latest boundary (with its sender)
// so the model does not latch onto an older @owner line in the history.
func TestConnectorChatTriageSeparatesLatestFromStaleHistory(t *testing.T) {
	const staleHistory = "Example owner (@我): can you check the deploy filter from yesterday?\n" +
		"Example owner: I already merged it.\n" +
		"Teammate: thanks, that old thread is resolved."
	const newest = "pushed the branch name fix/25957, can someone review it?"

	h := newInboxHub(t)
	h.f.hello.Owner, h.f.hello.Locale = "Example owner", "zh-Hans"
	now := time.Now()
	thing := connector.InboxThing{
		Thread: "larkx:chat:oc_group_example", Kind: KindGroup, Title: "Oncall group",
		Sender: "Teammate", Preview: newest,
		Context: staleHistory + "\nTeammate: " + newest,
		At:      now, Last: "om_new_25957", CanReply: true,
	}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, now)
	it := openItems(h)[0]
	h.Service.inbox.mu.Unlock()

	model, calls := captureModel(t, `{"tier":"action","summary":"Teammate asks for a branch review","reason":"newest group message requests review"}`)
	h.in.model = model
	if !h.Service.triageOne(context.Background(), it) {
		t.Fatal("triage did not settle the item")
	}
	call := onlyCall(t, calls())
	user := call.User

	latestWant := "本次新消息：Teammate: " + newest
	if !strings.Contains(user, latestWant) {
		t.Fatalf("the newest connector message with sender is not under the Latest boundary:\n%s", user)
	}
	contextLabel := "会话上下文（含较早消息）："
	latestIdx := strings.Index(user, latestWant)
	contextIdx := strings.Index(user, contextLabel)
	if latestIdx < 0 || contextIdx < 0 || latestIdx > contextIdx {
		t.Fatalf("Latest boundary must precede the Context block:\n%s", user)
	}
	// The stale @owner line survives only inside the Context section, after the label.
	contextPart := user[contextIdx:]
	if !strings.Contains(contextPart, "can you check the deploy filter from yesterday?") {
		t.Fatalf("older history must remain in the Context block:\n%s", contextPart)
	}
	if strings.Contains(user[:contextIdx], "deploy filter from yesterday") {
		t.Fatalf("stale history leaked into the Latest/type section:\n%s", user[:contextIdx])
	}
	if it.Tier != TierAction || it.TriagedAt != "om_new_25957" {
		t.Fatalf("verdict not saved for the newest message: tier=%q rev=%q", it.Tier, it.TriagedAt)
	}
}

// The same boundary applies to larkx direct mentions and DMs, while bot items
// (no conversational history boundary) and the larkcli-specific DM path keep
// their existing rendering.
func TestConnectorChatLatestEligibility(t *testing.T) {
	h := newInboxHub(t)
	for _, tc := range []struct {
		name, source, kind, context, sender, preview string
		wantLatest                                   bool
		wantPrefix                                   string
	}{
		{"larkx group", "larkx", KindGroup, "old line\nnew line", "Teammate", "new", true, "Teammate: new"},
		{"larkx mention", "larkx", KindMention, "old @owner", "Teammate", "@owner look", true, "Teammate: @owner look"},
		{"larkx dm", "larkx", KindDM, "history", "Peer", "hello", true, "Peer: hello"},
		{"larkx bot", "larkx", KindBot, "bot history", "Bot", "notification", false, ""},
		{"larkx group without context", "larkx", KindGroup, "", "Teammate", "solo", false, ""},
		{"larkcli dm keeps raw preview", "larkcli", KindDM, "history", "Peer", "raw newest", true, "raw newest"},
		{"larkcli group stays flat", "larkcli", KindMention, "history", "Peer", "group newest", false, ""},
		{"imessage dm", "imessage", KindDM, "history", "", "newest preview", true, "newest preview"},
		{"gateway dm without connector", "", KindDM, "history", "", "newest", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &InboxItem{Source: tc.source, Kind: tc.kind, Preview: tc.preview, Context: tc.context, Sender: tc.sender}
			if tc.source != "" || tc.kind != "" {
				it.Connector = &InboxConnector{}
			}
			if tc.source == "" {
				it.Connector = nil
			}
			got := prompts.RenderInboxItem(h.Service.inbox.triagePromptItem(it, ""))
			hasLatest := strings.Contains(got, "本次新消息：")
			if hasLatest != tc.wantLatest {
				t.Fatalf("Latest boundary presence = %v, want %v\nrendered:\n%s", hasLatest, tc.wantLatest, got)
			}
			if tc.wantLatest && tc.wantPrefix != "" && !strings.Contains(got, "本次新消息："+tc.wantPrefix) {
				t.Fatalf("Latest line missing %q:\n%s", tc.wantPrefix, got)
			}
		})
	}
}
