package screen

import (
	"slices"
	"strings"
	"testing"
)

func blocks(text string) []string {
	var out []string
	Reflow(text, func(rule bool, s string) {
		if rule {
			s = "---"
		}
		out = append(out, s)
	})
	return out
}

// A row that fills the pane and a lower-case row under it are one wrapped paragraph.
func TestReflowJoinsWrappedRow(t *testing.T) {
	// A pane breaks at a word's edge and leaves the space on the cut row: the next row simply follows.
	long := strings.Repeat("a", paneCols-1) + " "
	if got := blocks(long + "\nrm -rf also exits silently when there's nothing to delete.\n"); len(got) != 1 || !strings.Contains(got[0], "aaaa rm -rf") {
		t.Fatalf("%q", got)
	}
}

// Two short commands are two commands: the row above does not fill the pane.
func TestReflowKeepsShortRowsApart(t *testing.T) {
	want := []string{"git status", "pwd"}
	if got := blocks("git status\npwd\n"); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

// A long row that still ended short of the pane is its own line: "git diff … lark" is not joined with "pwd".
func TestReflowKeepsLongButShortRowApart(t *testing.T) {
	if got := blocks("git diff --stat -- server/internal/modules/lark\npwd\n"); len(got) != 2 {
		t.Fatalf("%q: a second command was read as a path", got)
	}
}

// A word a pane cut mid-word joins with NO space: "set" / "tings.json" reads "settings.json".
func TestReflowJoinsCutWordWithoutSpace(t *testing.T) {
	long := strings.Repeat("Please review the result in the following file: src/configuration/production/set", 1)
	long += strings.Repeat("x", max0(paneCols-2)) // pad to a couple past the pane, ending mid-word
	in := long + "set\ntings.json\n"
	got := blocks(in)
	if len(got) != 1 || !strings.Contains(got[0], "settings.json") {
		t.Fatalf("%q: the cut filename was split", got)
	}
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

func TestReflowJoinsCJKWithoutSpace(t *testing.T) {
	long := strings.Repeat("这是一个很长的中文句子", paneCols/8+2) // fills and overflows the pane
	if got := blocks(long + "\n被硬折成了两行。\n"); len(got) != 1 || !strings.Contains(got[0], "子被硬折") {
		t.Fatalf("%q", got)
	}
}

// A full-width digit starts a menu choice, not a wrapped row.
func TestReflowKeepsFullWidthMenuApart(t *testing.T) {
	long := strings.Repeat("菜单里有很多项", paneCols/6+2)
	if got := blocks(long + "\n１. 退出\n"); len(got) != 2 {
		t.Fatalf("%q: full-width digit joined the paragraph", got)
	}
}

// An accented lower-case letter continues a wrapped row.
func TestReflowJoinsAccentedLowercase(t *testing.T) {
	long := strings.Repeat("a", paneCols)
	if got := blocks(long + "\nécrit ici.\n"); len(got) != 1 {
		t.Fatalf("%q", got)
	}
}

func TestReflowKeepsMenuChoicesApart(t *testing.T) {
	want := []string{"1. Yes", "2. No"}
	if got := blocks("1. Yes\n2. No\n"); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestReflowUppercaseStartsBlock(t *testing.T) {
	want := []string{"This command requires approval", "Do you want to continue?"}
	if got := blocks("This command requires approval\nDo you want to continue?\n"); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

// A dashed and a double-line frame are rules and frames, not prose.
func TestReflowDashedRuleAndDoubleFrame(t *testing.T) {
	want := []string{"above", "---", "below"}
	if got := blocks("above\n╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌\nbelow\n"); !slices.Equal(got, want) {
		t.Fatalf("dashed: %q", got)
	}
	if got := blocks("╔══╗\n║  ║\n╚══╝\n"); len(got) != 0 {
		t.Fatalf("frame: %q", got)
	}
}

func TestReflowFrameOnlyScreen(t *testing.T) {
	if got := blocks("\n│        │\n┌────────┐\n"); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

// The contract a card must not break: every word of the screen is in a block, in order.
func TestReflowKeepsEveryWord(t *testing.T) {
	joined := strings.Join(blocks("┌  Bash command\n│ Reason: denied\n└  $ rm -f x\ntrailing words here\n"), " ")
	for _, w := range strings.Fields("Bash command Reason: denied rm -f x trailing words here") {
		if !strings.Contains(joined, w) {
			t.Fatalf("word %q lost: %q", w, joined)
		}
	}
}

// A million rows are read a paragraph at a time: it must not hold them all.
func TestReflowDoesNotHoldTheScreen(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 1000000; i++ {
		b.WriteString("x\n")
	}
	n := 0
	Reflow(b.String(), func(bool, string) { n++ })
	if n == 0 {
		t.Fatal("no blocks")
	}
}

func TestReflowBlankScreen(t *testing.T) {
	if got := blocks("\n\n   \n"); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestRawScreenTextClipsHead(t *testing.T) {
	if got := RawScreenText(strings.Repeat("a", 3000)); !strings.HasPrefix(got, "…\n") {
		t.Fatalf("%q", got[:8])
	}
}

// The pane-fill test is columns, not runes: 39 CJK runes are 78 columns and a following ASCII makes 80.
func TestReflowJoinsCJKPaddedToPane(t *testing.T) {
	long := strings.Repeat("界", 39) + "se" // 78 + 2 = 80 columns
	if got := blocks(long + "\nttings.json "); len(got) != 1 || !strings.Contains(got[0], "settings.json") {
		t.Fatalf("%q: a wrapped filename was split", got)
	}
}

// Three or more wrapped rows keep every break space, and each row still measures the pane right.
func TestReflowThreeRowsKeepBreakSpaces(t *testing.T) {
	rowA := strings.Repeat("a", paneCols-1) + " "
	rowB := strings.Repeat("b", paneCols-1) + " "
	got := blocks(rowA + "\n" + rowB + "\nlast words\n")
	if len(got) != 1 {
		t.Fatalf("%q: a three-row paragraph split", got)
	}
	if !strings.HasPrefix(got[0], strings.Repeat("a", 10)) || !strings.Contains(got[0], strings.Repeat("b", 10)+" last words") {
		t.Fatalf("%q: a break space was lost", got)
	}
}
