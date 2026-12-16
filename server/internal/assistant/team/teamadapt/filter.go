package teamadapt

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	openTag  = "<persona-control>"
	closeTag = "</persona-control>"
)

// Filter separates one streamed reply from its control block. Start with a zero Filter.
type Filter struct {
	text, control strings.Builder
	pending       string
	opened        bool
}

// Feed returns the next safe Delta. A possible tag or an unfinished rune waits for more bytes.
func (filter *Filter) Feed(chunk string) Record {
	if filter.opened {
		filter.control.WriteString(chunk)
		return Record{}
	}
	chunk = filter.pending + chunk
	filter.pending = ""
	if visible, control, found := strings.Cut(chunk, openTag); found {
		filter.opened = true
		filter.control.WriteString(control)
		chunk = visible
	} else if start := strings.LastIndexByte(chunk, '<'); start >= 0 && strings.HasPrefix(openTag, chunk[start:]) {
		chunk, filter.pending = chunk[:start], chunk[start:]
	} else if len(chunk) > 0 && chunk[len(chunk)-1] >= utf8.RuneSelf {
		start := len(chunk) - 1
		for start > 0 && !utf8.RuneStart(chunk[start]) {
			start--
		}
		if !utf8.FullRuneInString(chunk[start:]) {
			chunk, filter.pending = chunk[:start], chunk[start:]
		}
	}
	filter.text.WriteString(chunk)
	return Record{Delta: chunk}
}

// Finish flushes a literal tag prefix in Delta. Text is all deltas including this one, with
// trailing Unicode whitespace removed. RawJSON retains every byte inside the first block.
func (filter *Filter) Finish() Record {
	last := strings.ToValidUTF8(filter.pending, "\uFFFD")
	filter.pending = ""
	filter.text.WriteString(last)
	raw, tail, closed := strings.Cut(filter.control.String(), closeTag)
	return Record{
		Delta: last, Text: strings.TrimRightFunc(filter.text.String(), unicode.IsSpace),
		RawJSON: raw, Opened: filter.opened, Closed: closed, Trailing: strings.TrimSpace(tail) != "",
	}
}
