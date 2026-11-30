// Package agenthighlightstest is agenthighlights's values for its tests: slots and a visitor that renders
// a Projection as deterministic lines.
//
//persona:layer testkit
package agenthighlightstest

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/agenthighlights"
	"github.com/nwverse/persona/server/internal/domainkit/slot"
)

// Slot returns place i of a test's candidate list.
func Slot(i int) slot.Slot { return slot.NewSlot(i) }

// Rows records each visited group and item as readable lines for black-box tests.
type Rows struct {
	lines []string
}

func (r *Rows) VisitGroup(tier agenthighlights.Tier, defaultFolded agenthighlights.Fold) {
	var tv tierWord
	tier.Accept(&tv)
	var fv foldWord
	defaultFolded.Accept(&fv)
	r.lines = append(r.lines, fmt.Sprintf("group %s folded=%s", tv.word, fv.word))
}

func (r *Rows) VisitItem(at slot.Slot, score agenthighlights.Score, reason agenthighlights.Reason, pin agenthighlights.Pin) {
	var rv reasonWord
	reason.Accept(&rv)
	var pv pinWord
	pin.Accept(&pv)
	r.lines = append(r.lines, fmt.Sprintf("  item %d score=%.1f reason=%s pin=%s", at.Wire(), score.Wire(), rv.word, pv.word))
}

// String returns the visited groups and items joined by newlines.
func (r *Rows) String() string { return strings.Join(r.lines, "\n") }

// Dump visits p and returns the formatted lines.
func Dump(p agenthighlights.Projection) string {
	var r Rows
	p.Accept(&r)
	return r.String()
}

type tierWord struct{ word string }

func (w *tierWord) VisitNeedsYou()    { w.word = "needs_you" }
func (w *tierWord) VisitFocused()     { w.word = "focused" }
func (w *tierWord) VisitRecentQuiet() { w.word = "recent_quiet" }

type foldWord struct{ word string }

func (w *foldWord) VisitOpen()   { w.word = "false" }
func (w *foldWord) VisitClosed() { w.word = "true" }

type reasonWord struct{ word string }

func (w *reasonWord) VisitNeedsYou()     { w.word = "needs_you" }
func (w *reasonWord) VisitPinned()       { w.word = "pinned" }
func (w *reasonWord) VisitUnread()       { w.word = "unread" }
func (w *reasonWord) VisitJustFinished() { w.word = "just_finished" }
func (w *reasonWord) VisitNewProgress()  { w.word = "new_progress" }
func (w *reasonWord) VisitRecentMsg()    { w.word = "recent_msg" }
func (w *reasonWord) VisitRecentOpen()   { w.word = "recent_open" }
func (w *reasonWord) VisitWorking()      { w.word = "working" }
func (w *reasonWord) VisitDirection()    { w.word = "direction" }
func (w *reasonWord) VisitTodo()         { w.word = "todo" }

type pinWord struct{ word string }

func (w *pinWord) VisitPinNone()    { w.word = "none" }
func (w *pinWord) VisitPinSpace()   { w.word = "space" }
func (w *pinWord) VisitPinSession() { w.word = "session" }
