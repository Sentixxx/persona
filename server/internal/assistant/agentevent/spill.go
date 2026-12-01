// Package agentevent holds the pure rules for what the manager puts into a running Agent's context besides its
// owner's own words (docs/assistant/agent-work.md, "Agent event delivery"): how a long event text is cut to a preview
// whose full text stays retrievable (spill), which queued events go out together in one batch, how an Agent's sampled
// screen is reduced to a progress fingerprint, and how a stalled lead is escalated. It reads no clock, store or
// network; the assistant package supplies each of them.
//
//persona:layer library
package agentevent

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits a caller may configure, in runes. A configured value outside its bounds is replaced by the nearest bound;
// nothing configures a limit off.
const (
	DefaultEventRunes = 700
	MinEventRunes     = 200
	MaxEventRunes     = 20000
	DefaultBriefRunes = 6000
	MinBriefRunes     = 1000
	MaxBriefRunes     = 50000
	DefaultBatchMax   = 20
	MinBatchMax       = 1
	MaxBatchMax       = 50
)

// minPreviewRunes is the shortest body preview Spill keeps, so a long tail cannot cut the event's own words to nothing.
const minPreviewRunes = 80

// wordBackoff is how far back from the hard cut Spill looks for a line or word boundary, as a share of the preview:
// a boundary further back would throw away too much of what fits.
const wordBackoff = 5 // 1/5 of the preview

// Clamp is v held to [lo, hi], with def for a value that was not set (nil).
func Clamp(v *int, def, lo, hi int) int {
	if v == nil {
		return def
	}
	return min(max(*v, lo), hi)
}

// Spill is what an Agent receives for an event whose body and tail together exceed limit runes: the body cut to a
// preview that ends on pointer (one line naming where the full text is), then the tail unchanged. The tail is the
// protocol section the system appends (how to report back, the closeout form): it is never cut, so the Agent keeps its
// instructions however long the event was. Within the limit the text is body and tail joined, and cut is false.
//
// The cut is rune-safe (invalid UTF-8 is replaced first) and prefers the last line break, else the last space, within
// the final fifth of the preview; otherwise it cuts at the rune. The preview keeps at least minPreviewRunes of the body
// even when the tail alone fills the limit: the limit then is exceeded by the tail, which the caller chose to keep.
func Spill(body, tail string, limit int, pointer string) (text string, cut bool) {
	body = strings.ToValidUTF8(body, "�")
	tail = strings.ToValidUTF8(tail, "�")
	whole := join(body, tail)
	if limit <= 0 || utf8.RuneCountInString(whole) <= limit {
		return whole, false
	}
	pointer = strings.TrimSpace(strings.ReplaceAll(pointer, "\n", " "))
	budget := limit - utf8.RuneCountInString(pointer) - 1 // the pointer's own line
	if tail != "" {
		budget -= utf8.RuneCountInString(tail) + 2 // the blank line before the tail
	}
	budget = max(budget, minPreviewRunes)
	if utf8.RuneCountInString(body) <= budget {
		// Only the tail made it long: the body goes whole, nothing is spilled.
		return whole, false
	}
	preview := strings.TrimRightFunc(cutRunes(body, budget), unicode.IsSpace)
	return join(preview+"\n"+pointer, tail), true
}

// cutRunes is the first n runes of s, shortened to the last line break or space in the final fifth of them.
func cutRunes(s string, n int) string {
	end, count := 0, 0
	for i := range s {
		if count == n {
			end = i
			break
		}
		count++
	}
	if count < n || end == 0 {
		return s
	}
	head := s[:end]
	floor := len(string([]rune(head)[:n-n/wordBackoff]))
	if i := strings.LastIndexByte(head, '\n'); i >= floor {
		return head[:i]
	}
	if i := strings.LastIndexFunc(head, unicode.IsSpace); i >= floor {
		return head[:i]
	}
	return head
}

func join(body, tail string) string {
	switch {
	case tail == "":
		return body
	case body == "":
		return tail
	}
	return body + "\n\n" + tail
}
