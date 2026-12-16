package teamadapt_test

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/team/teamadapt"
)

func TestFilterBoundaries(t *testing.T) {
	const open, close = "<persona-control>", "</persona-control>"
	random := rand.New(rand.NewSource(42))
	for _, test := range []struct {
		input, visible, raw      string
		opened, closed, trailing bool
	}{
		{"", "", "", false, false, false},
		{"  a < b <div>\t\n", "  a < b <div>\t\n", "", false, false, false},
		{"<p", "<p", "", false, false, false},
		{"a <<persona-contr", "a <<persona-contr", "", false, false, false},
		{"<persona-controller>✨<pers<", "<persona-controller>✨<pers<", "", false, false, false},
		{close + open + close, close, "", true, true, false},
		{"明日🚲é \u3000" + open + "  {\"x\":\"🌏\"} \n" + close + "\t", "明日🚲é \u3000", "  {\"x\":\"🌏\"} \n", true, true, false},
		{"x" + open + "one" + close + open + "two" + close, "x", "one", true, true, true},
		{open + "{}" + close + "oops", "", "{}", true, true, true},
		{"a<" + open + "unclosed</pers", "a<", "unclosed</pers", true, false, false},
		{open, "", "", true, false, false},
	} {
		check := func(size func() int) {
			t.Helper()
			var filter teamadapt.Filter
			var streamed strings.Builder
			input := test.input
			for len(input) != 0 {
				count := min(len(input), size())
				delta := filter.Feed(input[:count]).Delta
				if !utf8.ValidString(delta) {
					t.Fatalf("partial rune in %q for %q", delta, test.input)
				}
				streamed.WriteString(delta)
				input = input[count:]
			}
			result := filter.Finish()
			streamed.WriteString(result.Delta)
			if !utf8.ValidString(result.Delta) || streamed.String() != test.visible ||
				result.Text != strings.TrimRightFunc(test.visible, unicode.IsSpace) || result.RawJSON != test.raw ||
				result.Opened != test.opened || result.Closed != test.closed || result.Trailing != test.trailing {
				t.Fatalf("%q streamed %q, finished %+v", test.input, streamed.String(), result)
			}
		}
		check(func() int { return len(test.input) })
		check(func() int { return 1 })
		for range 100 {
			check(func() int { return random.Intn(12) + 1 })
		}
	}
}

func TestFilterReleasesFalsePrefixesImmediately(t *testing.T) {
	var filter teamadapt.Filter
	for _, step := range [][2]string{
		{"a <", "a "}, {"p", ""}, {"ersona-contr", ""}, {"oller><", "<persona-controller>"},
		{" b <div>", "< b <div>"}, {"<pers", ""}, {"ona-control>ok", ""}, {"</persona-control>tail", ""},
	} {
		if got := filter.Feed(step[0]).Delta; got != step[1] {
			t.Fatalf("Feed(%q) = %q, want %q", step[0], got, step[1])
		}
	}
}

func FuzzFilter(fuzzer *testing.F) {
	fuzzer.Add("é🐘<persona-control>{}</persona-control>tail", uint8(1))
	fuzzer.Add("<persona-controller> <persona-contr", uint8(3))
	fuzzer.Fuzz(func(t *testing.T, input string, width uint8) {
		if !utf8.ValidString(input) {
			t.Skip()
		}
		run := func(size int) teamadapt.Record {
			var filter teamadapt.Filter
			var text strings.Builder
			for start := 0; start < len(input); start += size {
				part := filter.Feed(input[start:min(len(input), start+size)]).Delta
				if !utf8.ValidString(part) {
					t.Fatalf("split UTF-8 sequence in %q", part)
				}
				text.WriteString(part)
			}
			result := filter.Finish()
			text.WriteString(result.Delta)
			result.Delta = text.String()
			return result
		}
		if !reflect.DeepEqual(run(int(width)+1), run(len(input)+1)) {
			t.Fatal("the result depends on chunk boundaries")
		}
	})
}
