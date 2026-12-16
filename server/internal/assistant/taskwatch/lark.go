package taskwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// TopicReader reads one chat topic's human messages since a checkpoint (the chat connector's bounded topic reader:
// newest first, never message bodies, the reading account's own messages and bots left out).
type TopicReader func(ctx context.Context, w connectorwire.LarkTopicWatch) (connectorwire.LarkTopicObservation, error)

// TopicLink builds the source link of one message in a topic for the event summary; nil leaves links out.
type TopicLink func(id connectorwire.LarkTopicIdentity, chat, thread, message string) string

// LarkThread watches one root topic (thread) of a chat for new replies: only that topic is read, from the saved
// checkpoint on, never the whole chat.
//
// Target: {"chat_id": "...", "thread_id": "...", "root_message_id": "..."} (root_message_id is informational), or
// {"url": "<topic link with open_chat_id and open_thread_id>"}. Condition: on ["reply"] (the default); exclude_senders
// drops replies from those sender IDs. The account that reads is never counted (the reader leaves it out).
type LarkThread struct {
	read TopicReader
	link TopicLink
}

// NewLarkThread reads topics with read and links messages with link (nil: no links).
func NewLarkThread(read TopicReader, link TopicLink) LarkThread {
	return LarkThread{read: read, link: link}
}

type larkTarget struct {
	ChatID        string `json:"chat_id"`
	ThreadID      string `json:"thread_id"`
	RootMessageID string `json:"root_message_id,omitempty"`
}

// larkCursor is the checkpoint: messages at or after Since whose ID is not in Seen are new. A nil Seen means the
// baseline was not read yet.
type larkCursor struct {
	Since    time.Time                       `json:"since"`
	Identity connectorwire.LarkTopicIdentity `json:"identity,omitzero"`
	Seen     []string                        `json:"seen"`
}

// maxSeen bounds the IDs kept at one checkpoint instant.
const maxSeen = 200

// Kind is lark_thread.
func (LarkThread) Kind() string { return KindLarkThread }

// Normalize checks the topic's identifiers.
func (LarkThread) Normalize(raw json.RawMessage, cond Condition) (json.RawMessage, string, error) {
	var in struct {
		larkTarget
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, "", fmt.Errorf("target: %w", err)
	}
	t := in.larkTarget
	t.ChatID, t.ThreadID, t.RootMessageID = strings.TrimSpace(t.ChatID), strings.TrimSpace(t.ThreadID), strings.TrimSpace(t.RootMessageID)
	if link := strings.TrimSpace(in.URL); link != "" {
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return nil, "", errors.New("target.url: an https topic link with open_chat_id and open_thread_id")
		}
		q := u.Query()
		chat, thread := q.Get("open_chat_id"), q.Get("open_thread_id")
		if chat == "" || thread == "" || t.ChatID != "" && t.ChatID != chat || t.ThreadID != "" && t.ThreadID != thread {
			return nil, "", errors.New("target.url: names no topic, or another topic than chat_id/thread_id")
		}
		t.ChatID, t.ThreadID = chat, thread
	}
	if !opaqueID(t.ChatID) || !opaqueID(t.ThreadID) || t.RootMessageID != "" && !opaqueID(t.RootMessageID) {
		return nil, "", errors.New("target: chat_id and thread_id (letters, digits, '_' or '-'; root_message_id optional) are required")
	}
	for _, on := range cond.On {
		if on != "reply" {
			return nil, "", fmt.Errorf("condition.on %q: a thread watch knows only reply", on)
		}
	}
	for _, s := range cond.ExcludeSenders {
		if !opaqueID(s) {
			return nil, "", fmt.Errorf("condition.exclude_senders %q: not a sender ID", s)
		}
	}
	out, err := json.Marshal(t)
	return out, t.ChatID + "/" + t.ThreadID, err
}

// Observe reads the topic from the checkpoint and reports the replies that are new since it.
func (l LarkThread) Observe(ctx context.Context, w Watch, now time.Time) (Observation, error) {
	if l.read == nil {
		return Observation{}, errors.New("the chat topic reader is unavailable")
	}
	var t larkTarget
	if err := json.Unmarshal(w.Target, &t); err != nil {
		return Observation{}, err
	}
	var c larkCursor
	if len(w.Cursor) > 0 {
		if err := json.Unmarshal(w.Cursor, &c); err != nil {
			return Observation{}, fmt.Errorf("cursor: %w", err)
		}
	}
	if c.Since.IsZero() {
		// Source times have minute precision: the binding's minute is the first checkpoint.
		c.Since = w.CreatedAt.UTC().Truncate(time.Minute)
	}
	watch := connectorwire.LarkTopicWatch{Identity: c.Identity, ChatID: connectorwire.LarkChatID(t.ChatID),
		ThreadID: connectorwire.LarkThreadID(t.ThreadID), Since: c.Since}
	o, err := l.read(ctx, watch)
	if err != nil {
		return Observation{}, err
	}
	if err := checkTopicObservation(watch, o, now); err != nil {
		return Observation{}, err
	}
	c.Identity = o.Watch.Identity
	if c.Seen == nil {
		// Baseline: what is visible at the checkpoint's own minute was there when the watch was bound.
		c.Seen = []string{}
		for _, m := range o.Messages {
			if m.At.Equal(c.Since) && !slices.Contains(c.Seen, m.ID.String()) {
				c.Seen = append(c.Seen, m.ID.String())
			}
		}
	}
	var fresh []connectorwire.LarkReplyMessage
	for _, m := range o.Messages {
		if m.At.Before(c.Since) || m.At.Equal(c.Since) && slices.Contains(c.Seen, m.ID.String()) {
			continue
		}
		if slices.Contains(w.Condition.ExcludeSenders, m.SenderID.String()) {
			continue
		}
		fresh = append(fresh, m)
	}
	// Move the checkpoint to the newest message seen at all (excluded senders included), so nothing is read twice.
	latest := c.Since
	for _, m := range o.Messages {
		if m.At.After(latest) {
			latest = m.At
		}
	}
	if latest.After(c.Since) {
		c.Since, c.Seen = latest, []string{}
	}
	for _, m := range o.Messages {
		if m.At.Equal(c.Since) && !slices.Contains(c.Seen, m.ID.String()) {
			c.Seen = append(c.Seen, m.ID.String())
		}
	}
	if len(c.Seen) > maxSeen {
		return Observation{}, errors.New("the topic exceeds the checkpoint bound")
	}
	cursor, err := json.Marshal(c)
	if err != nil {
		return Observation{}, err
	}
	if len(fresh) == 0 {
		return Observation{Cursor: cursor}, nil
	}
	slices.SortFunc(fresh, func(a, b connectorwire.LarkReplyMessage) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	last := fresh[len(fresh)-1]
	var b strings.Builder
	fmt.Fprintf(&b, "%d new %s in the bound topic (chat %s, thread %s):", len(fresh), plural(len(fresh), "reply", "replies"), t.ChatID, t.ThreadID)
	shown := fresh[max(0, len(fresh)-5):]
	for _, m := range shown {
		fmt.Fprintf(&b, "\n- %s at %s (message %s)", m.SenderID, m.At.UTC().Format(time.RFC3339), m.ID)
		if l.link != nil {
			if link := l.link(c.Identity, t.ChatID, t.ThreadID, m.ID.String()); link != "" {
				b.WriteString(" " + link)
			}
		}
	}
	if len(fresh) > len(shown) {
		fmt.Fprintf(&b, "\n- and %d earlier", len(fresh)-len(shown))
	}
	b.WriteString("\nRead the topic for what was said: this is a source receipt, not an owner decision.")
	return Observation{Cursor: cursor, Event: &Event{
		Key:     KindLarkThread + ":" + t.ChatID + "/" + t.ThreadID + "/" + last.ID.String(),
		Summary: b.String(),
		Changes: []Change{{Field: "replies", To: strconv.Itoa(len(fresh))}, {Field: "last_message", To: last.ID.String()}},
	}}, nil
}

func checkTopicObservation(w connectorwire.LarkTopicWatch, o connectorwire.LarkTopicObservation, now time.Time) error {
	id := o.Watch.Identity
	if o.Watch.ChatID != w.ChatID || o.Watch.ThreadID != w.ThreadID || !o.Watch.Since.Equal(w.Since) ||
		w.Identity != (connectorwire.LarkTopicIdentity{}) && id != w.Identity || !opaqueID(id.AccountOpenID.String()) {
		return errors.New("the topic reader answered for another topic or identity")
	}
	if o.CheckedAt.IsZero() || o.CheckedAt.After(now.Add(time.Minute)) || len(o.Messages) > maxSeen {
		return errors.New("the topic reader's answer is out of bounds")
	}
	for _, m := range o.Messages {
		if !opaqueID(m.ID.String()) || !opaqueID(m.SenderID.String()) || m.ChatID != w.ChatID || m.ThreadID != w.ThreadID ||
			connectorwire.LarkOpenID(m.SenderID) == id.AccountOpenID || m.At.IsZero() || !m.Before.After(m.At) {
			return errors.New("the topic reader returned a message outside the bound topic")
		}
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
