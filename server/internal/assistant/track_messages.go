package assistant

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A space conversation's words through the space's own route (assistantwire/track_messages.go): the conversation must
// be one GET /api/v1/assistant/tracks/{slug}/conversations lists to the same caller (an open conversation of that
// space, never one of a space hidden from an extension, never a row its information policy hides), else 404. Reading
// returns only the user's and the assistant's words (extensionMessage); sending is the owner's message, once per
// client_msg_id (sendHandoffTo).

func (s *Service) trackMessageRoutes() {
	s.handle("GET /api/v1/assistant/tracks/{slug}/conversations/{id}/messages", s.trackMessages)
	s.handle("POST /api/v1/assistant/tracks/{slug}/conversations/{id}/messages", s.trackSend)
}

var errTrackConversation = errors.New("no such open conversation in this space")

// trackConversation is conversation id of space slug as the caller is shown it, false when it is not.
func (s *Service) trackConversation(r *http.Request) (proto.Session, bool) {
	ctx := r.Context()
	slug, id := r.PathValue("slug"), r.PathValue("id")
	extension := r.Header.Get(RoleHeader) == roleExtension
	if id == "" {
		return proto.Session{}, false
	}
	if _, ok := s.spaceTrack(ctx, slug); !ok || extension && s.extensionHides(ctx, slug) {
		return proto.Session{}, false
	}
	for _, c := range s.view(ctx, false, slug).Conversations {
		if c.SessionID != id {
			continue
		}
		if c.Archived || c.IsDeleted() || extension && s.extensionHidesConversation(ctx, c) {
			return proto.Session{}, false
		}
		c.MachineID = cmp.Or(c.MachineID, s.settings(ctx).MachineID)
		return c, true
	}
	return proto.Session{}, false
}

func (s *Service) trackMessages(w http.ResponseWriter, r *http.Request) {
	limit := assistantwire.TrackMessagesLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || raw != strconv.Itoa(n) || n < 1 || n > assistantwire.TrackMessagesMaxLimit {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("limit %q must be 1 to %d", raw, assistantwire.TrackMessagesMaxLimit))
			return
		}
		limit = n
	}
	c, ok := s.trackConversation(r)
	if !ok {
		apierr.Write(w, http.StatusNotFound, errTrackConversation)
		return
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	// The latest turns only: each turn holds at least one message, so as many turns as messages are asked for.
	if err := s.call(r.Context(), c.MachineID, DeviceSessionItems,
		map[string]any{"session_id": c.SessionID, "turns": limit, "lazy_images": true}, &page); err != nil {
		apierr.Call(w, err)
		return
	}
	msgs := []assistantwire.AssistantMessage{}
	for _, it := range page.Items {
		msg, ok := extensionMessage(it)
		if !ok {
			continue
		}
		if utf8.RuneCountInString(msg.Text) > assistantwire.TrackMessageTextMax {
			msg.Text, msg.Truncated = clipRunesTo(msg.Text, assistantwire.TrackMessageTextMax), true
		}
		msgs = append(msgs, msg)
	}
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	apierr.WriteJSON(w, assistantwire.TrackMessages{Conversation: trackConversationRow(c), Messages: msgs})
}

func (s *Service) trackSend(w http.ResponseWriter, r *http.Request) {
	var in assistantwire.TrackSend
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" || utf8.RuneCountInString(text) > assistantwire.TrackSendTextMax {
		apierr.Write(w, http.StatusBadRequest, fmt.Errorf("text must be 1 to %d characters", assistantwire.TrackSendTextMax))
		return
	}
	op := strings.TrimSpace(string(in.ClientMsgID))
	if len(op) > assistantwire.TrackSendIDMax || strings.ContainsFunc(op, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		apierr.Write(w, http.StatusBadRequest, fmt.Errorf("client_msg_id must be at most %d printable ASCII bytes", assistantwire.TrackSendIDMax))
		return
	}
	if op == "" {
		op = "space-" + rand.Text()
	}
	c, ok := s.trackConversation(r)
	if !ok {
		apierr.Write(w, http.StatusNotFound, errTrackConversation)
		return
	}
	if err := s.sendHandoffTo(r.Context(), SessionRef{MachineID: c.MachineID, SessionID: c.SessionID}, text, op); err != nil {
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TrackSent{OK: true, ClientMsgID: wireids.ClientMsgID(op), At: time.Now().UTC()})
}

// trackConversationRow is c as GET /api/v1/assistant/tracks/{slug}/conversations lists it.
func trackConversationRow(c proto.Session) assistantwire.TrackConversation {
	return assistantwire.TrackConversation{SessionID: assistantwire.SpaceSessionID(c.SessionID),
		MachineID: assistantwire.SpaceMachineID(c.MachineID), Title: c.Title,
		LastText: clipRunesTo(c.LastText, assistantwire.TrackConversationTextMax), UpdatedAt: c.UpdatedAt, Space: c.Space}
}
