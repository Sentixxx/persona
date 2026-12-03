package project

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// KeywordMatch is the result of a whole-word title check. The zero KeywordMatch is a miss.
type KeywordMatch struct{ keywordMatch bool }

// Wire indicates whether the keyword matched. Adapters only.
func (m KeywordMatch) Wire() bool { return m.keywordMatch }

// ParseKeywordMatch checks for a whole word or phrase, using Unicode word boundaries.
func ParseKeywordMatch(title, keyword string) KeywordMatch {
	title, keyword = strings.Map(foldKeywordRune, title), strings.Map(foldKeywordRune, strings.TrimSpace(keyword))
	if keyword == "" {
		return KeywordMatch{}
	}
	for offset := 0; offset < len(title); {
		pos := strings.Index(title[offset:], keyword)
		if pos < 0 {
			return KeywordMatch{}
		}
		beg := offset + pos
		end := beg + len(keyword)
		before, beforeSize := utf8.DecodeLastRuneInString(title[:beg])
		after, afterSize := utf8.DecodeRuneInString(title[end:])
		if (beforeSize == 0 || !keywordRune(before)) && (afterSize == 0 || !keywordRune(after)) {
			return KeywordMatch{keywordMatch: true}
		}
		offset = beg + 1
		for offset < len(title) && !utf8.RuneStart(title[offset]) {
			offset++
		}
	}
	return KeywordMatch{}
}

func foldKeywordRune(r rune) rune {
	folded := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		folded = min(folded, next)
	}
	return folded
}

func keywordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_'
}

// SignalPriority is the legacy priority retained for reading Project definitions. The zero SignalPriority is the default.
type SignalPriority struct{ signalPriority int }

// ParseSignalPriority records the legacy priority.
func ParseSignalPriority(priority int) SignalPriority {
	return SignalPriority{signalPriority: priority}
}

// Wire is the persisted priority. Adapters only.
func (p SignalPriority) Wire() int { return p.signalPriority }
