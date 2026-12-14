package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// The wrappers' target adds chat_id / in_thread to feishu.post and feishu.text only when set: the usual calls carry
// exactly the fields they always did.
func TestFeishuTargetParams(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	var notes []map[string]any
	f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		notes = append(notes, m)
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	ctx := context.Background()
	card := botcard.NewCard("t", "green", "a").Markdown("target card")

	if _, err := s.botPost(ctx, "om_1", card, "fb"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.botPostTo(ctx, feishuTarget{ChatID: "oc_test", InThread: true}, "om_2", card, "fb", ""); err != nil {
		t.Fatal(err)
	}
	s.botNote(ctx, "om_3", "plain note")
	s.botNoteTo(ctx, feishuTarget{InThread: true}, "om_4", "thread note")

	for i, want := range []map[string]any{{"reply_to": "om_1"}, {"reply_to": "om_2", "chat_id": "oc_test", "in_thread": true}} {
		got := (*posts)[i]
		for _, k := range []string{"chat_id", "in_thread"} {
			if got[k] != want[k] {
				t.Errorf("post %d %s = %v, want %v", i, k, got[k], want[k])
			}
		}
	}
	if _, has := notes[0]["chat_id"]; has || notes[0]["in_thread"] != nil {
		t.Errorf("a plain note carries target fields: %v", notes[0])
	}
	if _, has := notes[1]["chat_id"]; has || notes[1]["in_thread"] != true {
		t.Errorf("a thread note: %v", notes[1])
	}
}

func TestFeishuLeaderResolvesProjectRuntime(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	hub := newFakeHub().withMachine()
	hub.treeLifecycle = true
	store := &memStore{}
	service := New(Options{Hub: hub, Store: func() Store { return store }, Logf: testLogf(t)})
	setSettings(t, service, func(settings *Settings) {
		settings.MachineID, settings.MainMachineID, settings.Main = "server", "server", "main-chat"
	})
	target := botTarget{Kind: assistantwire.ChatLeader, Project: "work"}
	if target.Agent() || botAllowed(i18n.En, FeishuFeatures{}, target) != nil {
		t.Fatal("the primary bot's switches blocked a leader")
	}
	if _, err := service.resolveBotTarget(ctx, target); err == nil {
		t.Fatal("a missing project resolved")
	}
	var record assistantwire.ProjectRecord
	projectTreeRequest(t, service, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &record)
	resolved, err := service.resolveBotTarget(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	key := projects.ProjectNodeKey(record.NodeKey)
	node, err := service.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || node == nil || node.ResumeHandle == "" || resolved.machine != sessiontree.RuntimeMachine(*node) ||
		resolved.session.SessionID != node.ResumeHandle || resolved.label != "Work" || resolved.isNew || resolved.main {
		t.Fatalf("expected the activated project conversation, got %+v, node %+v, %v", resolved, node, err)
	}
	projectTreeRequest(t, service, http.MethodPost, "/api/v1/projects/work/archive", `{"revision":1}`, 200, &record)
	if _, err := service.resolveBotTarget(ctx, target); err == nil {
		t.Fatal("an archived project resolved")
	}
}

func TestFeishuLeaderResolvesUnsorted(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	hub := newFakeHub().withMachine()
	hub.setSessions("server", proto.Session{SessionID: "lead-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	store := &memStore{}
	if err := store.PutSetting(ctx, directionsKey, map[string]*direction{
		"general": {Name: "General", MachineID: "server", SessionID: "lead-chat", By: directionByUser},
	}); err != nil {
		t.Fatal(err)
	}
	service := New(Options{Hub: hub, Store: func() Store { return store }})
	setSettings(t, service, func(settings *Settings) {
		settings.Main, settings.MachineID, settings.Leaders = "main-chat", "server", []string{"general"}
	})
	if _, err := service.SetSessionRoutingConfig(ctx, projects.SessionRoutingConfig{Enabled: true, GeneralMasterID: "general"}); err != nil {
		t.Fatal(err)
	}
	resolved, err := service.resolveBotTarget(ctx, botTarget{Kind: assistantwire.ChatLeader, Project: "unsorted"})
	if err != nil || resolved.machine != "server" || resolved.session.SessionID != "lead-chat" || resolved.label != "General" {
		t.Fatalf("expected the general manager, got %+v, %v", resolved, err)
	}
}

func TestFeishuLeaderRunsStayWithTheirBot(t *testing.T) {
	book := &channelsBook{}
	run := func(id string) *channel.Run {
		return &channel.Run{ID: id, Channel: channel.Feishu, MachineID: "server", SessionID: "shared",
			Ext: map[string]string{"bot": id, "chat": "group"}}
	}
	book.st.Runs = []*channel.Run{run("first")}
	kept, folded := book.foldChannelRun(run("second"))
	if len(kept) != 2 || len(folded) != 0 {
		t.Fatal("messages from two apps were folded together")
	}
	params := targetParams(feishuTarget{Bot: "second", ChatID: "group"}, map[string]any{})
	if params["bot"] != "second" || params["chat_id"] != "group" {
		t.Fatalf("missing app routing: %v", params)
	}
}

func TestFeishuLeaderOneDestinationPerSession(t *testing.T) {
	ctx := i18n.With(t.Context(), i18n.En)
	hub := newFakeHub().withMachine()
	store := &memStore{}
	service := New(Options{Hub: hub, Store: func() Store { return store }})
	target := resolvedTarget{machine: "server", session: proto.Session{SessionID: "shared"}}
	t.Cleanup(func() {
		service.chans.mu.Lock()
		service.chans.st.Runs = nil
		service.chans.mu.Unlock()
	})
	start := func(id, bot, chat, thread, read string) error {
		dest := botTarget{Kind: targetPersona}
		if bot != "" {
			dest = botTarget{Kind: assistantwire.ChatLeader, Project: "work"}
		}
		return service.startBotRun(ctx, target, dest, id, "hello", nil, "", "",
			map[string]string{"bot": bot, "chat": chat, "thread": thread, assistantwire.FeishuReadChatKey: read})
	}
	busy := func(err error) {
		t.Helper()
		if err == nil || err.Error() != i18n.T(i18n.En, "assistant-feishu.leader_busy") {
			t.Errorf("expected the busy notice, got %v", err)
		}
	}
	hub.readHooks.before = func(read int) {
		if read == 1 {
			busy(start("during", "second", "private", "", ""))
		}
	}
	if err := start("one", "first", "private", "", ""); err != nil {
		t.Fatal(err)
	}
	busy(start("group", "first", "group", "", ""))
	busy(start("app", "second", "private", "", ""))
	busy(start("primary", "", "private", "", ""))
	busy(start("thread", "first", "private", "topic", ""))
	busy(start("read", "first", "private", "", "group"))
	if err := start("two", "first", "private", "", ""); err != nil {
		t.Fatal(err)
	}
	runs := service.channelRuns(channel.Feishu)
	if len(sentOnce(hub)) != 2 || len(runs) != 1 || len(runs[0].Folded) != 1 || runs[0].Folded[0].ReplyTo != "one" {
		t.Fatalf("expected only the two private messages to fold, got %v", sentOnce(hub))
	}
	service.chans.mu.Lock()
	service.chans.st.Runs[0].Recalled = true
	service.chans.mu.Unlock()
	if err := start("dm", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	busy(start("extra", "first", "private", "", ""))
	if err := start("topic", "", "group", "topic", ""); err != nil || len(sentOnce(hub)) != 4 {
		t.Fatalf("primary routing changed: %v, %v", sentOnce(hub), err)
	}
}
