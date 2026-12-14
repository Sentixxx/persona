package assistant

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// limitScreen is a screen fixture of Claude Code's usage limit.
func limitScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUsageLimitWaitMakesNoScreenCard(t *testing.T) {
	for _, name := range []string{"claude-limit-auto-continue-56.txt", "claude-limit-continuing-shortly-56.txt"} {
		ft, n := newCardFleet(t, false)
		shortScreenUpgrade(ft.s)
		n.setScreen(limitScreen(t, name))
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, _ := waitCards(ft.s, 1, 300*time.Millisecond); len(got) != 0 {
			t.Fatalf("%s: cards %v", name, got)
		}
		n.setScreen("  ✢ Percolating…\n")
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		if got, _ := waitCards(ft.s, 1, 2*time.Second); got["scr_mac_s1"] == "" {
			t.Fatalf("%s: no placeholder %v", name, got)
		}
		n.setScreen(limitScreen(t, name))
		if pushes := ft.pushesOf(assistantwire.NotifyInput, 1, 1500*time.Millisecond); len(pushes) != 0 || len(pendingIDs(ft.s)) != 0 {
			t.Fatalf("%s: pushes %d, cards %v", name, len(pushes), pendingIDs(ft.s))
		}
	}
}

func TestUsageLimitScreensOwnership(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../screen/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	q := proto.Interaction{Kind: proto.IxScreen, Dialog: screen.ParseDialog(read("claude-limit-question.txt"))}
	if !supervisedScreen(q) || userScreen(q) != "" || screenDecisionClass(q) != "" {
		t.Fatalf("limit question: supervised %v, owner reason %q, class %q", supervisedScreen(q), userScreen(q), screenDecisionClass(q))
	}
	for _, name := range []string{"claude-limit-auto-continue-56.txt", "claude-limit-continuing-shortly-56.txt"} {
		text := read(name)
		wait := proto.Interaction{Kind: proto.IxScreen, Screen: text, Dialog: screen.ParseDialog(text)}
		if !screen.LimitAutoContinue(text) || wait.Dialog != nil || screenDecisionClass(wait) != proto.DecisionInPerson {
			t.Errorf("%s: wait %v, dialog %+v, class %q", name, screen.LimitAutoContinue(text), wait.Dialog, screenDecisionClass(wait))
		}
	}
}
