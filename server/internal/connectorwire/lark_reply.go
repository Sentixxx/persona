package connectorwire

import "time"

// LarkReplyWatch is an explicit source identity, not a person's display name or a model's Inbox association.
type LarkReplyWatch struct {
	Source           string        `json:"source"`
	Brand            string        `json:"brand"`
	AppID            LarkAppID     `json:"app_id"`
	AccountOpenID    LarkOpenID    `json:"account_open_id"`
	PersonOpenID     LarkOpenID    `json:"person_open_id"`
	ChatID           LarkChatID    `json:"chat_id"`
	ThreadID         LarkThreadID  `json:"thread_id"`
	RequestMessageID LarkMessageID `json:"request_message_id"`
}

// LarkReplyMessage keeps only source identity and time, never conversation text. Before is the exclusive upper
// bound of the source timestamp's precision; an ambiguous minute cannot prove ordering within that minute.
type LarkReplyMessage struct {
	ID         LarkMessageID    `json:"id"`
	SenderID   LarkSenderID     `json:"sender_id"`
	SenderType LarkSenderType   `json:"sender_type"`
	IDType     LarkSenderIDType `json:"id_type"`
	AppID      LarkAppID        `json:"app_id,omitempty"`
	ChatID     LarkChatID       `json:"chat_id"`
	ThreadID   LarkThreadID     `json:"thread_id"`
	URL        string           `json:"url,omitempty"`
	At         time.Time        `json:"at"`
	Before     time.Time        `json:"before"`
}

// LarkReplyObservation is the bounded reader's evidence. Watch echoes the identity actually checked by the source,
// so a peer ignoring a new request field cannot accidentally satisfy a watch. No request or reply is a no-match.
type LarkReplyObservation struct {
	Watch     LarkReplyWatch   `json:"watch"`
	Request   LarkReplyMessage `json:"request"`
	Reply     LarkReplyMessage `json:"reply"`
	CheckedAt time.Time        `json:"checked_at"`
}

// LarkAppID identifies the application used to read a linked Lark topic or bound reply.
type LarkAppID string

// String returns the Lark application ID as it is on the wire.
func (id LarkAppID) String() string { return string(id) }

// LarkOpenID identifies a user within a Lark application.
type LarkOpenID string

// String returns the Lark open ID as it is on the wire.
func (id LarkOpenID) String() string { return string(id) }

// LarkChatID identifies a chat containing a linked Lark topic or bound reply.
type LarkChatID string

// String returns the Lark chat ID as it is on the wire.
func (id LarkChatID) String() string { return string(id) }

// LarkThreadID identifies a topic within a Lark chat.
type LarkThreadID string

// String returns the Lark thread ID as it is on the wire.
func (id LarkThreadID) String() string { return string(id) }

// LarkSenderID identifies the sender of a LarkReplyMessage on the wire.
// Depending on SenderType and IDType it holds a user open_id or an app/bot sender ID.
type LarkSenderID string

// String returns the Lark sender ID as it is on the wire.
func (id LarkSenderID) String() string { return string(id) }

// LarkSenderType classifies the sender of a LarkReplyMessage on the wire ("user" or "app").
// A value this side does not know keeps its raw string on JSON round-trip and is not Valid.
type LarkSenderType string

const (
	LarkSenderTypeUser LarkSenderType = "user"
	LarkSenderTypeApp  LarkSenderType = "app"
)

// LarkSenderTypes lists every known LarkSenderType, in order.
var LarkSenderTypes = []LarkSenderType{
	LarkSenderTypeUser,
	LarkSenderTypeApp,
}

// String returns the sender type as it is on the wire.
func (s LarkSenderType) String() string { return string(s) }

// Valid reports whether s is one of LarkSenderTypes.
func (s LarkSenderType) Valid() bool {
	switch s {
	case LarkSenderTypeUser, LarkSenderTypeApp:
		return true
	default:
		return false
	}
}

// LarkSenderIDType classifies the ID space of LarkReplyMessage.SenderID on the wire ("open_id" or "app_id").
// A value this side does not know keeps its raw string on JSON round-trip and is not Valid.
type LarkSenderIDType string

const (
	LarkSenderIDTypeOpenID LarkSenderIDType = "open_id"
	LarkSenderIDTypeAppID  LarkSenderIDType = "app_id"
)

// LarkSenderIDTypes lists every known LarkSenderIDType, in order.
var LarkSenderIDTypes = []LarkSenderIDType{
	LarkSenderIDTypeOpenID,
	LarkSenderIDTypeAppID,
}

// String returns the sender ID type as it is on the wire.
func (t LarkSenderIDType) String() string { return string(t) }

// Valid reports whether t is one of LarkSenderIDTypes.
func (t LarkSenderIDType) Valid() bool {
	switch t {
	case LarkSenderIDTypeOpenID, LarkSenderIDTypeAppID:
		return true
	default:
		return false
	}
}

// LarkTopicIdentity is empty only when establishing the binding's configured source for the first time.
type LarkTopicIdentity struct {
	Brand         string     `json:"brand"`
	AppID         LarkAppID  `json:"app_id"`
	AccountOpenID LarkOpenID `json:"account_open_id"`
}

// LarkTopicWatch observes activity in an already linked topic.
type LarkTopicWatch struct {
	Identity LarkTopicIdentity `json:"identity"`
	ChatID   LarkChatID        `json:"chat_id"`
	ThreadID LarkThreadID      `json:"thread_id"`
	Since    time.Time         `json:"since"`
}

type LarkTopicObservation struct {
	Watch     LarkTopicWatch     `json:"watch"`
	Messages  []LarkReplyMessage `json:"messages"`
	CheckedAt time.Time          `json:"checked_at"`
}
