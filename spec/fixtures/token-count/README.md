# Token count fixtures

How a count of model tokens reads on every client and in every language (#19299, `docs/design/DESIGN_SYSTEM.md`,
"Token counts"): the number itself under 1,000, then K / M / B / T with three significant digits and no trailing zeros,
never the language's own units (万 / 亿, 万 / 億).

| Rule | Cases |
| --- | --- |
| Under 1,000: the number itself. | `zero`, `a_few`, `just_under_a_thousand`, `the_last_plain_number` |
| Three significant digits, trailing zeros dropped. | `three_significant_digits`, `rounding_drops_trailing_zeros`, `tens_of_thousands`, `whole_tens_of_thousands`, `hundreds_of_thousands`, `millions`, `more_millions`, `tens_of_millions`, `hundreds_of_millions`, `billions`, `billions_rounded`, `tens_of_billions`, `hundreds_of_billions` |
| A rounding that reaches 1,000 of a unit moves up a unit. | `just_under_a_million`, `rounding_moves_up_a_unit`, `one_million`, `just_under_a_billion`, `rounding_reaches_a_trillion` |
| T past 1,000B, and the last unit. | `trillions`, `past_the_last_unit` |
| A negative count keeps its sign. | `negative` |

- Structure: `{"version": 1, "cases": [...]}`; `input.tokens` is the count (an integer), `expected.text` the exact text,
  the same in en, zh-Hans and ja.
- All data is made up.
- Run: `cd server && go test ./internal/i18n/ -run TestTokensReadTheSharedCases` (the hub's `i18n.TokenCount`);
  `cd web && npx vitest run src/lib/tokens.test.ts` (`formatTokens`, #19300); Apple's `PersonaTests/TokenUsageTests`
  (`TokenFormat.count`, #19301). Android replays it with #19302.
- A new case: add it to `cases.json` with its rule in the table above; every replay picks it up.
