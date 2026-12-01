package agentevent

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const ptr = "… [truncated; full text: show_event ev_1]"

func TestSpillWithinLimitIsUnchanged(t *testing.T) {
	got, cut := Spill("short body", "tail", 700, ptr)
	if cut || got != "short body\n\ntail" {
		t.Fatalf("got %q cut=%v", got, cut)
	}
	if got, cut := Spill("", "", 700, ptr); cut || got != "" {
		t.Fatalf("empty: %q %v", got, cut)
	}
}

func TestSpillCutsAtLineThenWordThenRune(t *testing.T) {
	line := strings.Repeat("a", 95) + "\n" + strings.Repeat("b", 200)
	got, cut := Spill(line, "", 150, ptr)
	if !cut || got != strings.Repeat("a", 95)+"\n"+ptr {
		t.Fatalf("line boundary: cut=%v %q", cut, got)
	}
	words := strings.Repeat("word ", 60) // 300 runes
	got, _ = Spill(words, "", 150, ptr)
	preview := strings.TrimSuffix(got, "\n"+ptr)
	if strings.HasSuffix(preview, "wor") || !strings.HasSuffix(preview, "word") {
		t.Fatalf("word boundary: %q", preview)
	}
	solid := strings.Repeat("x", 400)
	got, _ = Spill(solid, "", 150, ptr)
	if n := utf8.RuneCountInString(got); n > 150 {
		t.Fatalf("hard cut over the limit: %d runes", n)
	}
}

func TestSpillIsRuneSafe(t *testing.T) {
	body := strings.Repeat("漢字テキスト🙂", 200)
	got, cut := Spill(body, "", 300, ptr)
	if !cut || !utf8.ValidString(got) {
		t.Fatalf("cut=%v valid=%v", cut, utf8.ValidString(got))
	}
	if n := utf8.RuneCountInString(got); n > 300 {
		t.Fatalf("over the limit: %d runes", n)
	}
	broken := string([]byte{0xff, 0xfe}) + strings.Repeat("y", 500)
	if got, _ := Spill(broken, "", 200, ptr); !utf8.ValidString(got) {
		t.Fatal("invalid UTF-8 survived")
	}
}

func TestSpillKeepsTheTailWhole(t *testing.T) {
	tail := "## How to report back\nCall report_to_supervisor with kind done and the evidence."
	body := strings.Repeat("detail line\n", 200)
	got, cut := Spill(body, tail, 700, ptr)
	if !cut || !strings.HasSuffix(got, "\n\n"+tail) {
		t.Fatalf("tail lost: cut=%v %q", cut, got[max(0, len(got)-200):])
	}
	if !strings.Contains(got, ptr+"\n\n"+tail) {
		t.Fatalf("pointer must end the body, right before the tail: %q", got)
	}
	if n := utf8.RuneCountInString(got); n > 700 {
		t.Fatalf("over the limit: %d", n)
	}
	// A tail that alone fills the limit still leaves a preview of the body, and is still whole.
	huge := strings.Repeat("t", 1000)
	got, cut = Spill(body, huge, 700, ptr)
	if !cut || !strings.HasSuffix(got, huge) || !strings.HasPrefix(got, "detail line") {
		t.Fatalf("huge tail: cut=%v", cut)
	}
	// Only the tail made it long: the body is not spilled for it.
	got, cut = Spill("tiny", huge, 700, ptr)
	if cut || got != "tiny\n\n"+huge {
		t.Fatalf("tiny body spilled: %v", cut)
	}
}

func TestSpillRoundTrip(t *testing.T) {
	// The stored full text is body and tail joined: what Spill returns within the limit.
	body, tail := strings.Repeat("ein Satz. ", 300), "tail"
	full, _ := Spill(body, tail, 0, ptr)
	got, cut := Spill(body, tail, 700, ptr)
	if !cut {
		t.Fatal("not cut")
	}
	preview := strings.TrimSuffix(strings.TrimSuffix(got, "\n\n"+tail), "\n"+ptr)
	if !strings.HasPrefix(full, preview) {
		t.Fatal("the preview is not a prefix of the full text")
	}
}

func TestClamp(t *testing.T) {
	v := func(n int) *int { return &n }
	if Clamp(nil, 700, 200, 20000) != 700 || Clamp(v(5), 700, 200, 20000) != 200 ||
		Clamp(v(99999), 700, 200, 20000) != 20000 || Clamp(v(1234), 700, 200, 20000) != 1234 {
		t.Fatal("clamp")
	}
}

type item struct {
	id string
	at time.Time
}

func TestBatchOrdersAndCaps(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(i item) time.Time { return i.at }
	id := func(i item) string { return i.id }
	var q []item
	for i := 25; i > 0; i-- {
		q = append(q, item{id: fmt.Sprintf("ev_%02d", i), at: base.Add(time.Duration(i) * time.Second)})
	}
	b := Batch(q, at, id, 20)
	if len(b) != 20 || b[0].id != "ev_01" || b[19].id != "ev_20" {
		t.Fatalf("batch %d first %s last %s", len(b), b[0].id, b[len(b)-1].id)
	}
	if q[0].id != "ev_25" {
		t.Fatal("Batch reordered its input")
	}
	same := []item{{id: "b", at: base}, {id: "a", at: base}}
	if Batch(same, at, id, 20)[0].id != "a" {
		t.Fatal("ties order by id")
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		t    Target
		want Decision
	}{
		{Idle(0), Deliver},
		{Busy(time.Minute), Wait},
		{Busy(MaxHold), Deliver},
		{Away(time.Hour), Wait},
		{Target{}, Wait},
		{Gone(), Drop},
	}
	for i, c := range cases {
		if got := Decide(c.t); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
	if _, ok := ParseSource("owner"); ok || (Source{}).Known() || !SourceChildReport.Known() {
		t.Fatal("sources are a closed set")
	}
}

func TestScreenHashIgnoresTimersAndSpinners(t *testing.T) {
	a := "Editing server/main.go\n✻ Pondering… (12s · ↑ 1.2k tokens · esc to interrupt)\nRan 3 tests in 1.20s\n"
	b := "Editing server/main.go\n✽ Musing… (47s · ↑ 3.9k tokens · esc to interrupt)\nRan 3 tests in 9.81s\n"
	if ScreenHash(a) != ScreenHash(b) {
		t.Fatalf("a ticking timer counted as progress:\n%q\n%q", NormalizeScreen(a), NormalizeScreen(b))
	}
	c := a + "Wrote server/handler.go\n"
	if ScreenHash(a) == ScreenHash(c) {
		t.Fatal("new output did not change the hash")
	}
	codex := "• Working (5s • esc to interrupt)\n- item one\n"
	if NormalizeScreen(codex) != "- item one" {
		t.Fatalf("codex status / markdown bullet: %q", NormalizeScreen(codex))
	}
	if ScreenHash("⠋\n  \n12:00:01\n") != "" {
		t.Fatal("a screen of only status and digits has no fingerprint")
	}
	if NormalizeScreen("a   b\r\n\tc  ") != "a b\nc" {
		t.Fatalf("whitespace: %q", NormalizeScreen("a   b\r\n\tc  "))
	}
}

func TestScreenProbe(t *testing.T) {
	if ScreenProbe(true, "x", "y") != ProbeUnknown || ScreenProbe(false, "", "y") != ProbeUnknown ||
		ScreenProbe(false, "x", "") != ProbeUnknown {
		t.Fatal("the probe is consulted only without a structured signal and with two samples")
	}
	if ScreenProbe(false, "x", "y") != ProbeMoved || ScreenProbe(false, "x", "x") != ProbeStill {
		t.Fatal("moved / still")
	}
}

func TestEscalation(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	grace := 10 * time.Minute
	var e Escalation
	a := ActNone
	if e, a = e.Step(true, false, now, grace); a != ActNudge || e.Stage() != 1 || !e.Nudged().Equal(now) {
		t.Fatalf("first stall: %v", a)
	}
	if e, a = e.Step(true, false, now.Add(time.Minute), grace); a != ActNone {
		t.Fatalf("within the grace: %v", a)
	}
	// The lead answered the nudge (not stalled for a check) with no structured progress, then stalled again.
	if e, a = e.Step(false, false, now.Add(5*time.Minute), grace); a != ActNone || e.Stage() != 1 {
		t.Fatalf("an answer alone is not progress: %v stage %d", a, e.Stage())
	}
	if e, a = e.Step(true, false, now.Add(grace), grace); a != ActNotify || e.Stage() != 2 {
		t.Fatalf("second consecutive stall: %v", a)
	}
	if e, a = e.Step(true, false, now.Add(2*grace), grace); a != ActNone {
		t.Fatalf("told once: %v", a)
	}
	// Structured progress starts over.
	if e, a = e.Step(true, true, now.Add(3*grace), grace); a != ActNudge {
		t.Fatalf("after progress: %v", a)
	}
	// A long quiet stretch starts over too.
	e, _ = e.Step(true, false, now.Add(4*grace), grace) // notify
	if e.Stage() != 2 {
		t.Fatalf("stage %d", e.Stage())
	}
	if _, a = e.Step(true, false, now.Add(4*grace+QuietReset), grace); a != ActNudge {
		t.Fatalf("after quiet: %v", a)
	}
	// Not stalled from the start: nothing happens.
	if e, a = (Escalation{}).Step(false, false, now, grace); a != ActNone || e.Stage() != 0 {
		t.Fatal("no stall, no action")
	}
}
