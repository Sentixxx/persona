package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const extraTestSecret = "test-only-extra-credential"

type extraTestClient struct {
	botport.Client
	app     string
	mu      sync.Mutex
	sent    []string
	lookup  func(context.Context, string) ([]botcard.Item, error)
	reply   func(context.Context, string) error
	fetch   func(context.Context) ([]byte, string, error)
	info    func() (botcard.BotInfo, error)
	reacted bool
}

func (client *extraTestClient) AppID() string { return client.app }

func (client *extraTestClient) BotInfo(context.Context) (botcard.BotInfo, error) {
	if client.info != nil {
		return client.info()
	}
	if client.app == "unreachable" {
		return botcard.BotInfo{}, errors.New(extraTestSecret)
	}
	if client.app == "unknown-open-id" {
		return botcard.BotInfo{Name: client.app}, nil
	}
	return botcard.BotInfo{Name: client.app, OpenID: "bot-" + client.app}, nil
}

func (client *extraTestClient) UserName(context.Context, string) (string, error) {
	return "Owner", nil
}

func (client *extraTestClient) Send(_ context.Context, _, chat, _, content, _ string) (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.sent = append(client.sent, chat+" "+content)
	return fmt.Sprintf("%s_%d", client.app, len(client.sent)), nil
}

func (client *extraTestClient) Reply(ctx context.Context, parent, typ, content, uuid string, _ bool) (string, error) {
	if client.reply != nil {
		if err := client.reply(ctx, typ); err != nil {
			return "", err
		}
	}
	return client.Send(ctx, "", parent, typ, content, uuid)
}

func (client *extraTestClient) Message(ctx context.Context, id string) ([]botcard.Item, error) {
	if client.lookup != nil {
		return client.lookup(ctx, id)
	}
	return nil, nil
}

func (client *extraTestClient) React(context.Context, string, string) (string, error) {
	client.reacted = true
	return "receipt", nil
}

func (client *extraTestClient) Resource(ctx context.Context, _, _, _ string, _ int64) ([]byte, string, error) {
	return client.fetch(ctx)
}

func (client *extraTestClient) messages() []string {
	client.mu.Lock()
	defer client.mu.Unlock()
	return slices.Clone(client.sent)
}

type extraTestConn struct {
	handler  botcard.Handler
	state    botcard.ConnState
	stopping chan struct{}
	release  chan struct{}
}

func (conn *extraTestConn) State() botcard.ConnState { return conn.state }

func (conn *extraTestConn) Run(ctx context.Context) {
	<-ctx.Done()
	close(conn.stopping)
	if conn.release != nil {
		<-conn.release
	}
}

type extraTestWorld struct {
	*botWorld
	mu   sync.Mutex
	logs []string
}

func newExtraTestWorld(t *testing.T) *extraTestWorld {
	t.Helper()
	needsLarkModule(t)
	manager := newTestManager(t)
	store := newBotStore()
	manager.store = store
	assistant := withAssistant(manager)
	mux := http.NewServeMux()
	manager.botRoutes(mux)
	world := &extraTestWorld{botWorld: &botWorld{h: manager, st: store, a: assistant, mux: mux, ctx: t.Context()}}
	manager.opts.Logf = func(format string, args ...any) {
		world.mu.Lock()
		defer world.mu.Unlock()
		world.logs = append(world.logs, fmt.Sprintf(format, args...))
	}
	manager.extraBots.newClient = func(app, secret, domain string) botport.Client {
		return &extraTestClient{app: app}
	}
	manager.extraBots.newConn = func(client botport.Client, handler botcard.Handler, logf func(string, ...any)) botport.Conn {
		return &extraTestConn{handler: handler, stopping: make(chan struct{}), state: botcard.ConnState{Connected: true, Since: time.Now()}}
	}
	manager.startBots(t.Context())
	return world
}

func (world *extraTestWorld) request(t *testing.T, method, suffix, body string, want int) map[string]any {
	t.Helper()
	status, result := world.do(t, method, extraBotPath+suffix, body)
	if status != want {
		t.Fatalf("%s %s returned %d, want %d: %v", method, suffix, status, want, result)
	}
	raw, _ := json.Marshal(result)
	for _, forbidden := range []string{extraTestSecret, "secret_enc", "app_secret"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatal("credentials escaped in the HTTP response")
		}
	}
	return result
}

func (world *extraTestWorld) create(t *testing.T, app string) string {
	t.Helper()
	view := world.request(t, "POST", "", fmt.Sprintf(`{"name":"Work","project":"work","app_id":%q,"app_secret":%q,"enabled":true}`, app, extraTestSecret), 201)
	id, _ := view["id"].(string)
	if !extraBotID.MatchString(id) || view["has_secret"] != true || view["owner"] != nil || view["domain"] != "feishu" {
		t.Fatalf("unexpected view %v", view)
	}
	return id
}

func (world *extraTestWorld) runtime(id string) *extraBotRuntime {
	world.h.bots.mu.Lock()
	defer world.h.bots.mu.Unlock()
	return world.h.extraBots.live[id]
}

func (world *extraTestWorld) receive(t *testing.T, id string, events ...[]byte) {
	t.Helper()
	live := world.runtime(id)
	for _, event := range events {
		if _, err := live.conn.(*extraTestConn).handler(world.ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	world.h.bots.mu.Lock()
	done := live.line
	world.h.bots.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("message handoff timed out")
		}
	}
}

func (world *extraTestWorld) pairExtra(t *testing.T, id string) {
	t.Helper()
	pair := world.request(t, "POST", "/"+id+"/pair", "", 200)
	if _, err := time.Parse(time.RFC3339, pair["expires"].(string)); err != nil {
		t.Fatal(err)
	}
	world.receive(t, id, botMessageEvent("pair-"+randomHex(4), "owner", "text", textContent(pair["code"].(string)), nil))
	if world.runtime(id).set.Owner == nil || world.a.wasTold(assistantwire.EventFeishuOwner) {
		t.Fatal("extra pairing failed or reset the primary bot")
	}
}

func TestExtraBotPermissions(t *testing.T) {
	world := newExtraTestWorld(t)
	routes := world.h.routes()
	extension := world.h.extTokens.issueAll("example-extension", "Example")
	device := deviceToken("extra-device", roleFull)
	t.Cleanup(func() { testDevices.Delete(device) })
	for _, endpoint := range extraBotEndpoints {
		if extwire.RouteScopes[endpoint.pattern] != "" {
			t.Fatalf("extension can open %s", endpoint.pattern)
		}
		method, path, _ := strings.Cut(endpoint.pattern, " ")
		path = strings.Replace(path, "{id}", "fb_0123456789ab", 1)
		for token, want := range map[string]int{"unknown": http.StatusUnauthorized, extension: http.StatusForbidden} {
			if code, _ := call(t, routes, method, path, token, `{}`); code != want {
				t.Fatalf("%s returned %d, want %d", endpoint.pattern, code, want)
			}
		}
	}
	if code, _ := call(t, routes, http.MethodGet, extraBotPath, device, ""); code != http.StatusOK {
		t.Fatalf("full device cannot list bots: %d", code)
	}
}

func TestExtraBotSettings(t *testing.T) {
	world := newExtraTestWorld(t)
	if !slices.ContainsFunc(db.SealedSettings(), func(setting db.SealedSetting) bool {
		return setting.Key == extraBotSettingsKey && setting.List && slices.Contains(setting.Fields, "secret_enc")
	}) {
		t.Fatal("key rotation does not cover extra bot credentials")
	}
	world.h.cfg.Bots.Feishu = FeishuBotConfig{AppID: "primary", AppSecret: "primary-key"}
	if list := world.request(t, "GET", "", "", 200)["bots"].([]any); len(list) != 0 {
		t.Fatal("expected an empty list")
	}
	world.request(t, "POST", "", `{"name":"Work","project":"work","app_id":"primary","app_secret":"test"}`, 409)
	for _, body := range []string{
		`{}`, `{"name":"Work","project":"work","app_id":"no-secret"}`,
		`{"name":"Work","project":"work","domain":"other","app_id":"invalid","app_secret":"test"}`,
		`{"name":"Work","project":"bad/id","app_id":"invalid","app_secret":"test"}`,
		fmt.Sprintf(`{"name":%q,"project":"work","app_id":"invalid","app_secret":"test"}`, strings.Repeat("a", 41)),
	} {
		world.request(t, "POST", "", body, 400)
	}
	id := world.create(t, "alpha")
	world.request(t, "POST", "", `{"name":"Copy","project":"work","app_id":"alpha","app_secret":"test"}`, 409)
	if code, _ := world.do(t, "PUT", "/api/v1/bots/feishu", `{"app_id":"alpha"}`); code != 409 {
		t.Fatalf("primary app ID conflict: %d", code)
	}
	world.request(t, "PUT", "/"+id, `{"app_id":"primary"}`, 409)
	world.pairExtra(t, id)
	view := world.request(t, "PUT", "/"+id, `{"name":"Other","project":"unsorted"}`, 200)
	if view["owner"] == nil || view["name"] != "Other" || view["project"] != "unsorted" || view["has_secret"] != true {
		t.Fatalf("patch lost settings: %v", view)
	}
	if result := world.request(t, "POST", "/"+id+"/test", "", 200); result["bot_name"] != "alpha" || result["ok"] != true {
		t.Fatalf("unexpected test result: %v", result)
	}
	world.request(t, "POST", "/"+id+"/test", `{"app_id":"unreachable","app_secret":"test"}`, 400)
	world.request(t, "POST", "/"+id+"/pair", "", 200)
	view = world.request(t, "PUT", "/"+id, `{"app_id":"beta"}`, 200)
	if view["owner"] != nil || view["pairing"] != nil || view["id"] != id {
		t.Fatal("new app inherited pairing or lost stable id")
	}
	world.pairExtra(t, id)
	if view := world.request(t, "PUT", "/"+id, `{"domain":"lark"}`, 200); view["owner"] != nil {
		t.Fatal("new region inherited pairing")
	}
	world.pairExtra(t, id)
	world.request(t, "DELETE", "/"+id+"/owner", "", 204)
	if world.runtime(id).set.Owner != nil {
		t.Fatal("owner not removed")
	}
	var saved []extraFeishuBot
	if found, err := world.st.Setting(t.Context(), extraBotSettingsKey, &saved); !found || err != nil || len(saved) != 1 {
		t.Fatalf("settings missing: %v", err)
	}
	if plain, err := world.h.openKey(saved[0].SecretEnc); err != nil || plain != extraTestSecret ||
		strings.Contains(string(world.st.vals[extraBotSettingsKey]), extraTestSecret) {
		t.Fatal("secret was lost or stored in plain text")
	}
	for index := 1; index < extraBotLimit; index++ {
		world.create(t, fmt.Sprintf("app%d", index))
	}
	world.request(t, "POST", "", `{"name":"Extra","project":"work","app_id":"eleven","app_secret":"test"}`, 400)
	world.request(t, "DELETE", "/"+id, "", 204)
	world.request(t, "DELETE", "/"+id, "", 404)
	world.request(t, "PUT", "/"+id, `{}`, 404)
	world.mu.Lock()
	defer world.mu.Unlock()
	if strings.Contains(strings.Join(world.logs, "\n"), extraTestSecret) {
		t.Fatal("secret escaped in logs")
	}
}

type extraFaultStore struct {
	*botStore
	reject bool
}

func (store *extraFaultStore) PutSetting(ctx context.Context, key string, value any) error {
	if store.reject && key == extraBotSettingsKey {
		return errors.New(extraTestSecret)
	}
	return store.botStore.PutSetting(ctx, key, value)
}

func TestExtraBotStorageAndPairing(t *testing.T) {
	world := newExtraTestWorld(t)
	store := &extraFaultStore{botStore: world.st}
	world.h.store = store
	now := time.Now()
	world.h.bots.now = func() time.Time { return now }
	world.h.extraBots.loaded = false
	store.vals[extraBotSettingsKey] = []byte(`null`)
	world.request(t, "GET", "", "", 503)
	world.request(t, "POST", "", `{"name":"Work","project":"work","app_id":"first","app_secret":"test"}`, 503)
	if string(store.vals[extraBotSettingsKey]) != "null" {
		t.Fatal("overwrote unread settings")
	}
	store.vals[extraBotSettingsKey] = []byte(`[]`)
	world.request(t, "GET", "", "", 503)
	now = now.Add(botSettingsRetry)
	id := world.create(t, "first")
	pair := func() string {
		return world.request(t, "POST", "/"+id+"/pair", "", 200)["code"].(string)
	}
	send := func(code string) {
		world.receive(t, id, botMessageEvent(randomHex(6), "owner", "text", textContent(code), nil))
	}
	expired := pair()
	now = now.Add(botPairFor)
	send(expired)
	if world.runtime(id).set.Owner != nil {
		t.Fatal("expired code paired an owner")
	}
	pair()
	for attempt := range botPairTries {
		send(fmt.Sprintf("%06d", attempt))
	}
	if world.runtime(id).set.Pairing != nil {
		t.Fatal("code survived the attempt limit")
	}
	code := pair()
	store.reject = true
	world.request(t, "DELETE", "/"+id, "", 503)
	send(code)
	if set := world.runtime(id).set; set.Owner != nil || set.Pairing == nil || set.Pairing.Code != code {
		t.Fatal("failed pairing write changed the cached state")
	}
	store.reject = false
	send(code)
	if set := world.runtime(id).set; set.Owner == nil || set.Pairing != nil {
		t.Fatal("same code could not be retried after a write failure")
	}
}

func extraDenied(err error) bool {
	var denied *rpc.Error
	return errors.As(err, &denied) && denied.Code == assistantwire.CodeChatDenied
}

func TestExtraBotIdentityAndUnpair(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "unknown-open-id")
	world.pairExtra(t, id)
	live := world.runtime(id)
	conn := live.conn.(*extraTestConn)
	client := live.api.(*extraTestClient)
	direct := func(message string) []byte {
		return botMessageEvent(message, "owner", "text", textContent("hello"), map[string]any{"chat_id": "new-chat"})
	}
	nonUser := strings.Replace(string(direct("app-message")), `"sender_type":"user"`, `"sender_type":"app"`, 1)
	world.receive(t, id, []byte(nonUser), direct("one"))
	if live.set.Owner.ChatID != "new-chat" {
		t.Fatal("owner chat was not refreshed")
	}
	world.receive(t, id, mentionEvent("unknown", "owner", "ignored", "group", "", "bot-unknown-open-id"))
	conn.state = botcard.ConnState{Error: extraTestSecret, LastEvent: time.Now()}
	view := world.request(t, "GET", "", "", 200)["bots"].([]any)[0].(map[string]any)
	if status := view["status"].(map[string]any); status["state"] != "error" || status["error"] == "" || status["last_event_at"] == nil {
		t.Fatalf("unexpected connection state: %v", status)
	}
	raw, _ := json.Marshal(map[string]string{"bot": "missing"})
	if _, err := world.h.feishuCall(t.Context(), assistantwire.FeishuText, raw); !extraDenied(err) {
		t.Fatalf("unknown bot accepted a send: %v", err)
	}
	blocked := make(chan struct{})
	live.line = blocked
	if _, err := conn.handler(t.Context(), direct("queued")); err != nil {
		t.Fatal(err)
	}
	done := live.line
	world.request(t, "DELETE", "/"+id+"/owner", "", 204)
	if _, err := world.h.extraFeishuCall(t.Context(), assistantwire.FeishuText, feishuCallParams{Bot: id}); !extraDenied(err) {
		t.Fatalf("unpaired bot accepted a send: %v", err)
	}
	close(blocked)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("unpair did not cancel delivery")
	}
	if ids := world.handed(); !slices.Equal(ids, []string{"one"}) || len(client.messages()) != 1 {
		t.Fatalf("unexpected handoffs or notices: %v, %v", ids, client.messages())
	}
}

func TestExtraBotReceiptAfterRevocation(t *testing.T) {
	for _, action := range []string{"unpair", "disable", "delete", "cancel"} {
		t.Run(action, func(t *testing.T) {
			world := newExtraTestWorld(t)
			id := world.create(t, "first")
			world.pairExtra(t, id)
			world.receive(t, id, botMessageEvent("queued", "owner", "text", textContent("hello"), nil))
			live := world.runtime(id)
			params := feishuCallParams{Bot: id, Grant: live.set.grant(), ChatID: "oc_p2p", MessageID: "queued", Emoji: "OnIt"}
			switch action {
			case "unpair":
				world.request(t, "DELETE", "/"+id+"/owner", "", 204)
			case "disable":
				world.request(t, "PUT", "/"+id, `{"enabled":false}`, 200)
			case "delete":
				world.request(t, "DELETE", "/"+id, "", 204)
			case "cancel":
				live.cancelDelivery()
			}
			if _, err := world.h.extraFeishuCall(t.Context(), assistantwire.FeishuReact, params); !extraDenied(err) || live.api.(*extraTestClient).reacted {
				t.Fatalf("a revoked bot acknowledged a queued message: %v", err)
			}
		})
	}
}

func TestExtraBotGrantRevokedBeforeLookup(t *testing.T) {
	for _, change := range []string{"owner", "pairing", "project"} {
		t.Run(change, func(t *testing.T) {
			world := newExtraTestWorld(t)
			id := world.create(t, "first")
			world.pairExtra(t, id)
			owner := "owner"
			receiveGrant := func(message string) string {
				t.Helper()
				world.receive(t, id, botMessageEvent(message, owner, "text", textContent("hello"), nil))
				calls := world.a.got(assistantwire.MethodFeishuMessage)
				var handoff assistantwire.FeishuMessage
				if len(calls) == 0 || json.Unmarshal(calls[len(calls)-1], &handoff) != nil {
					t.Fatal("missing handoff")
				}
				if len(handoff.Grant) != 16 || strings.Trim(handoff.Grant, "0123456789abcdef") != "" {
					t.Errorf("invalid grant %q", handoff.Grant)
				}
				return handoff.Grant
			}
			old := receiveGrant("old")
			if change == "project" {
				world.request(t, "PUT", "/"+id, `{"project":"next"}`, 200)
			} else {
				world.request(t, "DELETE", "/"+id+"/owner", "", 204)
				if change == "owner" {
					owner = "next-owner"
				}
				pair := world.request(t, "POST", "/"+id+"/pair", "", 200)
				world.receive(t, id, botMessageEvent("pair-again", owner, "text", textContent(pair["code"].(string)), nil))
			}
			current := receiveGrant("current")
			if current == old {
				t.Error("grant survived a new binding")
			}
			client := world.runtime(id).api.(*extraTestClient)
			before, lookups := len(client.messages()), 0
			client.lookup = func(_ context.Context, message string) ([]botcard.Item, error) {
				lookups++
				return []botcard.Item{{MessageID: message, ChatID: "oc_p2p"}}, nil
			}
			for _, grant := range []string{old, ""} {
				for _, method := range []string{assistantwire.FeishuReact, assistantwire.FeishuPost} {
					params := map[string]string{"bot": id, "grant": grant, "chat_id": "oc_p2p"}
					if method == assistantwire.FeishuReact {
						params["message_id"] = "old"
					} else {
						params["reply_to"], params["card"] = "old", "{}"
					}
					raw, _ := json.Marshal(params)
					_, err := world.h.feishuCall(t.Context(), method, raw)
					var denied *rpc.Error
					if !errors.As(err, &denied) || denied.Code != assistantwire.CodeChatDenied {
						t.Errorf("stale %s: %v", method, err)
					}
				}
			}
			if lookups != 0 || client.reacted || len(client.messages()) != before {
				t.Errorf("stale requests reached the platform: %d lookups, reacted=%v, sent=%v", lookups, client.reacted, client.messages())
			}
			world.feishu(t, assistantwire.FeishuText, map[string]any{"bot": id, "grant": current, "reply_to": "current", "text": "answer"})
		})
	}
}

func TestExtraBotCancelsInFlightReplies(t *testing.T) {
	for _, action := range []string{"delete", "delete-fallback", "unpair", "disable", "replace", "reject-after-delete"} {
		t.Run(action, func(t *testing.T) {
			world := newExtraTestWorld(t)
			id := world.create(t, "first")
			world.pairExtra(t, id)
			world.receive(t, id, botMessageEvent("parent", "owner", "text", textContent("hello"), nil))
			live := world.runtime(id)
			client := live.api.(*extraTestClient)
			grant := live.set.grant()
			before := len(client.messages())
			entered := make(chan struct{})
			client.reply = func(ctx context.Context, typ string) error {
				if action == "delete-fallback" && typ == botcard.TypeInteractive {
					return &botcard.APIError{Code: 230099}
				}
				if action == "reject-after-delete" && typ == botcard.TypePost {
					t.Error("sent fallback after cancellation")
					return nil
				}
				close(entered)
				select {
				case <-ctx.Done():
					if action == "reject-after-delete" {
						return &botcard.APIError{Code: 230099}
					}
					return ctx.Err()
				case <-time.After(time.Second):
					return nil
				}
			}
			result := make(chan error, 1)
			go func() {
				_, err := world.h.extraFeishuCall(t.Context(), assistantwire.FeishuPost,
					feishuCallParams{Bot: id, Grant: grant, ReplyTo: "parent", Card: "{}", Fallback: "answer"})
				result <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("reply did not start")
			}
			switch action {
			case "unpair":
				world.request(t, "DELETE", "/"+id+"/owner", "", 204)
			case "disable":
				world.request(t, "PUT", "/"+id, `{"enabled":false}`, 200)
			case "replace":
				world.request(t, "PUT", "/"+id, `{"app_id":"replacement"}`, 200)
			default:
				world.request(t, "DELETE", "/"+id, "", 204)
			}
			if err := <-result; !extraDenied(err) || len(client.messages()) != before {
				t.Fatalf("reply survived revocation: %v, sent %v", err, client.messages())
			}
		})
	}
}

func TestExtraBotLookupRetry(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "first")
	world.pairExtra(t, id)
	live := world.runtime(id)
	client := live.api.(*extraTestClient)
	failures := []error{errors.New(extraTestSecret), &botcard.APIError{Code: 429}, &botcard.APIError{Code: 503}, context.DeadlineExceeded}
	attempts := 0
	client.lookup = func(_ context.Context, message string) ([]botcard.Item, error) {
		attempts++
		if attempts <= len(failures) {
			return nil, failures[attempts-1]
		}
		return []botcard.Item{{MessageID: message, ChatID: "group"}}, nil
	}
	params := feishuCallParams{Bot: id, Grant: live.set.grant(), ChatID: "group", ReplyTo: "old", Card: "{}"}
	for range failures {
		_, err := world.h.extraFeishuCall(t.Context(), assistantwire.FeishuPost, params)
		var retry *rpc.Error
		if !errors.As(err, &retry) || retry.Code != assistantwire.CodeTryAgain || strings.Contains(err.Error(), extraTestSecret) ||
			live.msgChat.m["old"] != "" || len(client.messages()) != 1 {
			t.Errorf("lookup %d: %v, cache=%v, sends=%v", attempts, err, live.msgChat.m, client.messages())
		}
	}
	if _, err := world.h.extraFeishuCall(t.Context(), assistantwire.FeishuPost, params); err != nil ||
		attempts != len(failures)+1 || live.msgChat.m["old"] != "group" || len(client.messages()) != 2 {
		t.Fatalf("retry failed: %v, cache=%v, sends=%v", err, live.msgChat.m, client.messages())
	}
}

func TestExtraBotRestoresMessageOwnership(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "first")
	world.pairExtra(t, id)
	live := world.runtime(id)
	client := live.api.(*extraTestClient)
	lookups := map[string]int{}
	client.lookup = func(_ context.Context, message string) ([]botcard.Item, error) {
		lookups[message]++
		switch message {
		case "wrong":
			return []botcard.Item{{MessageID: message, ChatID: "other"}}, nil
		case "forward":
			return []botcard.Item{{MessageID: "child", ChatID: "group"}}, nil
		case "missing":
			return nil, nil
		case "deleted":
			return []botcard.Item{{MessageID: message, ChatID: "group", Deleted: true}}, nil
		case "withdrawn":
			return nil, &botcard.APIError{Code: 230011}
		}
		return []botcard.Item{{MessageID: message, ChatID: "group"}}, nil
	}
	call := func(method string, params feishuCallParams, allowed bool) {
		t.Helper()
		params.Bot, params.Grant = id, live.set.grant()
		_, err := world.h.extraFeishuCall(t.Context(), method, params)
		if allowed && err != nil || !allowed && !extraDenied(err) {
			t.Errorf("%s %+v: allowed=%t, got %v", method, params, allowed, err)
		}
	}
	call(assistantwire.FeishuText, feishuCallParams{ChatID: "group"}, false)
	call(assistantwire.FeishuReact, feishuCallParams{ChatID: "group", MessageID: "unseen"}, false)
	call(assistantwire.FeishuText, feishuCallParams{ChatID: live.set.Owner.ChatID, Text: "direct"}, true)
	for _, reply := range []string{"wrong", "forward", "missing", "deleted", "withdrawn"} {
		call(assistantwire.FeishuText, feishuCallParams{ChatID: "group", ReplyTo: reply}, false)
	}
	call(assistantwire.FeishuText, feishuCallParams{ChatID: "group"}, false)
	parent := feishuCallParams{ChatID: "group", ReplyTo: "parent", Card: "{}"}
	call(assistantwire.FeishuPost, parent, true)
	live.conn.(*extraTestConn).state.Connected = false
	call(assistantwire.FeishuPost, parent, true)
	call(assistantwire.FeishuText, feishuCallParams{ChatID: "group", ReplyTo: "late", Text: "answer"}, true)
	call(assistantwire.FeishuText, feishuCallParams{ReplyTo: "parent"}, false)
	call(assistantwire.FeishuReact, feishuCallParams{ChatID: "group", MessageID: "wrong"}, false)
	for range 2 {
		call(assistantwire.FeishuReact, feishuCallParams{ChatID: "group", MessageID: "receipt"}, true)
	}
	call(assistantwire.FeishuMessages, feishuCallParams{ChatID: "group", MessageID: "quote"}, true)
	call(assistantwire.FeishuCardUpdate, feishuCallParams{ChatID: "group", CardID: "unknown"}, false)
	call(assistantwire.FeishuCotAppend, feishuCallParams{ChatID: "group", CotID: "unknown", MessageID: "parent"}, false)
	if lookups["parent"] != 1 || lookups["late"] != 1 || lookups["receipt"] != 1 || lookups["quote"] != 1 || lookups["wrong"] != 2 ||
		!client.reacted || len(client.messages()) != 5 || !strings.HasPrefix(client.messages()[4], "late ") {
		t.Fatalf("unexpected lookups or sends: %v, %v", lookups, client.messages())
	}
}

func TestExtraBotUnpairedDuringDownload(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "first")
	world.pairExtra(t, id)
	world.receive(t, id, botMessageEvent("photo", "owner", "text", textContent("hello"), nil))
	client := world.runtime(id).api.(*extraTestClient)
	client.fetch = func(ctx context.Context) ([]byte, string, error) {
		world.request(t, "DELETE", "/"+id+"/owner", "", 204)
		<-ctx.Done()
		return []byte("image"), "image/png", nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	params := feishuCallParams{Bot: id, Grant: world.runtime(id).set.grant(), MessageID: "photo", Kind: "image"}
	result, err := world.h.extraFeishuCall(ctx, assistantwire.FeishuResource, params)
	if !extraDenied(err) || ctx.Err() != nil || result != nil {
		t.Fatalf("download returned data after unpair: %v, %v", result, err)
	}
}

func TestExtraBotUnpairedDuringLookup(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "first")
	world.pairExtra(t, id)
	live := world.runtime(id)
	client := live.api.(*extraTestClient)
	entered := make(chan struct{})
	client.lookup = func(ctx context.Context, message string) ([]botcard.Item, error) {
		close(entered)
		<-ctx.Done()
		return []botcard.Item{{MessageID: message, ChatID: "group"}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		params := feishuCallParams{Bot: id, Grant: live.set.grant(), ChatID: "group", ReplyTo: "old"}
		_, err := world.h.extraFeishuCall(ctx, assistantwire.FeishuText, params)
		result <- err
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("no message lookup: %v", err)
	case <-ctx.Done():
		t.Fatal("lookup did not start")
	}
	world.request(t, "DELETE", "/"+id+"/owner", "", 204)
	if err := <-result; !extraDenied(err) || ctx.Err() != nil || len(client.messages()) != 1 || len(live.msgChat.m) != 0 {
		t.Fatalf("lookup outlived pairing or held the bot lock: %v, %v", err, live.msgChat.m)
	}
}

func TestExtraBotRedactsShortSecrets(t *testing.T) {
	for _, secret := range []string{"x", "xy", "xyz", "longer"} {
		if got := redactLine(secret+"/"+secret, secret); got != "[redacted]/[redacted]" {
			t.Errorf("failed to redact a %d-byte secret", len(secret))
		}
	}
	if redactLine("unchanged", "") != "unchanged" {
		t.Fatal("an empty secret changed the log")
	}
}

func TestExtraBotIdentityBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := &Manager{}
		manager.opts.Logf = func(string, ...any) {}
		client := &extraTestClient{}
		live := &extraBotRuntime{ctx: t.Context(), api: client}
		manager.extraBots.live = map[string]*extraBotRuntime{"bot": live}
		var delays []time.Duration
		last := time.Now()
		client.info = func() (botcard.BotInfo, error) {
			delays = append(delays, time.Since(last))
			last = time.Now()
			switch len(delays) {
			case 2:
				return botcard.BotInfo{Name: "unknown"}, nil
			case 8:
				return botcard.BotInfo{OpenID: "bot-id"}, nil
			default:
				return botcard.BotInfo{}, errors.New("temporary failure")
			}
		}
		manager.loadExtraBotInfo(live, "bot")
		want := []time.Duration{0, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
		if !slices.Equal(delays, want) || live.info.OpenID != "bot-id" {
			t.Errorf("identity after retry: %v, delays %v", live.info, delays)
		}
		ctx, cancel := context.WithCancel(t.Context())
		live.ctx, delays = ctx, nil
		done := make(chan struct{})
		go func() {
			manager.loadExtraBotInfo(live, "bot")
			close(done)
		}()
		synctest.Wait()
		cancel()
		<-done
		if len(delays) != 1 || time.Since(last) != 0 {
			t.Fatal("retry did not stop immediately on cancellation")
		}
	})
}

func TestExtraBotReconcile(t *testing.T) {
	world := newExtraTestWorld(t)
	first, second := world.create(t, "first"), world.create(t, "second")
	old, other := world.runtime(first), world.runtime(second)
	conn := old.conn.(*extraTestConn)
	conn.release = make(chan struct{})
	created := make(chan string, 2)
	newConn := world.h.extraBots.newConn
	world.h.extraBots.newConn = func(client botport.Client, handler botcard.Handler, logf func(string, ...any)) botport.Conn {
		created <- client.AppID()
		return newConn(client, handler, logf)
	}
	result := make(chan int, 1)
	go func() {
		code, _ := world.do(t, "PUT", extraBotPath+"/"+first, `{"app_secret":"replacement"}`)
		result <- code
	}()
	select {
	case <-conn.stopping:
	case <-time.After(3 * time.Second):
		t.Fatal("old connection did not stop")
	}
	select {
	case app := <-created:
		t.Fatalf("created connection for %s while the old one was stopping", app)
	case <-result:
		t.Fatal("update returned before old connection exited")
	default:
	}
	close(conn.release)
	if code := <-result; code != 200 || world.runtime(first) == old || world.runtime(second) != other {
		t.Fatalf("incorrect restart after update (%d)", code)
	}
	if len(created) != 1 || <-created != "first" {
		t.Fatal("the update did not replace exactly the changed connection")
	}
	world.request(t, "PUT", "/"+first, `{"enabled":false}`, 200)
	if world.runtime(first) != nil || world.runtime(second) != other {
		t.Fatal("disabling a bot affected another bot")
	}
	world.h.isMemberNow.Store(true)
	world.h.restartBot()
	if world.runtime(second) != nil {
		t.Fatal("member kept an extra connection")
	}
	world.h.isMemberNow.Store(false)
	world.h.restartBot()
	if world.runtime(first) != nil || world.runtime(second) == nil {
		t.Fatal("center did not restore only enabled bots")
	}
}

func TestExtraBotHandoffRetriesAndRefusals(t *testing.T) {
	world := newExtraTestWorld(t)
	id := world.create(t, "first")
	world.pairExtra(t, id)
	world.a.on(assistantwire.MethodFeishuMessage, func(json.RawMessage) (any, error) {
		switch len(world.a.got(assistantwire.MethodFeishuMessage)) {
		case 1:
			return nil, &rpc.Error{Code: assistantwire.CodeTryAgain}
		case 2:
			return map[string]any{}, nil
		default:
			return nil, &rpc.Error{Code: assistantwire.CodeChatDenied, Message: "declined"}
		}
	})
	world.receive(t, id, botMessageEvent("retry", "owner", "text", textContent("try again"), nil),
		mentionEvent("refused", "owner", "next", "group", "", "bot-first"))
	if ids := world.handed(); !slices.Equal(ids, []string{"retry", "retry", "refused"}) {
		t.Fatalf("handoff overtook a retry: %v", ids)
	}
	sent := world.runtime(id).api.(*extraTestClient).messages()
	if len(sent) != 2 || !strings.HasPrefix(sent[1], "refused ") || !strings.Contains(sent[1], "declined") {
		t.Fatalf("failure was not sent back under the original message: %v", sent)
	}
}

func TestExtraBotOwnerAndOutbound(t *testing.T) {
	world := newExtraTestWorld(t)
	first, second := world.create(t, "first"), world.create(t, "second")
	world.pairExtra(t, first)
	world.pairExtra(t, second)
	primary := &extraTestClient{app: "primary"}
	world.h.bots.mu.Lock()
	world.h.bots.api, world.h.bots.info.OpenID = primary, "bot-primary"
	world.h.bots.set.Enabled, world.h.bots.set.Owner = true, &BotOwner{OpenID: "primary-owner", ChatID: "primary-chat"}
	world.h.bots.mu.Unlock()
	direct := func(id, from string) []byte {
		return botMessageEvent(id, from, "text", textContent("private body"), nil)
	}
	world.receive(t, first, direct("one", "owner"), direct("one", "owner"), direct("two", "owner"),
		direct("three", "other"), direct("four", "other"), direct("five", "bot-first"), direct("six", "bot-second"),
		direct("seven", "bot-primary"), withBotEnvelopeAppID(direct("wrong", "owner"), "second"),
		mentionEvent("miss", "owner", "ignored", "group", "", "bot-second"),
		mentionEvent("other", "other", "ignored", "group", "", "bot-first"),
		mentionEvent("group-id", "owner", "work", "group", "", "bot-first"))
	if ids := world.handed(); !slices.Equal(ids, []string{"one", "two", "group-id"}) {
		t.Fatalf("unexpected deliveries %v", ids)
	}
	grant := world.runtime(first).set.grant()
	for _, raw := range world.a.got(assistantwire.MethodFeishuMessage) {
		var message assistantwire.FeishuMessage
		if err := json.Unmarshal(raw, &message); err != nil || message.Bot != first || message.Grant != grant || message.Project != "work" || message.Action != "" {
			t.Fatalf("unexpected handoff: %+v", message)
		}
	}
	client := world.runtime(first).api.(*extraTestClient)
	if sent := client.messages(); len(sent) != 2 {
		t.Fatalf("expected one pairing note and one refusal, got %v", sent)
	}
	world.feishu(t, assistantwire.FeishuPost, map[string]any{"bot": first, "grant": grant, "chat_id": "group", "reply_to": "group-id", "card": "{}"})
	world.feishu(t, assistantwire.FeishuText, map[string]any{"bot": first, "grant": grant, "text": "direct"})
	world.feishu(t, assistantwire.FeishuText, map[string]any{"text": "primary"})
	if sent := client.messages(); len(sent) != 4 || !strings.HasPrefix(sent[2], "group-id ") || !strings.HasPrefix(sent[3], "oc_p2p ") ||
		len(primary.messages()) != 1 || !strings.HasPrefix(primary.messages()[0], "primary-chat ") {
		t.Fatalf("wrong app or destination: %v, %v", sent, primary.messages())
	}
	for _, params := range []map[string]string{
		{"bot": first, "chat_id": "unknown"}, {"bot": second, "chat_id": "group", "reply_to": "group-id"},
		{"bot": first, "reply_to": "group-id"}, {"bot": first, "chat_id": "group", "reply_to": "other"},
		{"bot": first, "guest": "guest"}, {"bot": first, "handoff": "handoff"},
	} {
		params["grant"] = world.runtime(params["bot"]).set.grant()
		raw, _ := json.Marshal(params)
		_, err := world.h.feishuCall(t.Context(), assistantwire.FeishuText, raw)
		if !extraDenied(err) {
			t.Fatalf("unexpected result for %v: %v", params, err)
		}
	}
	world.request(t, "DELETE", "/"+first+"/owner", "", 204)
	raw, _ := json.Marshal(map[string]string{"bot": first})
	if _, err := world.h.feishuCall(t.Context(), assistantwire.FeishuText, raw); !extraDenied(err) {
		t.Fatalf("sent after unpair: %v", err)
	}
	world.mu.Lock()
	defer world.mu.Unlock()
	logs := strings.Join(world.logs, "\n")
	if strings.Contains(logs, "private body") || !strings.Contains(logs, "bots["+first+"]: message one (p2p)") {
		t.Fatal("missing or unsafe handoff log")
	}
}
