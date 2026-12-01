package node

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fastBoxProbe shortens the box probe's waits for a test.
func fastBoxProbe(t *testing.T) {
	t.Helper()
	steady, look, wait := boxSteady, boxLook, boxWait
	boxSteady, boxLook, boxWait = time.Millisecond, 2*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() { boxSteady, boxLook, boxWait = steady, look, wait })
}

// claudeBoxSim is Claude Code 2.1.331's input box as the box probe meets it on Orca 1.4.284 (checked live, #17042):
// the grey suggestion shows while nothing is typed and comes back once the box is empty again; a typed key goes in at
// the cursor; a backspace deletes the character before it; the read is Orca's, the box's text trimmed in the ❯ row,
// further lines indented under it.
type claudeBoxSim struct {
	mu         sync.Mutex
	suggestion string
	typed      []rune
	cursor     int
	normal     bool // vim mode's NORMAL state: keys that are no vim command do nothing
	onType     func(s *claudeBoxSim, text string)
	reads      int
	readErr    error
	typedKeys  []string
}

func (s *claudeBoxSim) shown() string {
	if len(s.typed) == 0 {
		return s.suggestion
	}
	return strings.TrimSpace(string(s.typed))
}

func (s *claudeBoxSim) Read(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.readErr != nil {
		return "", s.readErr
	}
	lines := strings.Split(s.shown(), "\n")
	box := "❯ " + lines[0]
	for _, l := range lines[1:] {
		box += "\n  " + l
	}
	return "● Hello there, all done.\n" + orcaRule + "\n" + box + "\n" + orcaRule + "\n" + orcaManualFooter + "\n", nil
}

func (s *claudeBoxSim) Type(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typedKeys = append(s.typedKeys, text)
	if s.onType != nil {
		s.onType(s, text)
		return nil
	}
	switch {
	case s.normal:
	case text == boxBackspace:
		if s.cursor > 0 {
			s.typed = append(s.typed[:s.cursor-1:s.cursor-1], s.typed[s.cursor:]...)
			s.cursor--
		}
	default:
		r := []rune(text)
		s.typed = append(s.typed[:s.cursor:s.cursor], append(r, s.typed[s.cursor:]...)...)
		s.cursor += len(r)
	}
	return nil
}

func newBoxSim(suggestion, typed string) *claudeBoxSim {
	return &claudeBoxSim{suggestion: suggestion, typed: []rune(typed), cursor: len([]rune(typed))}
}

// The probe tells Claude's suggestion from typed text and leaves the box as it found it; anything it cannot read as
// one or the other stops it, and it never presses a backspace it cannot see the need for.
func TestProbeBox(t *testing.T) {
	fastBoxProbe(t)
	ctx := context.Background()
	text := func(s *claudeBoxSim) string {
		b, _ := s.Read(ctx)
		got, _ := tuiPromptText(b)
		return got
	}
	for _, c := range []struct {
		name          string
		sim           *claudeBoxSim
		want          boxVerdict
		keys          string // what the probe typed, joined by |
		cursorFromEnd int
	}{
		{name: "suggestion", sim: newBoxSim("run the tests", ""), want: boxSuggestion(), keys: "z|\x7f"},
		{name: "suggestion starting with the sentinel", sim: newBoxSim("zip the logs", ""), want: boxSuggestion(), keys: "z|\x7f"},
		{name: "draft", sim: newBoxSim("run the tests", "fix the flaky test"), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft ending in spaces", sim: newBoxSim("", "fix the test   "), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft of two lines", sim: newBoxSim("", "line one\nline two"), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft with the cursor inside", sim: newBoxSim("", "abc"), want: boxDraft(), keys: "z|\x7f", cursorFromEnd: 2},
		{name: "draft of the sentinel's letter", sim: newBoxSim("", "zz"), want: boxDraft(), keys: "z|\x7f"},
		{name: "suggestion taken with Tab", sim: newBoxSim("run the tests", "run the tests"), want: boxDraft(), keys: "z|\x7f"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.sim.cursor -= c.cursorFromEnd
			before := text(c.sim)
			typed := string(c.sim.typed)
			v, why := probeBox(ctx, c.sim, before)
			if v != c.want {
				t.Fatalf("verdict %v (%s), want %v", v, why, c.want)
			}
			if got := strings.Join(c.sim.typedKeys, "|"); got != c.keys {
				t.Fatalf("typed %q, want %q", got, c.keys)
			}
			if string(c.sim.typed) != typed || text(c.sim) != before {
				t.Fatalf("box left as %q (%q), was %q (%q)", string(c.sim.typed), text(c.sim), typed, before)
			}
		})
	}

	// vim mode's NORMAL state ignores the key: nothing changes, so nothing is erased.
	s := newBoxSim("", "fix it")
	s.normal = true
	if v, why := probeBox(ctx, s, text(s)); v != boxUnclear() || strings.Join(s.typedKeys, "|") != "z" {
		t.Fatalf("NORMAL state: %v (%s), typed %q", v, why, s.typedKeys)
	}
	// The box changed between the caller's read and the probe's (someone typing at the computer): nothing typed.
	s = newBoxSim("run the tests", "")
	if v, _ := probeBox(ctx, s, "run the test"); v != boxUnclear() || len(s.typedKeys) != 0 {
		t.Fatalf("changed box: %v, typed %q", v, s.typedKeys)
	}
	// The key showed as something else (someone typed with it): the sentinel is not erased on a guess.
	s = newBoxSim("run the tests", "")
	s.onType = func(s *claudeBoxSim, text string) { s.typed = []rune("hz") }
	if v, _ := probeBox(ctx, s, text(s)); v != boxUnclear() || strings.Join(s.typedKeys, "|") != "z" {
		t.Fatalf("other change: %v, typed %q", v, s.typedKeys)
	}
	// The backspace did not bring the box back: cannot tell, whatever the sentinel showed.
	s = newBoxSim("", "fix it")
	s.onType = func(s *claudeBoxSim, text string) {
		if text == boxSentinel {
			s.typed = append(s.typed, 'z')
		} else {
			s.typed = []rune("fix i")
		}
	}
	if v, _ := probeBox(ctx, s, text(s)); v != boxUnclear() {
		t.Fatalf("backspace that took more: %v", v)
	}
	// A screen that cannot be read stops the probe before anything is typed.
	s = newBoxSim("run the tests", "")
	s.readErr = errors.New("terminal_handle_stale")
	if v, _ := probeBox(ctx, s, "run the tests"); v != boxUnclear() || len(s.typedKeys) != 0 {
		t.Fatalf("unreadable: %v, typed %q", v, s.typedKeys)
	}
}

func TestSentinelAdded(t *testing.T) {
	for _, c := range []struct {
		before, after string
		want          bool
	}{
		{"fix", "fixz", true},
		{"fix", "zfix", true},
		{"fix", "fizx", true},
		{"fix the test", "fix the test   z", true},
		{"line one\nline two", "line one\nline twoz", true},
		{"fix", "fix", false},
		{"fix", "z", false},
		{"fix", "fixzz", false},
		{"fix", "fiz", false},
		{"fix", "hfixz", false},
	} {
		if got := sentinelAdded(c.before, c.after); got != c.want {
			t.Errorf("sentinelAdded(%q, %q) = %v", c.before, c.after, got)
		}
	}
}

// A draft the probe found is taken as still there while the box shows the same text: a retried change types nothing.
func TestBoxDraftMemory(t *testing.T) {
	var m boxDraftMemory
	if m.seen("p", "fix") {
		t.Fatal("seen before noted")
	}
	m.note("p", "fix")
	if !m.seen("p", "fix") || m.seen("p", "fix it") || m.seen("q", "fix") {
		t.Fatal("memory by pane and text")
	}
	m.texts["p"] = boxDraftSeen{text: "fix", at: time.Now().Add(-boxDraftKeep)}
	if m.seen("p", "fix") {
		t.Fatal("kept past boxDraftKeep")
	}
}
