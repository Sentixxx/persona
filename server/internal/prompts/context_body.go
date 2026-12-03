package prompts

import (
	"html"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// closingTag is anything a reader of a message could take for the end of a context block: either generation,
// any case, spaces around the slash and before '>'.
var closingTag = lazyre.New(`(?i)<\s*/\s*` + compat.ContextPattern() + `\s*>`)

// contextTag matches any literal opening or closing context tag prefix (either generation, any case, optional
// spaces around the slash), even without a closing '>'.
var contextTag = lazyre.New(`(?i)<(\s*/?\s*` + compat.ContextPattern() + `\b)`)

// escapedContextTag matches the entity-escaped form written by ContextBody.
var escapedContextTag = lazyre.New(`(?i)&lt;(\s*/?\s*` + compat.ContextPattern() + `\b)`)

// ContextBody makes text safe to go inside a context block: every literal opening or closing context tag has its
// '<' written as '&lt;' so nothing inside the body can close the block, trigger snapshot stripping, or be rewritten
// by compatibility adapters, while readers can restore the original text losslessly. Replacing '<' with '&lt;'
// never joins surrounding fragments into a new tag, so one linear pass suffices. Templates call it as 'ctx'.
func ContextBody(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return contextTag.ReplaceAllString(s, "&lt;$1")
}

// UnescapeContextBody restores literal context tags escaped by ContextBody.
func UnescapeContextBody(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	return escapedContextTag.ReplaceAllString(s, "<$1")
}

const sessionMentionURL = "persona://session/"

// contextBlockAttr is one name="value" on a context tag, after a space (so data-kind="…" is not kind="…").
var contextBlockAttr = lazyre.New(`(?:^|\s)([a-z_]+)="([^"]*)"`)

// mentionedSession is the session a context tag's attributes quote: kind "context", as the @ menu writes it, and a
// url that is exactly persona://session/<machine>/<session>. A forward (kind "forward", a url with ?at=) and any other
// block are not mentions, nor a tag that gives an attribute twice.
func mentionedSession(tag string) (machine, session string, ok bool) {
	attrs := map[string]string{}
	for _, a := range contextBlockAttr.FindAllStringSubmatch(tag, -1) {
		if _, twice := attrs[a[1]]; twice {
			return "", "", false
		}
		attrs[a[1]] = html.UnescapeString(a[2])
	}
	address, found := strings.CutPrefix(attrs["url"], sessionMentionURL)
	if attrs["kind"] != "context" || !found {
		return "", "", false
	}
	machine, session, found = strings.Cut(address, "/")
	if !found || !plainMentionID(machine) || !plainMentionID(session) {
		return "", "", false
	}
	return machine, session, true
}

// plainMentionID: an id the note can quote as it is, inside quotes and JSON: at most 200 bytes, without space,
// control characters, quotes, backslashes, angle brackets, &, or a url's / ? #.
func plainMentionID(id string) bool {
	return id != "" && len(id) <= 200 && !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("\"'`\\<>&/?#", r)
	})
}

// SessionMentionQuote names the session in a composer context block and locates the block's body.
type SessionMentionQuote struct {
	MachineID, SessionID string
	BodyStart, BodyEnd   int
}

// SessionMentions recognizes only session quotes in the leading context blocks.
func SessionMentions(text string) []SessionMentionQuote {
	if !strings.Contains(text, sessionMentionURL) {
		return nil
	}
	blocks, _ := compat.FindLeadingContextBlocks(text)
	if len(blocks) == 0 {
		return nil
	}
	var mentions []SessionMentionQuote
	for _, blk := range blocks {
		if machine, session, ok := mentionedSession(blk.Attrs()); ok {
			mentions = append(mentions, SessionMentionQuote{machine, session, blk.OpenEnd(), blk.CloseAt()})
		}
	}
	return mentions
}
