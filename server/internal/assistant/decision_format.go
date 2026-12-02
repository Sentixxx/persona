package assistant

import (
	"cmp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Decision text formatting and splitting helpers: keep the first-screen headline and Delta-Only option lines
// concise and readable without cutting inside words, versions, numbers, or URLs, while preserving any overflow
// for the collapsible detail panel and full API views.

const (
	decisionHeadlineMaxRunes        = 120
	decisionEvidenceMaxRunes        = 2000
	decisionCardOptionsMaxRunes     = 400
	decisionCardRecommendMaxRunes   = 120
	decisionCardMetaMaxRunes        = 100
	decisionCardVerdictPrefixMargin = 32
	decisionOptionMinLeadsRunes     = 16
	// decisionCardFirstScreenMaxRunes bounds the total pre-button visible text on a Feishu decision card
	// across the decoupled headline, options, and compact meta slots so options are never starved by a
	// normal headline while primary action buttons remain immediately reachable on mobile first screens.
	decisionCardFirstScreenMaxRunes = decisionHeadlineMaxRunes + decisionCardVerdictPrefixMargin + decisionCardOptionsMaxRunes + decisionCardMetaMaxRunes
)

// splitDecisionText splits s into a concise first-screen prefix (at most maxRunes runes) and any remaining
// detail text. Splits prefer paragraph breaks, then sentence boundaries, then clause boundaries (at balanced
// parenthesis depth), then word or CJK boundaries so Latin words, version numbers, and URLs are never cut
// mid-token. When a split occurs mid-sentence (clause/word/hard fallback), rest preserves the full cleaned
// text so expanding the collapsible detail panel never shows an orphaned fragment.
func splitDecisionText(s string, maxRunes int) (head, rest string) {
	cleaned := cleanDecisionText(s)
	if cleaned == "" || maxRunes <= 0 {
		return "", ""
	}
	flat := oneLine(cleaned)
	if utf8.RuneCountInString(flat) <= maxRunes {
		return flat, ""
	}
	// 1. Paragraph break (\n\n): clean lossless split when the opening paragraph already fits.
	if p1, pRest, ok := strings.Cut(cleaned, "\n\n"); ok {
		first := oneLine(p1)
		if n := utf8.RuneCountInString(first); n >= minDecisionParagraphRunes(maxRunes) && n <= maxRunes {
			return first, strings.TrimSpace(pRest)
		}
	}
	// 2. Line break (\n): clean lossless split when the opening line fits.
	if l1, lRest, ok := strings.Cut(cleaned, "\n"); ok {
		first := oneLine(l1)
		if n := utf8.RuneCountInString(first); n >= minDecisionParagraphRunes(maxRunes) && n <= maxRunes {
			return first, strings.TrimSpace(lRest)
		}
	}

	runes := []rune(flat)
	// 3. Hard sentence boundary within maxRunes (no ellipsis needed, lossless remainder).
	minSent := min(8, max(1, maxRunes/4))
	if cut := findSentenceBoundary(runes, minSent, maxRunes); cut > 0 {
		head = strings.TrimSpace(string(runes[:cut]))
		tail := strings.TrimSpace(string(runes[cut:]))
		if strings.Contains(cleaned, "\n") {
			if strings.HasPrefix(cleaned, head) {
				tail = strings.TrimSpace(cleaned[len(head):])
			} else {
				tail = cleaned
			}
		}
		return head, tail
	}

	if maxRunes == 1 {
		return "…", cleaned
	}
	// Reserve one rune for the ellipsis when cutting mid-sentence.
	limit := maxRunes - 1
	minClause := max(minSent, maxRunes/3)

	// 4. Clause boundary within limit, preferring balanced parenthesis depth 0.
	if cut := findClauseBoundary(runes, minClause, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}

	// 5. Word / CJK boundary within limit (never cut inside ASCII words, digits, versions, or URLs).
	if cut := findWordBoundary(runes, minClause, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}
	// Relax minimum length down to 1 so a long leading URL or identifier doesn't force a mid-word cut when
	// an earlier space/boundary exists.
	if cut := findWordBoundary(runes, 1, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}

	// 6. Extreme fallback: single unbroken token longer than maxRunes (e.g. synthetic repeated characters).
	return string(runes[:limit]) + "…", cleaned
}

// clipWordSafe returns a single-line string of at most maxRunes runes without cutting inside words or URLs.
func clipWordSafe(s string, maxRunes int) string {
	head, _ := splitDecisionText(oneLine(s), maxRunes)
	return head
}

func minDecisionParagraphRunes(maxRunes int) int {
	return min(8, max(1, maxRunes/4))
}

func findSentenceBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	depth := 0
	bestDepth0, bestAny := -1, -1
	for i := 0; i < maxCut; i++ {
		r := runes[i]
		if isOpenDelim(r) {
			depth++
			continue
		}
		if isCloseDelim(r) {
			if depth > 0 {
				depth--
			}
			continue
		}
		if !isSentenceEndRune(runes, i) {
			continue
		}
		end := i + 1
		for end < maxCut && isTrailingSentenceClose(runes[end]) {
			if isCloseDelim(runes[end]) && depth > 0 {
				depth--
			}
			end++
		}
		if end < minCut || end > maxCut {
			continue
		}
		bestAny = end
		if depth == 0 {
			bestDepth0 = end
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

func findClauseBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	depth := 0
	bestDepth0, bestAny := -1, -1
	for i := 0; i < maxCut; i++ {
		r := runes[i]
		if isOpenDelim(r) {
			depth++
			continue
		}
		if isCloseDelim(r) {
			if depth > 0 {
				depth--
			}
			continue
		}
		if !isClauseEndRune(runes, i) {
			continue
		}
		end := i + 1
		if end < minCut || end > maxCut {
			continue
		}
		bestAny = end
		if depth == 0 {
			bestDepth0 = end
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

func findWordBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	// Prefer a balanced-depth boundary first so we don't leave a dangling unclosed bracket when avoidable.
	depths := make([]int, maxCut+1)
	d := 0
	for i := 0; i < maxCut; i++ {
		if isOpenDelim(runes[i]) {
			d++
		} else if isCloseDelim(runes[i]) && d > 0 {
			d--
		}
		depths[i+1] = d
	}
	bestDepth0, bestAny := -1, -1
	for i := maxCut; i >= minCut; i-- {
		if !isSafeCutPoint(runes, i) {
			continue
		}
		if bestAny < 0 {
			bestAny = i
		}
		if depths[i] == 0 {
			bestDepth0 = i
			break
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

// isSafeCutPoint reports whether cutting between runes[i-1] and runes[i] avoids splitting an ASCII/Latin
// word, digit run, version number, identifier, or URL token.
func isSafeCutPoint(runes []rune, i int) bool {
	if i <= 0 || i >= len(runes) {
		return true
	}
	prev, next := runes[i-1], runes[i]
	// Never cut right after a numbered list marker (e.g. "7." or "7. ") so we don't leave an orphaned "7.…".
	k := i - 1
	for k > 0 && unicode.IsSpace(runes[k]) {
		k--
	}
	if runes[k] == '.' && isNumberedListDot(runes, k) {
		return false
	}
	if unicode.IsSpace(prev) || unicode.IsSpace(next) {
		return true
	}
	// Never split inside an active URL token (e.g., https://example.com/a/b).
	if gapInsideURL(runes, i) {
		return false
	}
	// Never split inside a Latin/digit/identifier token (e.g. service-alpha, 1.0.0.29, tmp_*, v2/api).
	if isTokenRune(prev) && isTokenRune(next) {
		return false
	}
	// Never leave an opening bracket dangling right at the cut.
	if isOpenDelim(prev) {
		return false
	}
	// Never start the cut right before a closing bracket or CJK punctuation that belongs to prev.
	if isCloseDelim(next) || isAttachedPunct(next) {
		return false
	}
	// Allow breaks between CJK characters or at CJK/non-CJK boundaries.
	return isCJKRune(prev) || isCJKRune(next) || !isTokenRune(prev) || !isTokenRune(next)
}

func isSentenceEndRune(runes []rune, i int) bool {
	r := runes[i]
	switch r {
	case '。', '？', '！': // i18n-ignore: CJK sentence punctuation
		return true
	case '?', '!':
		if charInsideURL(runes, i) {
			return false
		}
		return i+1 == len(runes) || unicode.IsSpace(runes[i+1]) || isTrailingSentenceClose(runes[i+1]) || isCJKRune(runes[i+1])
	case '.':
		if charInsideURL(runes, i) {
			return false
		}
		if isNumberedListDot(runes, i) {
			return false
		}
		if i > 0 && unicode.IsDigit(runes[i-1]) && i+1 < len(runes) && unicode.IsDigit(runes[i+1]) {
			return false // decimal or version number (e.g. 1.0.0.29)
		}
		if i+1 < len(runes) && (isTokenRune(runes[i+1]) || runes[i+1] == '.') {
			return false // domain/file/ellipsis (e.g. example.com, foo.go, ...)
		}
		return i+1 == len(runes) || unicode.IsSpace(runes[i+1]) || isTrailingSentenceClose(runes[i+1]) || isCJKRune(runes[i+1])
	default:
		return false
	}
}

// isNumberedListDot reports whether runes[i] == '.' is a numbered list marker (1. .. 99.) preceded by
// start-of-string, whitespace, or a list-introducing delimiter and followed by whitespace or CJK text.
func isNumberedListDot(runes []rune, i int) bool {
	if i == 0 || i+1 >= len(runes) || (!unicode.IsSpace(runes[i+1]) && !isCJKRune(runes[i+1])) {
		return false
	}
	dStart := i
	for dStart > 0 && runes[dStart-1] >= '0' && runes[dStart-1] <= '9' {
		dStart--
	}
	digits := i - dStart
	if digits < 1 || digits > 2 || runes[dStart] == '0' {
		return false
	}
	if dStart == 0 {
		return true
	}
	prev := runes[dStart-1]
	if unicode.IsSpace(prev) || isOpenDelim(prev) {
		return true
	}
	switch prev {
	case ':':
		// Do not mistake a time like "13:17." for a numbered list item "17.".
		return dStart < 2 || !unicode.IsDigit(runes[dStart-2])
	case ';', ',', '：', '；', '，', '、': // i18n-ignore: list-introducing punctuation
		return true
	}
	return false
}

func isClauseEndRune(runes []rune, i int) bool {
	r := runes[i]
	switch r {
	case '；', '，', '、', '：': // i18n-ignore: CJK clause punctuation
		return true
	case ';':
		return !charInsideURL(runes, i)
	case ',':
		if charInsideURL(runes, i) {
			return false
		}
		if i > 0 && unicode.IsDigit(runes[i-1]) && i+1 < len(runes) && unicode.IsDigit(runes[i+1]) {
			return false // thousands separator (e.g. 1,516)
		}
		return true
	case ':':
		if charInsideURL(runes, i) {
			return false
		}
		// Only break after ASCII ':' when followed by space or CJK (not 13:17 or https://).
		return i+1 < len(runes) && (unicode.IsSpace(runes[i+1]) || isCJKRune(runes[i+1]))
	case '—', '–', '·':
		return !charInsideURL(runes, i)
	default:
		return false
	}
}

func isURLChar(r rune) bool {
	if r <= 0x20 || r >= 0x7f {
		return false
	}
	switch r {
	case '<', '>', '"', '\'', '(', ')', '[', ']', '{', '}':
		return false
	}
	return true
}

// urlTokenSpan finds the [start, end) rune span of an http(s):// URL containing pos (if any),
// excluding surrounding delimiters, CJK characters, and trailing sentence punctuation.
func urlTokenSpan(runes []rune, pos int) (start, end int, ok bool) {
	if pos < 0 || pos >= len(runes) || !isURLChar(runes[pos]) {
		return 0, 0, false
	}
	start = pos
	for start > 0 && isURLChar(runes[start-1]) {
		start--
	}
	end = pos + 1
	for end < len(runes) && isURLChar(runes[end]) {
		end++
	}
	for end > start {
		switch runes[end-1] {
		case '.', ',', ';', ':', '!', '?':
			end--
			continue
		}
		break
	}
	if end-start < 8 {
		return 0, 0, false
	}
	tok := string(runes[start:end])
	scheme := strings.Index(tok, "https://")
	if httpIdx := strings.Index(tok, "http://"); httpIdx >= 0 && (scheme < 0 || httpIdx < scheme) {
		scheme = httpIdx
	}
	if scheme < 0 {
		return 0, 0, false
	}
	// All characters in tok are ASCII (isURLChar), so byte offset equals rune offset.
	start += scheme
	if end-start < 8 {
		return 0, 0, false
	}
	return start, end, true
}

// gapInsideURL reports whether cutting at the boundary between runes[gap-1] and runes[gap] would
// slice inside an http(s):// URL token. Cuts immediately before or after a URL are allowed.
func gapInsideURL(runes []rune, gap int) bool {
	if gap <= 0 || gap >= len(runes) {
		return false
	}
	if start, end, ok := urlTokenSpan(runes, gap); ok && start < gap && gap < end {
		return true
	}
	if start, end, ok := urlTokenSpan(runes, gap-1); ok && start < gap && gap < end {
		return true
	}
	return false
}

// charInsideURL reports whether runes[idx] belongs to an http(s):// URL token.
func charInsideURL(runes []rune, idx int) bool {
	start, end, ok := urlTokenSpan(runes, idx)
	return ok && start <= idx && idx < end
}

func isTokenRune(r rune) bool {
	if r < utf8.RuneSelf {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '/' || r == '.' || r == ':' || r == '*' || r == '@' || r == '#' || r == '+' || r == '%'
	}
	return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r)
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r)
}

func isOpenDelim(r rune) bool {
	switch r {
	case '(', '[', '{', '（', '「', '『', '【', '“', '‘': // i18n-ignore: opening brackets/quotes
		return true
	}
	return false
}

func isCloseDelim(r rune) bool {
	switch r {
	case ')', ']', '}', '）', '」', '』', '】', '”', '’': // i18n-ignore: closing brackets/quotes
		return true
	}
	return false
}

func isTrailingSentenceClose(r rune) bool {
	return isCloseDelim(r) || r == '"' || r == '\''
}

func isAttachedPunct(r rune) bool {
	switch r {
	case ',', '.', ';', ':', '?', '!', '，', '。', '；', '：', '？', '！', '、': // i18n-ignore: punctuation
		return true
	}
	return false
}

func trimTrailingCutPunct(s string) string {
	return strings.TrimRightFunc(s, func(r rune) bool {
		if unicode.IsSpace(r) {
			return true
		}
		switch r {
		case ',', ';', ':', '-', '—', '–', '·', '，', '；', '：', '、': // i18n-ignore: trailing clause punctuation
			return true
		}
		return false
	})
}

// appendDecisionDetail joins non-empty, non-duplicate detail sections with blank lines, capped at
// decisionEvidenceMaxRunes.
func appendDecisionDetail(parts ...string) string {
	var kept []string
	for _, p := range parts {
		p = cleanDecisionText(p)
		if p == "" {
			continue
		}
		dup := false
		for _, existing := range kept {
			if existing == p || strings.Contains(existing, p) {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	joined := strings.Join(kept, "\n\n")
	if utf8.RuneCountInString(joined) <= decisionEvidenceMaxRunes {
		return joined
	}
	return clipMultilineWordSafe(joined, decisionEvidenceMaxRunes)
}

// clipMultilineWordSafe clips multiline text to at most maxRunes runes while preserving single and
// double newlines (\n and \n\n), never cutting mid-word, and closing any Markdown fences or inline
// formatting delimiters that truncation left open.
func clipMultilineWordSafe(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	budget := maxRunes
	clipped := clipMultilineRaw(s, budget)
	closed := closeOpenMarkdown(clipped)
	for pass := 0; pass < 4; pass++ {
		extra := utf8.RuneCountInString(closed) - maxRunes
		if extra <= 0 {
			return closed
		}
		budget = min(budget-extra, utf8.RuneCountInString(clipped)-extra)
		if budget <= 0 {
			return clipWordSafe(s, maxRunes)
		}
		clipped = clipMultilineRaw(s, budget)
		closed = closeOpenMarkdown(clipped)
	}
	if utf8.RuneCountInString(closed) > maxRunes {
		return clipWordSafe(closed, maxRunes)
	}
	return closed
}

func clipMultilineRaw(s string, maxRunes int) string {
	lines := strings.Split(s, "\n")
	var out []string
	used := 0
	for _, line := range lines {
		sep := 0
		if len(out) > 0 {
			sep = 1 // "\n"
		}
		rem := maxRunes - used - sep
		if rem <= 0 {
			break
		}
		if n := utf8.RuneCountInString(line); n <= rem {
			out = append(out, line)
			used += sep + n
			continue
		}
		if rem >= 16 || len(out) == 0 {
			if _, _, isFence := parseMarkdownFenceOpen(line); !isFence {
				if clipped := clipWordSafe(line, rem); clipped != "" {
					out = append(out, clipped)
				}
			}
		}
		break
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

func parseMarkdownFenceOpen(line string) (ch byte, length int, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch = line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	length = j - i
	if length < 3 {
		return 0, 0, false
	}
	// Backtick fence info strings cannot contain backticks (CommonMark).
	if ch == '`' && strings.IndexByte(line[j:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, length, true
}

func isMarkdownFenceClose(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < minLen {
		return false
	}
	return strings.Trim(line[j:], " \t\r") == ""
}

// closeOpenMarkdown closes any unclosed Markdown fenced code blocks (``` / ~~~), inline code spans (`),
// bold spans (**), and strikethrough spans (~~) so untrusted or truncated evidence_detail can never
// swallow subsequent sections inside a Feishu CardKit collapsible panel.
func closeOpenMarkdown(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	var fenceChar byte
	fenceLen := 0
	inlineTicks := 0
	openBold := false
	openStrike := false

	closeInline := func(idx int) {
		if idx < 0 || (inlineTicks == 0 && !openBold && !openStrike) {
			return
		}
		var suffix strings.Builder
		if inlineTicks > 0 {
			suffix.WriteString(strings.Repeat("`", inlineTicks))
			inlineTicks = 0
		}
		if openBold {
			suffix.WriteString("**")
			openBold = false
		}
		if openStrike {
			suffix.WriteString("~~")
			openStrike = false
		}
		lines[idx] += suffix.String()
	}

	lastContentLine := -1
	for i, line := range lines {
		if fenceLen > 0 {
			if isMarkdownFenceClose(line, fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
			continue
		}
		if ch, n, ok := parseMarkdownFenceOpen(line); ok {
			closeInline(lastContentLine)
			fenceChar, fenceLen = ch, n
			continue
		}
		if strings.TrimSpace(line) == "" {
			closeInline(lastContentLine)
			continue
		}
		lastContentLine = i
		for j := 0; j < len(line); {
			if line[j] == '\\' && j+1 < len(line) && inlineTicks == 0 {
				j += 2
				continue
			}
			if line[j] == '`' {
				k := j
				for k < len(line) && line[k] == '`' {
					k++
				}
				run := k - j
				switch {
				case inlineTicks == 0:
					inlineTicks = run
				case inlineTicks == run:
					inlineTicks = 0
				}
				j = k
				continue
			}
			if inlineTicks == 0 && j+1 < len(line) {
				if line[j] == '*' && line[j+1] == '*' {
					openBold = !openBold
					j += 2
					continue
				}
				if line[j] == '~' && line[j+1] == '~' {
					openStrike = !openStrike
					j += 2
					continue
				}
			}
			j++
		}
	}

	if fenceLen > 0 {
		lines = append(lines, strings.Repeat(string(fenceChar), fenceLen))
	} else {
		closeInline(lastContentLine)
	}
	return strings.Join(lines, "\n")
}

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptAsk) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := splitDecisionText(a.Headline, decisionHeadlineMaxRunes)
		return head, appendDecisionDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := splitDecisionText(a.Reason, decisionHeadlineMaxRunes)
	return head, appendDecisionDetail(overflow, a.EvidenceDetail)
}

// decisionFullQuestion returns the full question text for API/Web/mobile clients and supervisor signals
// without losing explicit evidence_detail or duplicating headline/reason overflow.
func decisionFullQuestion(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	reason := strings.TrimSpace(a.Reason)
	headline := strings.TrimSpace(a.Headline)
	var out []string
	switch {
	case headline != "" && reason != "" && reason != headline:
		prefix := strings.TrimSpace(strings.TrimSuffix(headline, "…"))
		if prefix != "" && strings.Contains(oneLine(reason), prefix) {
			out = append(out, reason)
		} else {
			out = append(out, headline, reason)
		}
	default:
		if base := cmp.Or(reason, headline); base != "" {
			out = append(out, base)
		}
	}
	detail := strings.TrimSpace(a.EvidenceDetail)
	if detail == "" {
		return strings.Join(out, "\n\n")
	}
	paras := strings.Split(detail, "\n\n")
	start := 0
	if len(out) > 0 && headline != "" && out[0] == headline && strings.HasSuffix(headline, "…") && len(paras) > 0 {
		first := strings.TrimSpace(paras[0])
		prefix := strings.TrimSpace(strings.TrimSuffix(headline, "…"))
		if prefix != "" && strings.Contains(first, prefix) && utf8.RuneCountInString(first) >= utf8.RuneCountInString(prefix) {
			out[0] = first
			start = 1
		}
	}
	isCovered := func(p string) bool {
		for _, existing := range out {
			if p == existing || strings.Contains(existing, p) {
				return true
			}
			if strings.HasSuffix(p, "…") {
				trimmed := strings.TrimSpace(strings.TrimSuffix(p, "…"))
				if utf8.RuneCountInString(trimmed) >= 12 && strings.Contains(existing, trimmed) {
					return true
				}
			}
		}
		return false
	}
	for _, raw := range paras[start:] {
		p := strings.TrimSpace(raw)
		if p == "" || isCovered(p) {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "\n\n")
}

func fullOptionLeadsToSlice(options []DecisionOption, full []string, idx int) string {
	if idx >= 0 && idx < len(full) && full[idx] != "" {
		return full[idx]
	}
	if idx >= 0 && idx < len(options) {
		return options[idx].LeadsTo
	}
	return ""
}

func fullOptionLeadsTo(a *acceptAsk, idx int) string {
	if a == nil {
		return ""
	}
	return fullOptionLeadsToSlice(a.Options, a.OptionLeadsFull, idx)
}

func hasOptionLeadsOverflow(a *acceptAsk) bool {
	if a == nil {
		return false
	}
	for _, f := range a.OptionLeadsFull {
		if f != "" {
			return true
		}
	}
	return false
}

func fullDecisionOptions(a *acceptAsk) []DecisionOption {
	if a == nil || len(a.Options) == 0 {
		return nil
	}
	if !hasOptionLeadsOverflow(a) {
		return a.Options
	}
	out := make([]DecisionOption, len(a.Options))
	for i, o := range a.Options {
		o.LeadsTo = fullOptionLeadsTo(a, i)
		out[i] = o
	}
	return out
}

func fullCostOfWaiting(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return cmp.Or(a.CostOfWaitingFull, a.CostOfWaiting)
}
