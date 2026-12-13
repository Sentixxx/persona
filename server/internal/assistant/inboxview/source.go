package inboxview

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func ExternalNode(kind, id string) assistantwire.ExternalRefNode {
	if id == "" {
		return assistantwire.ExternalRefNode{}
	}
	return assistantwire.ExternalRefNode{Kind: assistantwire.ExternalRefKind(kind), ID: assistantwire.ExternalRefID(id)}
}

func LarkRef(feed string, account int, thing connector.InboxThing) assistantwire.ExternalRef {
	ref := assistantwire.ExternalRef{Provider: "lark"}
	chat, topic := feed, ""
	if account > 1 {
		ref.Channel = assistantwire.ExternalChannelID(strconv.Itoa(account))
	}
	if rest, ok := strings.CutPrefix(thing.Thread, "larkcli:chat:"); ok {
		rest, _, _ = strings.Cut(rest, ":release:")
		rest, _, _ = strings.Cut(rest, ":handoff:")
		chat, topic, _ = strings.Cut(rest, ":thread:")
	}
	if u, err := url.Parse(thing.OpenURL); err == nil && u.Scheme == "https" && u.User == nil &&
		(u.Host == "applink.feishu.cn" || u.Host == "applink.larksuite.com") && u.Path == "/client/thread/open" {
		q := u.Query()
		if linkedChat := q.Get("open_chat_id"); linkedChat != "" && (chat == "" || chat == linkedChat) {
			chat, topic = linkedChat, q.Get("open_thread_id")
		}
	}
	if tagged := ThingTag(thing.Tags, connector.TagChat); tagged != "" && (chat == "" || !strings.HasPrefix(chat, "oc_")) {
		chat = tagged
	}
	if chat == "" {
		if raw, ok := strings.CutPrefix(thing.Thread, "chat:"); ok {
			if account, feed, found := strings.Cut(raw, ":"); found {
				if n, err := strconv.Atoi(account); err == nil && n > 1 {
					ref.Channel, raw = assistantwire.ExternalChannelID(account), feed
				}
			}
			chat = raw
		}
	}
	// The direct `larkx` connector keys a topic-group post or threaded reply as "<chat_id>:<root_msg_id>" while
	// DMs and top-level messages use just "<chat_id>" (#26194). The chat id is already resolved from the chat tag
	// (or the thread's first segment); extract the trailing topic/root id so the canonical chat/thread ref expands
	// to the chat-container path that chat-level external watches match. larkcli control suffixes
	// (:release:/:handoff:) are owned by the prefix parsing above and never reach this with an empty topic.
	if topic == "" {
		switch {
		case chat != "":
			if rest, ok := strings.CutPrefix(thing.Thread, chat+":"); ok && rest != "" && !isLarkControlSegment(rest) {
				topic = rest
			}
		case !strings.HasPrefix(thing.Thread, "larkcli:") && !strings.HasPrefix(thing.Thread, "sub:"):
			if head, tail, ok := strings.Cut(thing.Thread, ":"); ok && head != "" && tail != "" && !isLarkControlSegment(tail) {
				chat, topic = head, tail
			}
		}
	}
	ref.Container, ref.Item = ExternalNode("chat", chat), ExternalNode("thread", topic)
	return ref
}

// isLarkControlSegment reports whether a thread suffix is a larkcli lifecycle control marker rather than a topic id.
func isLarkControlSegment(seg string) bool {
	return strings.HasPrefix(seg, "release:") || strings.HasPrefix(seg, "handoff:") || seg == "release" || seg == "handoff"
}

func GitHubRef(thing connector.InboxThing) assistantwire.ExternalRef {
	// The notification's own object, or the PR associated with its CI
	// branch, comes from source metadata. A URL in the message is just text.
	raw := ThingTag(thing.Tags, connector.TagExternalObject)
	if raw == "" {
		raw = thing.URL
	}
	if raw == "" {
		raw = thing.OpenURL
	}
	ref := assistantwire.ExternalRef{Provider: "github"}
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Host != "" && u.RawPath == "" {
		ref.Channel = assistantwire.ExternalChannelID(u.Scheme + "://" + u.Host)
		path := strings.Trim(u.Path, "/")
		if strings.EqualFold(u.Hostname(), "api.github.com") {
			path = strings.TrimPrefix(path, "repos/")
		}
		parts := strings.Split(path, "/")
		if len(parts) >= 2 {
			ref.Container = ExternalNode("repository", parts[0]+"/"+parts[1])
		}
		if len(parts) >= 4 {
			switch parts[2] {
			case "pull", "pulls":
				ref.Item = ExternalNode("pull_request", parts[3])
			case "issues":
				ref.Item = ExternalNode("issue", parts[3])
			}
		}
	}
	if ref.Container == (assistantwire.ExternalRefNode{}) {
		repo := ThingTag(thing.Tags, connector.TagRepo)
		if repo == "" {
			repo, _, _ = strings.Cut(thing.Thread, "#")
			if _, err := repositorywire.Parse("https://github.com/"+repo, "github"); err != nil {
				repo = ""
			}
		}
		ref.Container = ExternalNode("repository", repo)
	}
	return ref
}

func ThingTag(tags []connector.Tag, key string) string {
	for _, tag := range tags {
		if tag.Key == key {
			return tag.Value
		}
	}
	return ""
}

func SourceRef(
	source, via, postSource string,
	hasMail bool, mailAccountID, mailMailbox, mailThread string,
	hasLark bool, larkFeedID string, larkAccountID int,
	thing connector.InboxThing,
) assistantwire.ExternalRef {
	var ref assistantwire.ExternalRef
	provider := source
	// A recipe that retains a provider's own inbox envelope can report the
	// same object as its direct connector. Recipe-generated rows have their own source.
	thread, subscription := strings.CutPrefix(thing.Thread, "sub:"+source+":")
	if !subscription && via != "" {
		provider = via
	}
	switch {
	case hasMail:
		ref = assistantwire.ExternalRef{
			Provider:  "mail",
			Channel:   assistantwire.ExternalChannelID(mailAccountID),
			Container: ExternalNode("mailbox", mailMailbox),
			Item:      ExternalNode("thread", mailThread),
		}
	case hasLark || provider == "lark" || provider == "feishu" || provider == "larkcli" || provider == "larkx":
		if provider == "larkx" && larkFeedID == "" && !strings.Contains(thing.Thread, ":") {
			larkFeedID = thing.Thread
		}
		ref = LarkRef(larkFeedID, larkAccountID, thing)
	case provider == "github":
		ref = GitHubRef(thing)
	default:
		if source != postSource && thread != "" {
			if subscription {
				provider = "subscription"
			}
			ref = assistantwire.ExternalRef{
				Provider:  assistantwire.ExternalProvider(provider),
				Container: ExternalNode("source", source),
				Item:      ExternalNode("item", thread),
			}
		}
	}
	return ref
}

// ExternalEventIDs returns stable source event identifiers for an Inbox arrival, falling back to last.
// GitHub's notification cursor can hold multiple comments at the same timestamp and an account epoch
// used for reply authorization; neither is a comment id.
func ExternalEventIDs(path []assistantwire.ExternalRef, last, mailMessageID string, mailGeneration uint32, larkReplyTo, connectorURL string) []string {
	if len(path) == 0 {
		return nil
	}
	switch path[0].Provider {
	case "mail":
		if id := strings.Trim(mailMessageID, "<> \r\n\t"); id != "" {
			return []string{"message:" + id}
		}
		if last != "" {
			return []string{"uid:" + strconv.FormatUint(uint64(mailGeneration), 10) + ":" + last}
		}
	case "lark":
		if strings.HasPrefix(larkReplyTo, "om_") {
			return []string{larkReplyTo}
		}
	case "github":
		if cursor, epoch, ok := strings.Cut(last, "#"); ok {
			if _, err := strconv.ParseUint(epoch, 10, 64); err == nil {
				last = cursor
			}
		}
		if raw, ok := strings.CutPrefix(last, "gh-message:"); ok {
			var head struct{ IDs []string }
			if json.Unmarshal([]byte(raw), &head) == nil && len(head.IDs) != 0 {
				slices.Sort(head.IDs)
				return slices.Compact(head.IDs)
			}
		}
		if connectorURL != "" {
			if u, err := url.Parse(connectorURL); err == nil {
				if id := githubExternalCommentID(u.Fragment); id != "" {
					return []string{id}
				}
			}
		}
	}
	if last == "" {
		return nil
	}
	return []string{last}
}

func githubExternalCommentID(fragment string) string {
	for _, part := range []struct{ prefix, kind string }{
		{"issuecomment-", "comment:"}, {"pullrequestreview-", "review:"}, {"discussion_r", "review-comment:"},
	} {
		if raw, ok := strings.CutPrefix(fragment, part.prefix); ok {
			if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
				return part.kind + strconv.FormatUint(id, 10)
			}
		}
	}
	return ""
}
