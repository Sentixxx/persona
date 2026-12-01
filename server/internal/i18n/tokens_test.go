package i18n

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every case of spec/fixtures/token-count reads the same here as in the apps and on the web.
func TestTokensReadTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "token-count", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				Tokens int64 `json:"tokens"`
			} `json:"input"`
			Expected struct {
				Text string `json:"text"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("spec/fixtures/token-count has no cases")
	}
	for _, c := range fixture.Cases {
		if got := TokenCount(c.Input.Tokens); got != c.Expected.Text {
			t.Errorf("%s: TokenCount(%d) = %q, want %q", c.Name, c.Input.Tokens, got, c.Expected.Text)
		}
	}
}

// A placeholder given a TokenCount reads the same short count in every language.
func TestTokensFillAPlaceholderAlike(t *testing.T) {
	for _, l := range []Lang{En, ZhHans, Ja} {
		got := T(l, "assistant-settings_tool.main_compact_window_tokens", Args{"tokens": TokenCount(400_000)})
		if !regexp.MustCompile(`(^|[^0-9])400K([^0-9]|$)`).MatchString(got) {
			t.Errorf("%s: %q does not say 400K", l, got)
		}
	}
}

// Token counts never take the language's own units: a Chinese or Japanese text about tokens with 万 / 亿 / 億 in it
// counts them in ten-thousands or hundred-millions, where every client says K / M / B (docs/design/DESIGN_SYSTEM.md,
// "Token counts"). Pass the count through TokenCount instead.
func TestTokenTextsUseNoLocalUnits(t *testing.T) {
	aboutTokens := regexp.MustCompile(`(?i)token|トークン`)
	localUnit := regexp.MustCompile(`[万亿億]`)
	for _, l := range []Lang{ZhHans, Ja} {
		for key, text := range catalog(l) {
			if aboutTokens.MatchString(key+" "+text) && localUnit.MatchString(text) {
				t.Errorf("%s %s = %q counts tokens in the language's own units; pass the count through i18n.TokenCount", l, key, text)
			}
		}
	}
}
