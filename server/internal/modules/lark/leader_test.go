package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFeishuLeaderMessageIgnoresPrimaryRouting(t *testing.T) {
	hub := newFakeHub()
	service := newTestService(t, hub)
	current := botTarget{Kind: targetAgent, MachineID: "other", SessionID: "current"}
	state := botState{Current: current, Threads: map[string]*botThread{"old": {Target: current}}, Seen: []string{"message"}}
	if err := service.PutSetting(t.Context(), botStateKey, state); err != nil {
		t.Fatal(err)
	}
	service.ch().hello.Locale = "en"
	service.ch().resolve = func(target assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
		return assistantwire.ChatResolved{Machine: "leader", Session: proto.Session{SessionID: "active"}}, nil
	}
	message := FeishuMessage{Bot: "fb_0123456789ab", Project: "work", Event: json.RawMessage(`{
		"sender":{"sender_type":"user","sender_id":{"open_id":"owner"}},
		"message":{"message_id":"message","chat_id":"group","chat_type":"group","parent_id":"old",
		"message_type":"text","content":"{\"text\":\"/new keep this text\"}"}}`)}
	for range 2 {
		if err := service.layer.Message(t.Context(), message); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.layer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	started := service.ch().started
	if len(started) != 1 {
		t.Fatalf("started %d runs", len(started))
	}
	run := started[0]
	if run.t != (botTarget{Kind: assistantwire.ChatLeader, Project: "work"}) || run.ext["bot"] != message.Bot ||
		run.ext["chat"] != "group" || run.ext["reply_to"] != "message" || !strings.Contains(run.text, "group topic") ||
		!strings.Contains(run.text, "/new keep this text") {
		t.Fatalf("unexpected request %+v", run)
	}
	var saved botState
	if _, err := service.Setting(ctx, botStateKey, &saved); err != nil || saved.Current != current || len(saved.Threads) != 1 ||
		saved.Threads["old"] == nil || saved.Threads["old"].Target != current || len(saved.Seen) != 2 {
		t.Fatalf("primary routing changed: %+v, %v", saved, err)
	}
	if len(hub.appParams(AppFeishu, FeishuStatusGet)) != 0 || len(hub.appParams(AppFeishu, FeishuMessages)) != 0 {
		t.Fatal("leader read primary settings or group history")
	}
	if calls := hub.appParams(AppFeishu, FeishuReact); len(calls) != 1 || calls[0]["bot"] != message.Bot {
		t.Fatalf("reaction went to the wrong bot: %v", calls)
	}
}

func TestFeishuLeaderProgressAndAnswerUseSameBot(t *testing.T) {
	service, _, _ := cotHub(t, false)
	hub := service.hub.(*fakeHub)
	run, _ := cotRun(service)
	run.Ext = map[string]string{"bot": "extra", "chat": "group", "group": "1", "reply_to": run.ReplyTo, "reaction": "receipt"}
	hub.answerApp(AppFeishu, assistantwire.FeishuCardCreate, func(json.RawMessage) (any, error) {
		return map[string]string{"card_id": "card"}, nil
	})
	topicCotProgress(t, service, run, time.Second, []string{"checking"}, "first")
	topicCotProgress(t, service, run, 2*time.Second, []string{"checking"}, "second")
	finishTopicCot(t, service, run, &channel.Result{Answer: "The operation failed", End: channel.EndError})
	for _, method := range []string{FeishuReact, FeishuUnreact, FeishuPost, FeishuUpdateCard, FeishuCotCreate, FeishuCotAppend,
		FeishuCotComplete, assistantwire.FeishuCardCreate, assistantwire.FeishuCardStream, assistantwire.FeishuCardSettings} {
		calls := hub.appParams(AppFeishu, method)
		if len(calls) == 0 {
			t.Errorf("missing %s", method)
		}
		for _, params := range calls {
			if params["bot"] != "extra" || params["chat_id"] != "group" {
				t.Errorf("wrong destination for %s: %v", method, params)
			}
			if (method == FeishuPost || method == FeishuCotCreate) && params["reply_to"] != run.ReplyTo {
				t.Errorf("wrong reply parent for %s: %v", method, params)
			}
		}
	}
	if len(hub.appParams(AppFeishu, FeishuStatusGet)) != 0 {
		t.Fatal("the reply depended on the primary bot")
	}
}

func TestFeishuLeaderMediaAndFailureStayInChat(t *testing.T) {
	hub := newFakeHub()
	service := newTestService(t, hub)
	service.ch().resolve = func(target assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
		return assistantwire.ChatResolved{Machine: "leader", Session: proto.Session{SessionID: "active"}}, nil
	}
	hub.answerApp(AppFeishu, FeishuResource, func(json.RawMessage) (any, error) {
		return map[string]any{"mime": "image/png", "data": []byte("image")}, nil
	})
	hub.answerApp(AppFeishu, FeishuSave, func(json.RawMessage) (any, error) {
		return map[string]string{"path": "work/document.txt"}, nil
	})
	for _, item := range []struct{ kind, body string }{
		{"image", `{"image_key":"photo"}`},
		{"file", `{"file_key":"document","file_name":"document.txt"}`},
		{"text", `{"text":""}`},
	} {
		event, _ := json.Marshal(map[string]any{
			"sender": map[string]string{"sender_type": "user"},
			"message": map[string]string{"message_id": item.kind, "chat_id": "private", "chat_type": "p2p",
				"message_type": item.kind, "content": item.body},
		})
		if err := service.layer.Message(t.Context(), FeishuMessage{Bot: "extra", Project: "unsorted", Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.layer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	started := service.ch().started
	if len(started) != 2 || len(started[0].images) != 1 || !strings.Contains(started[1].text, "work/document.txt") {
		t.Fatalf("unexpected attachment handoff: %+v", started)
	}
	for _, method := range []string{FeishuResource, FeishuSave, FeishuText} {
		calls := hub.appParams(AppFeishu, method)
		if len(calls) != 1 || calls[0]["bot"] != "extra" || calls[0]["chat_id"] != "private" {
			t.Errorf("wrong media or failure destination for %s: %v", method, calls)
		}
	}
}
