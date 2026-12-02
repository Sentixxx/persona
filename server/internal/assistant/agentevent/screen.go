package agentevent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
)

// spinnerRunes are the glyphs terminal Agents animate while they work (braille spinners, Claude Code's dingbat
// asterisks, circle spinners). A line that starts with one is status, not output. ASCII marks (-, *, |) and bullets
// are left out on purpose: they start ordinary Markdown lines.
const spinnerRunes = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠄⡀⢀⠠⠐⠈✻✽✶✳✢◐◓◑◒"

// statusMarkers are what a running Agent's status line says however its verb or glyph changes: a line holding one is
// the ticking status line, whatever else it says. Ordinary words ("working", "thinking") are not markers: they occur
// in real output, and the digits a timer changes are removed anyway.
var statusMarkers = []string{"esc to interrupt", "ctrl+c to interrupt", "to interrupt)"}

// ScreenHash is the progress fingerprint of a sampled screen: the hex SHA-256 of its normalised text, or "" for a
// screen with nothing left after normalising. Two samples of an Agent that only ticks a timer hash the same:
// spinner and status lines are dropped, every digit is removed, a line with no letter left (a clock, a counter) is
// dropped, and runs of space are collapsed. A different hash is
// weak evidence of progress, never proof of it, and an equal one is weak evidence of a stall.
func ScreenHash(screen string) string {
	norm := NormalizeScreen(screen)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:16])
}

// NormalizeScreen is the text ScreenHash hashes.
func NormalizeScreen(screen string) string {
	var out []string
	for line := range strings.SplitSeq(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || statusLine(line) {
			continue
		}
		line = strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return -1
			}
			return r
		}, line)
		line = strings.Join(strings.Fields(line), " ")
		if strings.IndexFunc(line, unicode.IsLetter) >= 0 { // a clock or a counter has nothing left but punctuation
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func statusLine(line string) bool {
	if first := []rune(line)[0]; strings.ContainsRune(spinnerRunes, first) {
		return true
	}
	lower := strings.ToLower(line)
	for _, m := range statusMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}
