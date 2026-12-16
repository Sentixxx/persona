package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The front conversation's runtime is the manager: devices.call hands every node call for a front id to teamCall
// (bus.go), which answers it from the front's durable history and runs its turns (team_turn.go). Its events reach the
// apps as a node's would: session.items with the new items, session.delta with the whole visible text so far while a
// reply streams and "" once the reply is in the history.

// teamHistory is the generation every front's history is stored under.
func teamHistory(id string) string { return "team:" + id }

// teamPageLimit bounds one session.items page of a front.
const teamPageLimit = 500

// teamCall answers machine's node call method for a front conversation; handled is false for any other session.
func (s *Service) teamCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(raw, &p) != nil || !strings.HasPrefix(p.SessionID, teamSessionPrefix) {
		return nil, false, nil
	}
	front := s.teamFront(ctx, machine, p.SessionID)
	if front == nil {
		return nil, false, nil
	}
	switch method {
	case "session.watch", "session.unwatch":
		return json.RawMessage(`{}`), true, nil
	case "session.send":
		out, err := s.teamSend(ctx, front, raw)
		return out, true, err
	case DeviceSessionItems:
		out, err := s.teamItems(ctx, front, raw)
		return out, true, err
	case "session.item":
		out, err := s.teamItem(ctx, front, raw)
		return out, true, err
	case "session.interrupt":
		s.teamInterrupt(front.ID)
		return json.RawMessage(`{"ok":true}`), true, nil
	}
	return nil, true, &rpc.Error{Code: "unsupported", Message: i18n.T(s.lang(ctx), "assistant-team.unsupported"),
		Data: json.RawMessage(`{"delivered":"none"}`)}
}

// teamSend takes the owner's message into the front: it is in the history when the call returns (a retry of its
// client_msg_id finds it there and changes nothing), and the turn that answers it runs on its own.
func (s *Service) teamSend(ctx context.Context, front *db.TeamConversation, raw json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Text        string            `json:"text"`
		ClientMsgID string            `json:"client_msg_id"`
		Images      []json.RawMessage `json:"images"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	lang := s.lang(ctx)
	// The front keeps every message whole (conversation_items keeps a row whole up to MaxItemBytes) and reads text only:
	// what it could not keep or read is refused before it is taken, never cut afterwards.
	if len(in.Images) > 0 {
		return nil, &rpc.Error{Code: "bad_request", Message: i18n.T(lang, "assistant-team.text_only"), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return nil, &rpc.Error{Code: "bad_request", Message: "text is required", Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	item := proto.Item{ID: "team-item-" + randomHex(8), Role: "user", Kind: proto.KindText, Text: in.Text, ClientMsgID: in.ClientMsgID, TS: time.Now().UTC()}
	if !teamItemFits(item) {
		return nil, &rpc.Error{Code: "bad_request", Message: i18n.T(lang, "assistant-team.too_long"), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	if _, err := s.teamAppend(ctx, front, item); errors.Is(err, errTeamSeen) {
		return json.RawMessage(`{}`), nil // a retry of a message the front has: nothing changes
	} else if err != nil {
		return nil, &rpc.Error{Code: "unavailable", Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	s.teamStartTurn(front.ID, teamTriggerUser)
	return json.RawMessage(`{}`), nil
}

// teamItemFits: it is kept whole in one conversation_items row (conversationlog.Bound cuts a larger one to a preview).
func teamItemFits(it proto.Item) bool {
	it.Seq = 1 << 30 // the widest seq it may get
	row, err := conversationlog.Bound(it)
	return err == nil && row.Complete
}

// teamTail is the front's newest items (at most limit, oldest first) and its last seq.
func (s *Service) teamTail(ctx context.Context, front *db.TeamConversation, limit int) ([]proto.Item, int, error) {
	st := s.teamDB()
	if st == nil {
		return nil, 0, errTeamUnavailable
	}
	h, err := st.ConversationHistory(ctx, front.MachineID, front.ID)
	if err != nil || h == nil || h.History != teamHistory(front.ID) {
		return nil, 0, err
	}
	tail := 0
	if h.TailSeq != nil {
		tail = *h.TailSeq
	}
	rows, err := st.ConversationItems(ctx, front.MachineID, front.ID, h.History, 0, tail, limit, true)
	if err != nil {
		return nil, 0, err
	}
	out := make([]proto.Item, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Item)
	}
	return out, tail, nil
}

// errTeamSeen: the front already has the owner's message with this client_msg_id.
var errTeamSeen = errors.New("the front already has this message")

// teamSeenWindow is how many of the newest items a retried send is looked for in.
const teamSeenWindow = 500

// teamAppend adds it to the front's history as its next item and tells the apps. The item gets its id, seq and time.
func (s *Service) teamAppend(ctx context.Context, front *db.TeamConversation, it proto.Item) (proto.Item, error) {
	st := s.teamDB()
	if st == nil {
		return proto.Item{}, errTeamUnavailable
	}
	lock := s.team.writeLock(front.ID)
	lock.Lock()
	defer lock.Unlock()
	h, err := st.ConversationHistory(ctx, front.MachineID, front.ID)
	if err != nil {
		return proto.Item{}, err
	}
	history, expected, last := teamHistory(front.ID), "", 0
	if h != nil {
		expected = h.History
		if h.History == history && h.TailSeq != nil {
			last = *h.TailSeq
		}
	}
	if it.ClientMsgID != "" && last > 0 {
		// Checked under the same lock as the write: two tries of one message cannot both get in.
		rows, err := st.ConversationItems(ctx, front.MachineID, front.ID, history, 0, last, teamSeenWindow, true)
		if err != nil {
			return proto.Item{}, err
		}
		for _, r := range rows {
			if r.Item.ClientMsgID == it.ClientMsgID {
				return r.Item, errTeamSeen
			}
		}
	}
	it.Seq = last + 1
	if it.ID == "" {
		it.ID = "team-item-" + randomHex(8)
	}
	if it.TS.IsZero() {
		it.TS = time.Now().UTC()
	}
	if err := st.PutConversationPage(ctx, db.ConversationPage{MachineID: front.MachineID, SessionID: front.ID, History: history,
		ExpectedHistory: expected, FromSeq: last, ThroughSeq: it.Seq, Tail: true, Items: []proto.Item{it}}); err != nil {
		return proto.Item{}, err
	}
	s.teamEmit(front, "session.items", map[string]any{"session_id": front.ID, "items": []proto.Item{it}, "history": history,
		"from_seq": last, "to_seq": it.Seq, "committed_to_seq": it.Seq})
	return it, nil
}

// teamEmit sends one of the front's events to the hub as its machine's node event.
func (s *Service) teamEmit(front *db.TeamConversation, event string, value any) {
	raw, err := json.Marshal(value)
	if err != nil || s.hub == nil {
		return
	}
	s.hub.Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: front.MachineID, Event: event, Params: raw})
}

// teamLive tells the apps the reply streaming so far: the whole visible text, "" once it is in the history.
func (s *Service) teamLive(front *db.TeamConversation, text string) {
	s.teamEmit(front, "session.delta", map[string]any{"session_id": front.ID, "text": text})
}

// teamItems is one session.items page of the front: the newest turns (turns / limit), those before before_seq, or
// those after after_seq (a reconnect's catch-up, oldest first, more_after while more follow).
func (s *Service) teamItems(ctx context.Context, front *db.TeamConversation, raw json.RawMessage) (json.RawMessage, error) {
	var p historyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
	}
	st := s.teamDB()
	if st == nil {
		return nil, errTeamUnavailable
	}
	history := teamHistory(front.ID)
	page := historyPage{Items: []proto.Item{}, History: history}
	h, err := st.ConversationHistory(ctx, front.MachineID, front.ID)
	if err != nil {
		return nil, err
	}
	tail := 0
	if h != nil && h.History == history && h.TailSeq != nil {
		tail = *h.TailSeq
	}
	limit := teamPageLimit
	if p.Limit > 0 && p.Limit < limit {
		limit = p.Limit
	}
	var rows []proto.Item
	switch {
	case tail == 0:
	case p.After != nil:
		got, err := st.ConversationItems(ctx, front.MachineID, front.ID, history, *p.After, tail, limit+1, false)
		if err != nil {
			return nil, err
		}
		rows = teamItemsOf(got)
		if len(rows) > limit {
			rows, page.MoreAfter = rows[:limit], true
		}
	default:
		through := tail
		if p.Before != nil {
			through = *p.Before - 1
		}
		got, err := st.ConversationItems(ctx, front.MachineID, front.ID, history, 0, through, limit, true)
		if err != nil {
			return nil, err
		}
		rows = teamItemsOf(got)
		if p.Turns > 0 && p.Before == nil {
			rows = teamLastTurns(rows, p.Turns)
		}
		more := len(rows) > 0 && rows[0].Seq > 1
		page.HasMore = &more
	}
	page.Items = append(page.Items, rows...)
	if len(rows) > 0 {
		from, to := rows[0].Seq-1, rows[len(rows)-1].Seq
		page.FromSeq, page.ToSeq = &from, &to
	} else {
		page.ToSeq = &tail
	}
	committed := tail
	page.CommittedToSeq = &committed
	return json.Marshal(page)
}

func teamItemsOf(rows []conversationlog.Item) []proto.Item {
	out := make([]proto.Item, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Item)
	}
	return out
}

// teamLastTurns keeps the items from the n-th last owner message on.
func teamLastTurns(items []proto.Item, n int) []proto.Item {
	seen := 0
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Role == "user" && items[i].Injected == nil {
			seen++
			if seen == n {
				return items[i:]
			}
		}
	}
	return items
}

// teamItem is one item of the front by id.
func (s *Service) teamItem(ctx context.Context, front *db.TeamConversation, raw json.RawMessage) (json.RawMessage, error) {
	var p historyParams
	if err := json.Unmarshal(raw, &p); err != nil || p.ItemID == "" {
		return nil, &rpc.Error{Code: "bad_request", Message: "item_id is required"}
	}
	st := s.teamDB()
	if st == nil {
		return nil, errTeamUnavailable
	}
	row, err := st.ConversationItem(ctx, front.MachineID, front.ID, teamHistory(front.ID), p.ItemID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, &rpc.Error{Code: "not_found", Message: "no such item"}
	}
	return json.Marshal(row.Item)
}
