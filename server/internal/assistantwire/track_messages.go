package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// A space conversation's words for an extension with the spaces scope
// (docs/protocol/protocol.md, "REST (App → hub)"): an app that cannot open a space's conversation natively from an
// extension page (iPhone builds before the row-tap handoff) reads its latest words and writes the owner's next
// message there, through the extension's own page. Only an open conversation of that space, and only what the
// extension's information policy shows.

var trackMessageRoutes = []string{
	"GET /api/v1/assistant/tracks/{slug}/conversations/{id}/messages",
	"POST /api/v1/assistant/tracks/{slug}/conversations/{id}/messages",
}

func init() { Routes = append(Routes, trackMessageRoutes...) }

// TrackMessagesLimit is how many of the latest messages GET …/messages answers by default; TrackMessagesMaxLimit the
// most its limit may ask for; TrackMessageTextMax the most runes one message's text carries.
const (
	TrackMessagesLimit    = 20
	TrackMessagesMaxLimit = 50
	TrackMessageTextMax   = 4000
	// TrackSendTextMax is the most runes a message sent through POST …/messages may have; TrackSendIDMax the most
	// bytes of its client_msg_id.
	TrackSendTextMax = 8000
	TrackSendIDMax   = 128
)

// TrackMessages is GET /api/v1/assistant/tracks/{slug}/conversations/{id}/messages's answer: the conversation's row
// and its latest words, the user's and the assistant's, in time order.
type TrackMessages struct {
	Conversation TrackConversation  `json:"conversation"`
	Messages     []AssistantMessage `json:"messages"`
}

// TrackSend is POST /api/v1/assistant/tracks/{slug}/conversations/{id}/messages's body: the owner's message and the
// id that keeps a retried request from sending it twice.
type TrackSend struct {
	Text        string              `json:"text"`
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id,omitempty"`
}

// TrackSent is POST …/messages's answer: the message was handed to the conversation's computer.
type TrackSent struct {
	OK          bool                `json:"ok"`
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id"`
	At          time.Time           `json:"at"`
}
