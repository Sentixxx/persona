package conversationtopics

import (
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// TopicID is a topic id as conversationtopics knows it. The zero TopicID is no topic id; ParseTopicID never makes one.
type TopicID struct{ topic string }

// ParseTopicID is the topic id raw names; empty text is invalid.
func ParseTopicID(raw string) (out outcome.Of[TopicID, Fail]) {
	if parts := topicIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(TopicID{topic: raw})
}

// topicIDRule adds what is wrong with raw as a topic id to parts.
func topicIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.topic.empty", "topic")
}

// Wire is the topic id as the wire carries it. Adapters only.
func (x TopicID) Wire() string { return x.topic }

// ConversationID is a conversation id as conversationtopics knows it. The zero ConversationID is no conversation id;
// ParseConversationID never makes one.
type ConversationID struct{ conversation string }

// ParseConversationID is the conversation id raw names; empty text is invalid.
func ParseConversationID(raw string) (out outcome.Of[ConversationID, Fail]) {
	if parts := conversationIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(ConversationID{conversation: raw})
}

// conversationIDRule adds what is wrong with raw as a conversation id to parts.
func conversationIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.conversation.empty", "conversation")
}

// Wire is the conversation id as the wire carries it. Adapters only.
func (c ConversationID) Wire() string { return c.conversation }

// ItemID is an item id as conversationtopics knows it. The zero ItemID is no item id; ParseItemID never makes one.
type ItemID struct{ item string }

// ParseItemID is the item id raw names; empty text is invalid.
func ParseItemID(raw string) (out outcome.Of[ItemID, Fail]) {
	if parts := itemIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(ItemID{item: raw})
}

// itemIDRule adds what is wrong with raw as an item id to parts.
func itemIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.item.empty", "item")
}

// Wire is the item id as the wire carries it. Adapters only.
func (i ItemID) Wire() string { return i.item }

// TodoID is a todo id as conversationtopics knows it. The zero TodoID is no todo id; ParseTodoID never makes one.
type TodoID struct{ todo string }

// ParseTodoID is the todo id raw names; empty text is invalid.
func ParseTodoID(raw string) (out outcome.Of[TodoID, Fail]) {
	if parts := todoIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(TodoID{todo: raw})
}

// todoIDRule adds what is wrong with raw as a todo id to parts.
func todoIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.todo.empty", "todo")
}

// Wire is the todo id as the wire carries it. Adapters only.
func (x TodoID) Wire() string { return x.todo }

// MachineID is a machine id as conversationtopics knows it. The zero MachineID is no machine id; ParseMachineID never
// makes one.
type MachineID struct{ machine string }

// ParseMachineID is the machine id raw names; empty text is invalid.
func ParseMachineID(raw string) (out outcome.Of[MachineID, Fail]) {
	if parts := machineIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(MachineID{machine: raw})
}

// machineIDRule adds what is wrong with raw as a machine id to parts.
func machineIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.machine.empty", "machine")
}

// Wire is the machine id as the wire carries it. Adapters only.
func (m MachineID) Wire() string { return m.machine }

// Title is a title as conversationtopics knows it. The zero Title is no title; ParseTitle never makes one.
type Title struct{ title string }

// ParseTitle is the title raw names; empty text is invalid.
func ParseTitle(raw string) (out outcome.Of[Title, Fail]) {
	if parts := titleRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Title{title: raw})
}

// titleRule adds what is wrong with raw as a title to parts.
func titleRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "conversationtopics.title.empty", "title")
}

// Wire is the title as the wire carries it. Adapters only.
func (x Title) Wire() string { return x.title }

// Resolution is a resolution as conversationtopics knows it. The zero Resolution is no resolution: ParseResolution
// returns it for empty text.
type Resolution struct{ resolution string }

// ParseResolution is the resolution raw names; empty text is the zero Resolution.
func ParseResolution(raw string) Resolution { return Resolution{resolution: raw} }

// Wire is the resolution as the wire carries it. Adapters only.
func (x Resolution) Wire() string { return x.resolution }

// Goal is a goal as conversationtopics knows it. The zero Goal is no goal: ParseGoal returns it for empty text.
type Goal struct{ goal string }

// ParseGoal is the goal raw names; empty text is the zero Goal.
func ParseGoal(raw string) Goal { return Goal{goal: raw} }

// Wire is the goal as the wire carries it. Adapters only.
func (g Goal) Wire() string { return g.goal }

// Space is a space as conversationtopics knows it. The zero Space is the default space: ParseSpace returns it for empty
// text.
type Space struct{ space string }

// ParseSpace is the space raw names; empty text is the zero Space.
func ParseSpace(raw string) Space { return Space{space: raw} }

// Wire is the space as the wire carries it. Adapters only.
func (x Space) Wire() string { return x.space }

// LastError is a last error as conversationtopics knows it. The zero LastError is no error: ParseLastError returns it
// for empty text.
type LastError struct{ lastError string }

// ParseLastError is the last error raw names; empty text is the zero LastError.
func ParseLastError(raw string) LastError { return LastError{lastError: raw} }

// Wire is the last error as the wire carries it. Adapters only.
func (l LastError) Wire() string { return l.lastError }

// Version is a board revision as conversationtopics knows it. The zero Version is no version; ParseVersion never makes one.
type Version struct{ version int64 }

// ParseVersion is a safe, positive PostgreSQL bigint version.
func ParseVersion(raw int64) (out outcome.Of[Version, Fail]) {
	if parts := versionRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Version{version: raw})
}

// versionRule adds what is wrong with raw as a version to parts.
func versionRule(parts []fail.Invalid, raw int64) []fail.Invalid {
	parts = wrong(parts, raw > 0, "conversationtopics.version.not_positive", "version")
	return wrong(parts, raw < 9007199254740991, "conversationtopics.version.too_large", "version")
}

// Wire is the version as the wire carries it. Adapters only.
func (x Version) Wire() int64 { return x.version }
