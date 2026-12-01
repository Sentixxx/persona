package connectorwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestLarkReplyNamedTypesAndString(t *testing.T) {
	strType := reflect.TypeFor[string]()
	types := []reflect.Type{
		reflect.TypeFor[LarkAppID](),
		reflect.TypeFor[LarkOpenID](),
		reflect.TypeFor[LarkChatID](),
		reflect.TypeFor[LarkThreadID](),
		reflect.TypeFor[LarkMessageID](),
		reflect.TypeFor[LarkSenderID](),
		reflect.TypeFor[LarkSenderType](),
		reflect.TypeFor[LarkSenderIDType](),
	}
	for i, typ := range types {
		if typ == strType {
			t.Errorf("type %v must be distinct from string", typ)
		}
		for j := i + 1; j < len(types); j++ {
			if typ == types[j] {
				t.Errorf("wire types %v and %v must be distinct", typ, types[j])
			}
		}
	}

	if got := LarkAppID("app-example-1").String(); got != "app-example-1" {
		t.Errorf("LarkAppID.String() = %q, want %q", got, "app-example-1")
	}
	if got := LarkOpenID("user-example-1").String(); got != "user-example-1" {
		t.Errorf("LarkOpenID.String() = %q, want %q", got, "user-example-1")
	}
	if got := LarkChatID("chat-example-1").String(); got != "chat-example-1" {
		t.Errorf("LarkChatID.String() = %q, want %q", got, "chat-example-1")
	}
	if got := LarkThreadID("thread-example-1").String(); got != "thread-example-1" {
		t.Errorf("LarkThreadID.String() = %q, want %q", got, "thread-example-1")
	}
	if got := LarkMessageID("msg-example-1").String(); got != "msg-example-1" {
		t.Errorf("LarkMessageID.String() = %q, want %q", got, "msg-example-1")
	}
	if got := LarkSenderID("sender-example-1").String(); got != "sender-example-1" {
		t.Errorf("LarkSenderID.String() = %q, want %q", got, "sender-example-1")
	}
	if got := LarkSenderTypeUser.String(); got != "user" {
		t.Errorf("LarkSenderType.String() = %q, want %q", got, "user")
	}
	if got := LarkSenderIDTypeOpenID.String(); got != "open_id" {
		t.Errorf("LarkSenderIDType.String() = %q, want %q", got, "open_id")
	}
}

func TestLarkSenderTypeValid(t *testing.T) {
	want := []LarkSenderType{
		LarkSenderTypeUser,
		LarkSenderTypeApp,
	}
	if !reflect.DeepEqual(LarkSenderTypes, want) {
		t.Fatalf("LarkSenderTypes = %v, want %v", LarkSenderTypes, want)
	}
	wantStrings := []string{"user", "app"}
	for i, st := range LarkSenderTypes {
		if st.String() != wantStrings[i] {
			t.Errorf("LarkSenderTypes[%d] = %q, want %q", i, st, wantStrings[i])
		}
		if !st.Valid() {
			t.Errorf("known sender type %q reported invalid", st)
		}
	}
	for _, invalid := range []LarkSenderType{"", "anonymous", "unknown", "bot", "USER", "future_sender"} {
		if invalid.Valid() {
			t.Errorf("unknown sender type %q reported valid", invalid)
		}
	}
}

func TestLarkSenderIDTypeValid(t *testing.T) {
	want := []LarkSenderIDType{
		LarkSenderIDTypeOpenID,
		LarkSenderIDTypeAppID,
	}
	if !reflect.DeepEqual(LarkSenderIDTypes, want) {
		t.Fatalf("LarkSenderIDTypes = %v, want %v", LarkSenderIDTypes, want)
	}
	wantStrings := []string{"open_id", "app_id"}
	for i, idt := range LarkSenderIDTypes {
		if idt.String() != wantStrings[i] {
			t.Errorf("LarkSenderIDTypes[%d] = %q, want %q", i, idt, wantStrings[i])
		}
		if !idt.Valid() {
			t.Errorf("known sender ID type %q reported invalid", idt)
		}
	}
	for _, invalid := range []LarkSenderIDType{"", "union_id", "user_id", "OPEN_ID", "future_id_type"} {
		if invalid.Valid() {
			t.Errorf("unknown sender ID type %q reported valid", invalid)
		}
	}
}

func TestLarkReplyCompileTimeFieldTypes(t *testing.T) {
	var watch LarkReplyWatch
	var _ LarkAppID = watch.AppID
	var _ LarkOpenID = watch.AccountOpenID
	var _ LarkOpenID = watch.PersonOpenID
	var _ LarkChatID = watch.ChatID
	var _ LarkThreadID = watch.ThreadID
	var _ LarkMessageID = watch.RequestMessageID

	var msg LarkReplyMessage
	var _ LarkMessageID = msg.ID
	var _ LarkSenderID = msg.SenderID
	var _ LarkSenderType = msg.SenderType
	var _ LarkSenderIDType = msg.IDType
	var _ LarkAppID = msg.AppID
	var _ LarkChatID = msg.ChatID
	var _ LarkThreadID = msg.ThreadID
}

func TestLarkReplyJSONRoundTripAndOmitEmpty(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	before := at.Add(time.Second)
	checked := at.Add(time.Minute)

	watch := LarkReplyWatch{
		Source:           "larkcli",
		Brand:            "feishu",
		AppID:            LarkAppID("app-example-1"),
		AccountOpenID:    LarkOpenID("owner-example-1"),
		PersonOpenID:     LarkOpenID("peer-example-1"),
		ChatID:           LarkChatID("chat-example-1"),
		ThreadID:         LarkThreadID("thread-example-1"),
		RequestMessageID: LarkMessageID("msg-req-1"),
	}
	requestMsg := LarkReplyMessage{
		ID:         LarkMessageID("msg-req-1"),
		SenderID:   LarkSenderID("sender-example-1"),
		SenderType: LarkSenderTypeApp,
		IDType:     LarkSenderIDTypeOpenID,
		AppID:      LarkAppID("app-example-1"),
		ChatID:     LarkChatID("chat-example-1"),
		ThreadID:   LarkThreadID("thread-example-1"),
		URL:        "https://example.invalid/thread/chat-example-1/thread-example-1",
		At:         at,
		Before:     before,
	}
	replyMsg := LarkReplyMessage{
		ID:         LarkMessageID("msg-reply-1"),
		SenderID:   LarkSenderID("peer-example-1"),
		SenderType: LarkSenderTypeUser,
		IDType:     LarkSenderIDTypeOpenID,
		ChatID:     LarkChatID("chat-example-1"),
		ThreadID:   LarkThreadID("thread-example-1"),
		At:         at.Add(30 * time.Second),
		Before:     at.Add(31 * time.Second),
	}
	obs := LarkReplyObservation{
		Watch:     watch,
		Request:   requestMsg,
		Reply:     replyMsg,
		CheckedAt: checked,
	}

	t.Run("observation round-trips with exact wire JSON", func(t *testing.T) {
		raw, err := json.Marshal(obs)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		replyWire := wire["reply"].(map[string]any)
		if _, hasAppID := replyWire["app_id"]; hasAppID {
			t.Errorf("empty app_id on user reply should be omitted: %s", raw)
		}
		if _, hasURL := replyWire["url"]; hasURL {
			t.Errorf("empty url on reply should be omitted: %s", raw)
		}
		reqWire := wire["request"].(map[string]any)
		if reqWire["app_id"] != "app-example-1" || reqWire["sender_type"] != "app" || reqWire["id_type"] != "open_id" {
			t.Errorf("unexpected request wire JSON: %v", reqWire)
		}

		var decoded LarkReplyObservation
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded, obs) {
			t.Fatalf("round-trip mismatch:\n got %+v\nwant %+v", decoded, obs)
		}
	})

	t.Run("topic observation round-trips with shared typed IDs", func(t *testing.T) {
		topicObs := LarkTopicObservation{
			Watch: LarkTopicWatch{
				Identity: LarkTopicIdentity{
					Brand:         "feishu",
					AppID:         watch.AppID,
					AccountOpenID: watch.AccountOpenID,
				},
				ChatID:   watch.ChatID,
				ThreadID: watch.ThreadID,
				Since:    at,
			},
			Messages:  []LarkReplyMessage{replyMsg},
			CheckedAt: checked,
		}
		raw, err := json.Marshal(topicObs)
		if err != nil {
			t.Fatal(err)
		}
		var decoded LarkTopicObservation
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded, topicObs) {
			t.Fatalf("topic round-trip mismatch:\n got %+v\nwant %+v", decoded, topicObs)
		}
	})

	t.Run("unknown enum values round-trip losslessly", func(t *testing.T) {
		raw := `{"id":"msg-future-1","sender_id":"sender-future-1","sender_type":"future_sender","id_type":"union_id","chat_id":"chat-example-1","thread_id":"thread-example-1","at":"2026-12-01T10:00:00Z","before":"2026-12-01T10:00:01Z"}`
		var decoded LarkReplyMessage
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("unmarshal unknown enums failed: %v", err)
		}
		if decoded.ID != LarkMessageID("msg-future-1") || decoded.SenderID != LarkSenderID("sender-future-1") {
			t.Fatalf("unexpected decoded IDs: id=%q sender=%q", decoded.ID, decoded.SenderID)
		}
		if decoded.SenderType != LarkSenderType("future_sender") || decoded.SenderType.Valid() {
			t.Fatalf("unknown sender_type: %q valid=%v", decoded.SenderType, decoded.SenderType.Valid())
		}
		if decoded.IDType != LarkSenderIDType("union_id") || decoded.IDType.Valid() {
			t.Fatalf("unknown id_type: %q valid=%v", decoded.IDType, decoded.IDType.Valid())
		}
		reencoded, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		if string(reencoded) != raw {
			t.Fatalf("unknown enum round-trip changed wire bytes:\n got %s\nwant %s", reencoded, raw)
		}
	})

	t.Run("zero values preserve required keys and omitempty behavior", func(t *testing.T) {
		watchRaw, err := json.Marshal(LarkReplyWatch{})
		if err != nil {
			t.Fatal(err)
		}
		var watchFields map[string]any
		if err := json.Unmarshal(watchRaw, &watchFields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{
			"source", "brand", "app_id", "account_open_id",
			"person_open_id", "chat_id", "thread_id", "request_message_id",
		} {
			if val, ok := watchFields[key]; !ok || val != "" {
				t.Errorf("zero LarkReplyWatch field %q = %v (present=%v), want empty string", key, val, ok)
			}
		}

		msgRaw, err := json.Marshal(LarkReplyMessage{})
		if err != nil {
			t.Fatal(err)
		}
		var msgFields map[string]any
		if err := json.Unmarshal(msgRaw, &msgFields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"id", "sender_id", "sender_type", "id_type", "chat_id", "thread_id"} {
			if val, ok := msgFields[key]; !ok || val != "" {
				t.Errorf("zero LarkReplyMessage field %q = %v (present=%v), want empty string", key, val, ok)
			}
		}
		for _, key := range []string{"at", "before"} {
			if _, ok := msgFields[key]; !ok {
				t.Errorf("zero LarkReplyMessage timestamp %q missing: %s", key, msgRaw)
			}
		}
		for _, omitted := range []string{"app_id", "url"} {
			if _, ok := msgFields[omitted]; ok {
				t.Errorf("zero LarkReplyMessage optional field %q should be omitted: %s", omitted, msgRaw)
			}
		}
	})
}
