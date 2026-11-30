package screen

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// A terminal screen laid out for a card. A TUI hard-wraps its rows at the pane's width and a card is another width,
// so the rows of one paragraph are joined back together — no space between two CJK runs, one between Latin ones —
// and the card wraps them itself. A rule the TUI drew across the pane is a block of its own, an empty row a paragraph
// break, and a row of nothing but a frame's glyphs is not a word of the screen.
//
// A row joins the one above only when the wrap is certain: the row above fills the pane to its last column (a row cut
// at the edge, not one that ended short) and this row starts where a sentence cannot — a lower-case letter, CJK, or a
// closing mark. That keeps a terminal's short lines apart ("git status" / "pwd" stay two commands) and a menu's
// choices apart; a row a pane cut mid-word joins with no space, so "set" / "tings.json" reads "settings.json" again.
//
// The screen is not Markdown. Reflow hands each block to emit as it is; escaping it (a diff's "- old", a "*") is the
// caller's, which knows what the card reads as Markdown and this package does not.

var (
	// ruleRowRE is a rule a TUI draws across the pane, dashed or solid.
	ruleRowRE = lazyre.New(`^[ \t]*[─━═╌┄┈‥…-]{16,}[ \t]*$`)
	// frameOnlyRE is a row of nothing but a box's glyphs: painting a frame, no words. Both light and double corners.
	frameOnlyRE = lazyre.New(`^[\s│┃|╭╮╰╯─━═┌┐└┘╌┄┈├┤┬┴┼╔╗╚╝║╠╣╦╩╬]+$`)
)

// RawScreen is how many runes of a screen a card keeps in its folded raw panel.
const RawScreen = 2500

// paneCols is the width a row must fill to have been wrapped: the pane draws a cut row to its last column. A TUI's
// panes are 80 columns and wider, so a row shorter than this ended where its text did. The one case it cannot tell is
// a line that happens to be exactly the pane's width and is followed by a lower-case line (an 80-column command, then
// "pwd"): it reads them as one. A wrapped paragraph is the common case and the one this is for; the raw screen in the
// folded panel is the fallback for the other.
const paneCols = 80

// Reflow lays a terminal screen out and hands each block to emit: rule true for a block that is a rule the TUI drew
// across the pane, false for a paragraph (its rows joined). Nothing is emitted for a screen of frames alone. It reads
// the screen a row at a time and holds one paragraph, not the screen.
func Reflow(text string, emit func(rule bool, s string)) {
	var para []string
	flush := func() {
		if len(para) > 0 {
			emit(false, joinCut(para))
			para = nil
		}
	}
	for _, r := range strings.Split(Plain(text), "\n") {
		t := strings.TrimSpace(r)
		switch {
		case t == "":
			flush()
		case ruleRowRE.MatchString(t):
			flush()
			emit(true, "")
		case frameOnlyRE.MatchString(t):
			flush() // a frame's row, not a word of the screen
		case len(para) > 0 && reflowContinues(displayCols(lastRow(para)), t):
			// The pane broke the row it was drawing at the pane's edge: the space it broke at is in the row above
			// (a break at a word's edge) or absent (a break mid-word). This row keeps its own trailing space the
			// same way, so a three-row paragraph keeps every break space and the row below measures the pane right.
			para = append(para, keepBreakSpace(r, t))
		default:
			flush()
			para = []string{keepBreakSpace(r, t)}
		}
	}
	flush()
}

// RawScreenText is the whole screen for the folded panel under the laid-out card: the last RawScreen runes of it, so
// what the card could not draw (a column, a frame) is still there to read.
func RawScreenText(text string) string {
	r := []rune(text)
	if len(r) > RawScreen {
		return "…\n" + string(r[len(r)-RawScreen:])
	}
	return text
}

// reflowContinues says whether b is the rest of the row above it: prose a pane cut at its edge. a must fill the pane
// (a cut row reaches its last column) and b must start where a sentence cannot — a lower-case letter, CJK other than a
// full-width digit, or a closing mark. A row starting in upper case, a digit, a bullet or a path stays its own block,
// and a short row above never joins.
func reflowContinues(aCols int, b string) bool {
	if aCols < paneCols {
		return false
	}
	r := firstRune(b)
	switch {
	case r >= 'a' && r <= 'z', unicode.IsLower(r) && r < 0x2e80:
		return true
	case cjk(r) && !(r >= '０' && r <= '９'):
		return true
	}
	return strings.ContainsRune(",;:)]}、，。；：）】」』", r)
}

// keepBreakSpace is a row as a paragraph keeps it: trimmed, and with the trailing space it was cut at kept, so the
// space the pane broke a word at (or none, mid-word) is there for joinCut and for the row-under measurement.
func keepBreakSpace(raw, trimmed string) string {
	if strings.HasSuffix(raw, " ") {
		return trimmed + " "
	}
	return trimmed
}

// displayCols is s as the columns a terminal draws it: a CJK rune takes two, everything else one.
func displayCols(s string) int {
	n := 0
	for _, r := range s {
		if cjk(r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// lastRow is the paragraph's row under the one being added.
func lastRow(rows []string) string {
	if len(rows) == 0 {
		return ""
	}
	return rows[len(rows)-1]
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

// joinCut joins the rows of one paragraph a pane hard-wrapped. A cut at a word's edge leaves the space at the end of
// the row above (the pane broke the line there), so the space is already there and the next row follows it directly;
// a word cut mid-way ("set" / "tings.json", "窄屏上" / "被硬折") has no trailing space and joins with none, so it reads
// whole again. Either way nothing is inserted: the rows hold every space the terminal drew.
func joinCut(rows []string) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r)
	}
	return b.String()
}
