package lark

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type leaderTestHost struct{ *Service }

type leaderStateHost struct {
	*Service
	failed chan struct{}
	ready  chan struct{}
}

func (host *leaderStateHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == botStateKey && host.failed != nil {
		close(host.failed)
		host.failed = nil
		<-host.ready
		return false, context.DeadlineExceeded
	}
	return host.Service.Setting(ctx, key, out)
}

func TestFeishuLeaderPrimaryPairingAfterTimeout(t *testing.T) {
	for range 20 {
		hub, _ := feishuHub("next", time.Unix(200, 0))
		service := newTestService(t, hub)
		failed := make(chan struct{})
		host := &leaderStateHost{Service: service, failed: failed, ready: make(chan struct{})}
		service.layer = New(host)
		previous := "owner@100"
		state := botState{Pairing: &previous, Current: botTarget{Kind: targetPersona, MachineID: "server", SessionID: "old"}}
		if err := service.PutSetting(t.Context(), botStateKey, state); err != nil {
			t.Fatal(err)
		}
		chat := service.chat()
		book := chat.fbot()
		loaded := make(chan struct{})
		go func() {
			defer close(loaded)
			<-failed
			close(host.ready)
			for !book.mu.TryLock() {
				runtime.Gosched()
			}
			chat.loadBotLocked(t.Context())
			book.mu.Unlock()
		}()
		message := FeishuMessage{Event: json.RawMessage(`{"sender":{"sender_type":"user","sender_id":{"open_id":"next"}},
			"message":{"message_id":"first","chat_id":"dm","chat_type":"p2p","message_type":"text","content":"{\"text\":\"hello\"}"}}`)}
		err := service.layer.Message(t.Context(), message)
		<-loaded
		if waitErr := service.layer.Wait(t.Context()); waitErr != nil {
			t.Fatal(waitErr)
		}
		var retry *rpc.Error
		if !errors.As(err, &retry) || retry.Code != CodeTryAgain || len(service.ch().started) != 0 ||
			!book.loaded || book.st.Current != state.Current || len(book.st.Seen) != 0 {
			t.Fatalf("first message used unchecked state: err=%v, current=%+v, seen=%v", err, book.st.Current, book.st.Seen)
		}
		if err := service.layer.Message(t.Context(), message); err != nil {
			t.Fatal(err)
		}
		if err := service.layer.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if started := service.ch().started; len(started) != 1 || started[0].t.Kind != targetMain || service.ch().forgot != 1 {
			t.Fatal("redelivery did not reset the old pairing before routing")
		}
	}
}

func (host leaderTestHost) RunProgress(run *channel.Run) assistantwire.RunProgress {
	return assistantwire.RunProgress{Target: botTarget{Kind: targetPersona, MachineID: run.MachineID, SessionID: run.SessionID}}
}

func (host leaderTestHost) StartRun(ctx context.Context, _ assistantwire.ChatResolved, _ botTarget, _, _ string, _ []proto.Image, _, _ string, _ map[string]string) error {
	return errors.New(i18n.T(host.Lang(ctx), "assistant-feishu.leader_busy"))
}

func TestFeishuLeaderBusyNoticeInOriginalGroup(t *testing.T) {
	hub := newFakeHub()
	service := newTestService(t, hub)
	layer := New(leaderTestHost{service})
	event := json.RawMessage(`{"sender":{"sender_type":"user"},"message":{"message_id":"question","chat_id":"group",
		"chat_type":"group","message_type":"text","content":"{\"text\":\"hello\"}"}}`)
	if err := layer.Message(t.Context(), FeishuMessage{Bot: "extra", Grant: "binding", Project: "work", Event: event}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := layer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	notes := hub.appParams(AppFeishu, FeishuText)
	message := i18n.T(service.Lang(ctx), "assistant-feishu.leader_busy")
	if len(notes) != 1 || notes[0]["bot"] != "extra" || notes[0]["grant"] != "binding" || notes[0]["chat_id"] != "group" ||
		notes[0]["reply_to"] != "question" || notes[0]["in_thread"] != true ||
		!strings.Contains(notes[0]["text"].(string), message) || message == "assistant-feishu.leader_busy" {
		t.Fatalf("missing localized notice under the group message: %v", notes)
	}
}

func TestFeishuLeaderQueuedReceiptRequired(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{"revoked", &rpc.Error{Code: assistantwire.CodeChatDenied}, 0},
		{"lookup", &rpc.Error{Code: assistantwire.CodeTryAgain}, 1},
		{"reaction", errors.New("reaction unavailable"), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkLeaderReceipt(t, test.err, test.want)
		})
	}
}

func checkLeaderReceipt(t *testing.T, failure error, want int) {
	t.Helper()
	hub := newFakeHub()
	service := newTestService(t, hub)
	previous := make(chan struct{})
	service.chat().fbot().extraLines = map[string]chan struct{}{"extra": previous}
	event := json.RawMessage(`{"sender":{"sender_type":"user"},"message":{"message_id":"queued","chat_id":"dm",
		"chat_type":"p2p","message_type":"text","content":"{\"text\":\"hello\"}"}}`)
	if err := service.layer.Message(t.Context(), FeishuMessage{Bot: "extra", Grant: "binding", Project: "work", Event: event}); err != nil {
		t.Fatal(err)
	}
	hub.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) {
		return nil, failure
	})
	close(previous)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.layer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls := hub.appParams(AppFeishu, FeishuReact); len(calls) != 1 || calls[0]["bot"] != "extra" || calls[0]["grant"] != "binding" || calls[0]["message_id"] != "queued" {
		t.Fatalf("missing receipt check after queue: %v", calls)
	}
	if len(service.ch().started) != want || len(hub.appParams(AppFeishu, FeishuText)) != 0 {
		t.Fatalf("got %d runs, want %d without a notice", len(service.ch().started), want)
	}
	var primary botcard.MessageEvent
	primary.Message.MessageID = "primary"
	if err := service.chat().botSend(ctx, &primary, botcard.Content{Text: "hello"}, botTarget{Kind: targetMain}); err != nil ||
		len(service.ch().started) != want+1 || service.ch().started[want].messageID != "primary" {
		t.Fatalf("a receipt failure blocked the primary bot: %v", err)
	}
}

func TestFeishuLeaderRetryAnswerAfterLookup(t *testing.T) {
	hub := newFakeHub()
	service := newTestService(t, hub)
	run, progress := cotRun(service)
	run.Ext = map[string]string{"bot": "extra", "grant": "binding", "chat": "dm"}
	attempts := 0
	hub.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		attempts++
		if attempts == 1 {
			return nil, &rpc.Error{Code: assistantwire.CodeTryAgain, Message: "message lookup unavailable"}
		}
		return map[string]string{"message_id": "answer"}, nil
	})
	result := &channel.Result{Answer: "Recovered", End: channel.EndDone}
	service.finishChannelRun(run, result)
	if attempts != 1 || len(service.chans.st.Runs) != 1 || service.chans.live[run.ID] != progress || progress.failing.IsZero() ||
		len(hub.appParams(AppFeishu, FeishuReact)) != 0 || len(hub.appParams(AppFeishu, FeishuText)) != 0 {
		t.Fatal("a temporary lookup failure ended the run or reported a missing answer")
	}
	service.finishChannelRun(run, result)
	posts := hub.appParams(AppFeishu, FeishuPost)
	if len(posts) != 2 || posts[1]["reply_to"] != run.ReplyTo || posts[1]["grant"] != "binding" ||
		!strings.Contains(posts[1]["card"].(string), result.Answer) || len(service.chans.st.Runs) != 0 || !progress.finished {
		t.Fatalf("answer did not recover on retry: %v", posts)
	}
}

func TestFeishuLeaderProgressHidesStopTarget(t *testing.T) {
	for _, bot := range []string{"extra", ""} {
		service, posts, _ := cotHub(t, false)
		run, _ := cotRun(service)
		run.MachineID, run.SessionID = "private-machine", "private-session"
		if bot != "" {
			run.Ext = map[string]string{"bot": bot, "chat": "dm"}
		}
		layer := New(leaderTestHost{service})
		layer.TurnProgress(t.Context(), run, time.Second, nil, "working")
		if len(*posts) != 1 {
			t.Fatalf("missing progress card for bot %q", bot)
		}
		card := (*posts)[0]["card"].(string)
		for _, field := range []string{`"stop"`, run.MachineID, run.SessionID} {
			if strings.Contains(card, field) != (bot == "") {
				t.Errorf("unexpected stop target %q for bot %q", field, bot)
			}
		}
	}
}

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
	var message FeishuMessage
	if err := json.Unmarshal([]byte(`{"bot":"fb_0123456789ab","project":"work","grant":"0123456789abcdef","event":{
		"sender":{"sender_type":"user","sender_id":{"open_id":"owner"}},
		"message":{"message_id":"message","chat_id":"group","chat_type":"group","parent_id":"old",
		"message_type":"text","content":"{\"text\":\"/new keep this text\"}"}}}`), &message); err != nil {
		t.Fatal(err)
	}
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
		run.ext["grant"] != "0123456789abcdef" || run.ext["chat"] != "group" || run.ext["reply_to"] != "message" || !strings.Contains(run.text, "group topic") ||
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
	if calls := hub.appParams(AppFeishu, FeishuReact); len(calls) != 1 || calls[0]["bot"] != message.Bot || calls[0]["grant"] != "0123456789abcdef" {
		t.Fatalf("reaction went to the wrong bot: %v", calls)
	}
}

func TestFeishuLeaderGroupThreads(t *testing.T) {
	hub := newFakeHub()
	service := newTestService(t, hub)
	service.ch().resolve = func(assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
		return assistantwire.ChatResolved{Machine: "leader", Session: proto.Session{SessionID: "active"}}, nil
	}
	messages := []struct{ id, chat, thread, root, want string }{
		{"first", "group", "topic-a", "root-a", "topic-a"},
		{"second", "group", "topic-b", "root-b", "topic-b"},
		{"third", "group", "", "root-c", "root-c"},
		{"fourth", "group", "", "", "fourth"},
		{"direct", "p2p", "ignored", "ignored", ""},
	}
	for _, message := range messages {
		event, _ := json.Marshal(map[string]any{
			"sender": map[string]string{"sender_type": "user"},
			"message": map[string]string{"message_id": message.id, "chat_id": message.chat, "chat_type": message.chat,
				"thread_id": message.thread, "root_id": message.root, "message_type": "text", "content": `{"text":"hello"}`},
		})
		if err := service.layer.Message(t.Context(), FeishuMessage{Bot: "extra", Grant: "binding", Project: "work", Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.layer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	started := service.ch().started
	if len(started) != len(messages) {
		t.Fatalf("started %d runs", len(started))
	}
	for index, request := range started {
		if request.ext["thread"] != messages[index].want {
			t.Errorf("wrong topic for %s: %v", request.messageID, request.ext)
		}
		service.startChannelRun(&channel.Run{ID: request.messageID, Channel: channel.Feishu, MachineID: request.rt.Machine,
			SessionID: request.rt.Session.SessionID, ReplyTo: request.messageID, Ext: request.ext, Started: time.Now()})
	}
	if len(service.chans.st.Runs) != len(messages) {
		t.Fatalf("different topics folded into %d runs", len(service.chans.st.Runs))
	}
	for _, run := range service.chans.st.Runs {
		if len(run.Folded) != 0 {
			t.Fatalf("unexpected fold: %v", run.Folded)
		}
	}
	for len(service.chans.st.Runs) > 0 {
		run := service.chans.st.Runs[0]
		service.finishChannelRun(run, &channel.Result{Answer: "Answer to " + run.ReplyTo, End: channel.EndDone})
		if service.chans.live[run.ID] != nil {
			t.Fatalf("run %s did not finish", run.ID)
		}
	}
	posts := hub.appParams(AppFeishu, FeishuPost)
	if len(posts) != len(messages) {
		t.Fatalf("got %d answers", len(posts))
	}
	for index, post := range posts {
		message := messages[index]
		if post["chat_id"] != message.chat || post["reply_to"] != message.id || (post["in_thread"] == true) != (message.want != "") ||
			!strings.Contains(post["card"].(string), "Answer to "+message.id) {
			t.Errorf("misrouted answer to %s: %v", message.id, post)
		}
	}
}

func TestFeishuLeaderProgressAndAnswerUseSameBot(t *testing.T) {
	service, _, _ := cotHub(t, false)
	hub := service.hub.(*fakeHub)
	run, _ := cotRun(service)
	run.Ext = map[string]string{"bot": "extra", "grant": "binding", "chat": "group", "group": "1", "reply_to": run.ReplyTo, "reaction": "receipt"}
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
			if params["bot"] != "extra" || params["grant"] != "binding" || params["chat_id"] != "group" {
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
		if err := service.layer.Message(t.Context(), FeishuMessage{Bot: "extra", Grant: "binding", Project: "unsorted", Event: event}); err != nil {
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
		if len(calls) != 1 || calls[0]["bot"] != "extra" || calls[0]["grant"] != "binding" || calls[0]["chat_id"] != "private" {
			t.Errorf("wrong media or failure destination for %s: %v", method, calls)
		}
	}
}
