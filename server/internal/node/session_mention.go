package node

// A conversation the user quoted with @, made reachable for the Agent that reads the quote (#13831). Every client
// writes the session picked in the composer's @ menu as a leading <persona-context kind="context"> block whose url is
// that session's address, persona://session/<machine>/<session> (web lib/mentions.ts sessionQuote, iOS
// PromptItems.quote, Android sessionQuote). The block itself says only the session's title, folder and last words.
// Before an Agent gets the message, the block's body gains the address and how to read more of that conversation or
// write to it through A2A (prompts agents/session_mention, in the owner's language): the Persona tools, or, for a
// harness without the Persona MCP tools, this node's program run from a terminal, named by its path as the task
// handoff names it (personad is not always on an Agent's PATH). The chip the apps draw from the block is unchanged;
// the note shows where the block is opened.

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionMentionURL starts a quoted session's address.
const sessionMentionURL = "persona://session/"

// sessionNotes renders the notes of one message: the owner's language (the manager's prompt_language) and the node's
// program as a JSON string ("" when it has no absolute path).
type sessionNotes struct {
	language   string
	executable string
}

func newSessionNotes(language, program string) sessionNotes {
	notes := sessionNotes{language: language}
	if proto.NodeAbs(program) {
		encoded, _ := json.Marshal(program)
		notes.executable = string(encoded)
	}
	return notes
}

func (s sessionNotes) note(language, machine, session string) string {
	return prompts.RenderSessionMention(prompts.SessionMention{Language: language, Machine: machine, Session: session, Executable: s.executable})
}

// withSessionMentions is text for Agent session id with each leading session quote noted; text as it is for the
// assistant's conversations and guests, which read quotes with their own tools, and for a message with none. It runs
// for every session.send before any path takes the message (node.go handleMethod: a pane herdr types into, a
// runtime's session, the node's own send) and before the send is recorded for its echo, so the transcript's line is
// the text recorded.
func (n *Node) withSessionMentions(ctx context.Context, id, text string) string {
	isGuest, _, _, _, _ := n.guestSessionInfo(id, "")
	if !strings.Contains(text, sessionMentionURL) || n.isAssistantSession(id) || isGuest {
		return text
	}
	return newSessionNotes(agentPromptLanguage(ctx), cmp.Or(n.bin, n.exe)).apply(text)
}

// apply is text with the body of each leading session quote ending in its note. A quote that has its note already
// (sent again: an edited or compacted resend) keeps it alone, in whichever language it was written.
func (s sessionNotes) apply(text string) string {
	var b strings.Builder
	offset := 0
	for _, mention := range prompts.SessionMentions(text) {
		body := text[mention.BodyStart:mention.BodyEnd]
		if s.noted(body, mention.MachineID, mention.SessionID) {
			continue
		}
		b.WriteString(text[offset:mention.BodyStart])
		b.WriteString(strings.TrimRight(body, "\r\n"))
		b.WriteString("\n\n")
		b.WriteString(s.note(s.language, mention.MachineID, mention.SessionID))
		b.WriteByte('\n')
		offset = mention.BodyEnd
	}
	if offset == 0 {
		return text
	}
	b.WriteString(text[offset:])
	return b.String()
}

// noted: body holds this session's note in any of the languages it is written in.
func (s sessionNotes) noted(body, machine, session string) bool {
	for _, language := range []string{"", "English", "日本語"} {
		if strings.Contains(body, s.note(language, machine, session)) {
			return true
		}
	}
	return false
}
