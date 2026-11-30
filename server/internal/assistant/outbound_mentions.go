package assistant

import (
	"errors"
	"fmt"
	"html"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	maxOutboundMessageBytes     = 16000
	maxOutboundMentions         = 50
	maxOutboundMentionNameRunes = 80
	maxOutboundChatTitleRunes   = 120
)

// outboundMention is an optional structured @mention entry supplied to message_send.
type outboundMention struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
}

// outboundMentionBinding links a human-readable @token shown in the approval
// card and EditableText to a validated Feishu/Lark user_id and wire name.
type outboundMentionBinding struct {
	userID   string // canonical "all" or "ou_..."
	wireName string // unescaped display name written inside <at>...</at> (XML-escaped on emit)
	token    string // display label without leading '@' used in Summary and EditableText
	isAll    bool
	order    int
}

type parsedOutboundMessage struct {
	wireText      string
	editableText  string
	mentionLabels []string
	bindings      []outboundMentionBinding
}

var (
	// outboundNonFencedSkipRe matches non-prose spans within non-fenced text that
	// must never have @mentions substituted inside them: inline code spans,
	// Markdown HTTP(S) links, bare HTTP(S) URLs, and any <at ...>...</at> tags
	// (valid or malformed, single-line or multi-line). Only the <at> branch starts
	// with '<'.
	outboundNonFencedSkipRe = lazyre.New("`[^`\\r\\n]+`|\\[[^\\]\\r\\n]+\\]\\((?i:https?)://[^\\s<>()]+\\)|(?i:https?)://[^\\s<>()]+|(?is:<at(?:\\s[^>]*)?>.*?</at>)")
	outboundExactAtTagRe    = lazyre.New(`^<at\s+user_id="([^"]+)">([^<]*)</at>$`)
	outboundXMLEscaper      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	errOutboundMentionBad   = errors.New("invalid mention in message_send")
	errOutboundEditedEmpty  = errors.New("edited message text must not be blank")
	errOutboundEditedLimit  = errors.New("edited message text exceeds the 16000 UTF-8 byte limit")
	errOutboundEditedUTF8   = errors.New("edited message text must be valid UTF-8")
)

func isUnsafeOutboundBidiRune(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

// stripUnsafeOutboundDisplay removes ANSI/CSI/OSC escape sequences, C0/C1
// control characters, Unicode BiDi controls, and invalid UTF-8 from untrusted
// remote read-only metadata (such as chat titles) or owner deny notes. Never
// call this on outgoing user-approved message text.
func stripUnsafeOutboundDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI: ESC [ <params> <intermediates> <final>
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC: ESC ] ... (BEL or ESC \)
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnsafeOutboundBidiRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hasUnsafeOutboundDisplay reports whether s contains ESC/ANSI, disallowed C0/C1
// control characters, Unicode BiDi controls, line/paragraph separators, or
// invalid UTF-8 bytes.
func hasUnsafeOutboundDisplay(s string, allowNewlines bool) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		i += size
		if r == 0x1b || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnsafeOutboundBidiRune(r) || r == 0x2028 || r == 0x2029 {
			return true
		}
		if r < 0x20 {
			if allowNewlines && (r == '\n' || r == '\r' || r == '\t') {
				continue
			}
			return true
		}
	}
	return false
}

// sanitizeOutboundDisplay cleans untrusted remote metadata into a bounded
// single-line display string safe to embed in approval cards.
func sanitizeOutboundDisplay(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

// sanitizeOwnerDenyNote strips ANSI/CSI/OSC, C0/C1 controls, NUL, BiDi
// controls, and invalid UTF-8 from an owner's rejection note and bounds it to
// at most clarifyQuestionRunes (1000) runes before forwarding it to the agent.
func sanitizeOwnerDenyNote(raw string) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(raw)), " ")
	runes := []rune(clean)
	if len(runes) > clarifyQuestionRunes {
		return string(runes[:clarifyQuestionRunes-1]) + "…"
	}
	return clean
}

// normalizeOutboundMentionUserID validates a Feishu/Lark <at user_id="...">
// identifier. Only "all" (case-folded to "all") and exact open_id values
// ("ou_" + 1..125 ASCII letters/digits/underscore/hyphen) are accepted.
func normalizeOutboundMentionUserID(raw string) (canon string, isAll bool, ok bool) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 128 {
		return "", false, false
	}
	if strings.EqualFold(id, "all") {
		return "all", true, true
	}
	if !strings.HasPrefix(id, "ou_") || len(id) < 4 {
		return "", false, false
	}
	for _, ch := range id[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return "", false, false
		}
	}
	return id, false, true
}

func isAllOutboundMentionLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "all", "everyone", "所有人", "全体成员", "全員": // i18n-ignore: matches Feishu/Lark localized @all mention labels in input text
		return true
	}
	return false
}

func xmlEscapeOutboundMention(name string) string {
	return outboundXMLEscaper.Replace(name)
}

func formatOutboundAtTag(userID, wireName string) (string, error) {
	canon, _, ok := normalizeOutboundMentionUserID(userID)
	if !ok {
		return "", fmt.Errorf("%w: invalid user_id", errOutboundMentionBad)
	}
	return `<at user_id="` + canon + `">` + xmlEscapeOutboundMention(wireName) + `</at>`, nil
}

func mentionBaseToken(userID, wireName string, isAll bool) string {
	label := wireName
	if label == "" {
		if isAll {
			label = "all"
		} else {
			label = userID
		}
	}
	if isAll && !isAllOutboundMentionLabel(label) {
		label += " (all)"
	}
	return label
}

type outboundRawLine struct {
	start int
	end   int // exclusive byte offset including eol
	body  string
	eol   string
}

// splitOutboundLines splits text on \r\n, \n, and bare \r uniformly while
// preserving exact byte offsets and original line endings.
func splitOutboundLines(text string) []outboundRawLine {
	var lines []outboundRawLine
	for start := 0; start < len(text); {
		i := start
		for i < len(text) && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		if i >= len(text) {
			lines = append(lines, outboundRawLine{start: start, end: len(text), body: text[start:]})
			break
		}
		eol := text[i : i+1]
		next := i + 1
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			eol = "\r\n"
			next = i + 2
		}
		lines = append(lines, outboundRawLine{start: start, end: next, body: text[start:i], eol: eol})
		start = next
	}
	return lines
}

type outboundSpan struct {
	start int
	end   int
	isAt  bool
}

// findProtectedOutboundSpans returns sorted, disjoint non-prose spans: closed
// fenced code blocks, inline code spans, Markdown HTTP(S) links, bare HTTP(S)
// URLs, and <at ...>...</at> tags outside code/links/URLs.
func findProtectedOutboundSpans(text string) []outboundSpan {
	if text == "" {
		return nil
	}
	lines := splitOutboundLines(text)
	var spans []outboundSpan

	scanNonFenced := func(chunkStart, chunkEnd int) {
		if chunkEnd <= chunkStart {
			return
		}
		chunk := text[chunkStart:chunkEnd]
		for _, loc := range outboundNonFencedSkipRe.FindAllStringIndex(chunk, -1) {
			absStart := chunkStart + loc[0]
			absEnd := chunkStart + loc[1]
			spans = append(spans, outboundSpan{
				start: absStart,
				end:   absEnd,
				isAt:  text[absStart] == '<',
			})
		}
	}

	chunkStart := 0
	for i := 0; i < len(lines); {
		if mentionFenceOpenRe.MatchString(lines[i].body) {
			j := i + 1
			for j < len(lines) && !mentionFenceCloseRe.MatchString(lines[j].body) {
				j++
			}
			if j < len(lines) {
				scanNonFenced(chunkStart, lines[i].start)
				spans = append(spans, outboundSpan{start: lines[i].start, end: lines[j].end, isAt: false})
				chunkStart = lines[j].end
				i = j + 1
				continue
			}
		}
		i++
	}
	scanNonFenced(chunkStart, len(text))
	return spans
}

// prepareOutboundMessage parses valid inline <at user_id="...">Name</at> tags
// and optional structured mentions into a clean human-readable editableText
// (free of raw XML tags), readable mention labels for the approval card summary,
// and the validated Feishu wire text. Invalid or unsafe inline tags are left
// verbatim so nothing is silently hidden from the owner.
func prepareOutboundMessage(rawText string, structured []outboundMention) (parsedOutboundMessage, error) {
	if !utf8.ValidString(rawText) {
		return parsedOutboundMessage{}, errors.New("message text must be valid UTF-8")
	}
	if len(structured) > maxOutboundMentions {
		return parsedOutboundMessage{}, fmt.Errorf("%w: at most %d mentions are allowed", errOutboundMentionBad, maxOutboundMentions)
	}

	spans := findProtectedOutboundSpans(rawText)
	byUser := map[string]*outboundMentionBinding{}
	var ordered []*outboundMentionBinding
	validAt := map[int]string{} // span index -> canonical userID
	inlineBound := map[string]bool{}

	for idx, sp := range spans {
		if !sp.isAt {
			continue
		}
		m := outboundExactAtTagRe.FindStringSubmatch(rawText[sp.start:sp.end])
		if m == nil {
			continue
		}
		canonID, isAll, ok := normalizeOutboundMentionUserID(m[1])
		if !ok {
			continue
		}
		rawBody := m[2]
		if hasUnsafeOutboundDisplay(rawBody, false) {
			continue
		}
		unescaped := html.UnescapeString(rawBody)
		if hasUnsafeOutboundDisplay(unescaped, false) {
			continue
		}
		name := strings.TrimSpace(unescaped)
		if name != "" && (strings.Contains(name, "@") || utf8.RuneCountInString(name) > maxOutboundMentionNameRunes) {
			continue
		}
		if existing, exists := byUser[canonID]; exists {
			// Reject conflicting inline names (including empty vs non-empty) so
			// card display and wire payload stay strictly 1:1 WYSIWYG.
			if existing.wireName != name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: duplicate user_id has conflicting inline mention names", errOutboundMentionBad)
			}
		} else {
			b := &outboundMentionBinding{
				userID:   canonID,
				wireName: name,
				isAll:    isAll,
				order:    len(ordered),
			}
			byUser[canonID] = b
			ordered = append(ordered, b)
		}
		validAt[idx] = canonID
		inlineBound[canonID] = true
	}

	// Validate structured mentions strictly (fail closed).
	type cleanStructured struct {
		userID string
		name   string
		isAll  bool
	}
	var extra []cleanStructured
	structByID := map[string]string{}
	structByName := map[string]string{}
	for _, m := range structured {
		canonID, isAll, ok := normalizeOutboundMentionUserID(m.UserID)
		if !ok {
			return parsedOutboundMessage{}, fmt.Errorf("%w: user_id must be an exact ou_ open_id or all", errOutboundMentionBad)
		}
		if m.Name == "" || strings.TrimSpace(m.Name) != m.Name || !utf8.ValidString(m.Name) ||
			hasUnsafeOutboundDisplay(m.Name, false) || strings.Contains(m.Name, "@") ||
			utf8.RuneCountInString(m.Name) > maxOutboundMentionNameRunes {
			return parsedOutboundMessage{}, fmt.Errorf("%w: name must be a single clean non-empty line without @ (at most %d characters)", errOutboundMentionBad, maxOutboundMentionNameRunes)
		}
		if prev, exists := structByID[canonID]; exists {
			if prev != m.Name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: duplicate user_id has conflicting names", errOutboundMentionBad)
			}
			continue
		}
		if prevID, exists := structByName[m.Name]; exists && prevID != canonID {
			return parsedOutboundMessage{}, fmt.Errorf("%w: two mentioned users cannot share the same name", errOutboundMentionBad)
		}
		if existing, exists := byUser[canonID]; exists && existing.wireName != m.Name {
			return parsedOutboundMessage{}, fmt.Errorf("%w: mention name conflicts with inline tag for the same user_id", errOutboundMentionBad)
		}
		for _, existing := range ordered {
			if existing.userID != canonID && existing.wireName == m.Name {
				return parsedOutboundMessage{}, fmt.Errorf("%w: mention name conflicts with another mentioned user", errOutboundMentionBad)
			}
		}
		structByID[canonID] = m.Name
		structByName[m.Name] = canonID
		extra = append(extra, cleanStructured{userID: canonID, name: m.Name, isAll: isAll})
	}
	for _, m := range extra {
		if _, exists := byUser[m.userID]; !exists {
			b := &outboundMentionBinding{
				userID:   m.userID,
				wireName: m.name,
				isAll:    m.isAll,
				order:    len(ordered),
			}
			byUser[m.userID] = b
			ordered = append(ordered, b)
		}
	}
	if len(ordered) > maxOutboundMentions {
		return parsedOutboundMessage{}, fmt.Errorf("%w: at most %d distinct mentions are allowed", errOutboundMentionBad, maxOutboundMentions)
	}

	// Assign display tokens and resolve all collisions to a fixpoint so every
	// binding has a globally unique @token (preventing @all or cross-user hijack).
	for _, b := range ordered {
		b.token = mentionBaseToken(b.userID, b.wireName, b.isAll)
	}
	for {
		tokenCounts := make(map[string]int, len(ordered))
		for _, b := range ordered {
			tokenCounts[b.token]++
		}
		collided := false
		for _, b := range ordered {
			if tokenCounts[b.token] > 1 {
				b.token = b.token + " (" + b.userID + ")"
				collided = true
			}
		}
		if !collided {
			break
		}
	}

	// Precompute canonical wire tags for all bindings.
	wireTagByUser := make(map[string]string, len(ordered))
	for _, b := range ordered {
		tag, err := formatOutboundAtTag(b.userID, b.wireName)
		if err != nil {
			return parsedOutboundMessage{}, err
		}
		wireTagByUser[b.userID] = tag
	}

	// Structured mentions not already embedded via inline <at> tags participate
	// in the single-pass raw prose scan, longest-name first.
	type proseCandidate struct {
		matchName string
		binding   *outboundMentionBinding
		wireTag   string
	}
	var candidates []proseCandidate
	for _, m := range extra {
		if inlineBound[m.userID] {
			continue
		}
		b := byUser[m.userID]
		candidates = append(candidates, proseCandidate{
			matchName: m.name,
			binding:   b,
			wireTag:   wireTagByUser[b.userID],
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if len(candidates[i].matchName) != len(candidates[j].matchName) {
			return len(candidates[i].matchName) > len(candidates[j].matchName)
		}
		return candidates[i].binding.order < candidates[j].binding.order
	})

	// Single-pass scan over rawText: rewrite valid inline <at> spans and raw
	// prose @Name occurrences into editBuf and wireBuf simultaneously while
	// leaving fences, inline code, links, bare URLs, and invalid <at> spans intact.
	var editBuf, wireBuf strings.Builder
	editBuf.Grow(len(rawText))
	wireBuf.Grow(len(rawText))
	var editLast byte
	var editHasLast bool
	writeEdit := func(s string) {
		if s == "" {
			return
		}
		editBuf.WriteString(s)
		editLast = s[len(s)-1]
		editHasLast = true
	}
	writeEditByte := func(c byte) {
		editBuf.WriteByte(c)
		editLast = c
		editHasLast = true
	}

	matchedInProse := map[string]bool{}
	writeProseGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := rawText[segStart:segEnd]
		if len(candidates) == 0 || !strings.ContainsRune(seg, '@') {
			writeEdit(seg)
			wireBuf.WriteString(seg)
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' {
				prevIsEmail := false
				if i > 0 {
					prevIsEmail = isEmailLocalChar(seg[i-1])
				} else if segStart > 0 {
					prevIsEmail = isEmailLocalChar(rawText[segStart-1])
				}
				if !prevIsEmail {
					rest := seg[i+1:]
					matched := false
					for _, c := range candidates {
						if strings.HasPrefix(rest, c.matchName) && isOutboundMentionBoundary(rawText[segStart+i+1+len(c.matchName):]) {
							if editHasLast && isEmailLocalChar(editLast) {
								writeEditByte(' ')
							}
							writeEditByte('@')
							writeEdit(c.binding.token)
							wireBuf.WriteString(c.wireTag)
							matchedInProse[c.binding.userID] = true
							i += 1 + len(c.matchName)
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			writeEditByte(seg[i])
			wireBuf.WriteByte(seg[i])
			i++
		}
	}

	pos := 0
	for idx, sp := range spans {
		writeProseGap(pos, sp.start)
		if uid, ok := validAt[idx]; ok {
			b := byUser[uid]
			// Preserve leading boundary in EditableText so editing does not fuse
			// @token onto an email-local prefix (e.g. "1." or a preceding @token).
			if editHasLast && isEmailLocalChar(editLast) {
				writeEditByte(' ')
			}
			writeEditByte('@')
			writeEdit(b.token)
			// Preserve trailing boundary in EditableText if the original tag abutted an identifier character.
			if sp.end < len(rawText) && !isOutboundMentionBoundary(rawText[sp.end:]) {
				writeEditByte(' ')
			}
			wireBuf.WriteString(wireTagByUser[b.userID])
		} else {
			raw := rawText[sp.start:sp.end]
			writeEdit(raw)
			wireBuf.WriteString(raw)
		}
		pos = sp.end
	}
	writeProseGap(pos, len(rawText))

	editableText := editBuf.String()
	wireText := wireBuf.String()

	// Prepend any structured mentions that were neither inline nor matched in raw prose.
	var toPrepend []*outboundMentionBinding
	for _, m := range extra {
		if inlineBound[m.userID] || matchedInProse[m.userID] {
			continue
		}
		toPrepend = append(toPrepend, byUser[m.userID])
	}
	if len(toPrepend) > 0 {
		var editPrefix, wirePrefix strings.Builder
		for _, b := range toPrepend {
			editPrefix.WriteByte('@')
			editPrefix.WriteString(b.token)
			editPrefix.WriteByte(' ')
			wirePrefix.WriteString(wireTagByUser[b.userID])
			wirePrefix.WriteByte(' ')
		}
		editableText = editPrefix.String() + editableText
		wireText = wirePrefix.String() + wireText
	}

	bindings := make([]outboundMentionBinding, len(ordered))
	labels := make([]string, len(ordered))
	for i, b := range ordered {
		bindings[i] = *b
		labels[i] = "@" + b.token
	}
	return parsedOutboundMessage{
		wireText:      wireText,
		editableText:  editableText,
		mentionLabels: labels,
		bindings:      bindings,
	}, nil
}

// applyEditedOutboundText validates owner-edited text and safely restores
// <at user_id="...">escapedName</at> tags for bound @tokens still present in
// prose. Mentions removed by the owner are pruned; unverified @names stay plain
// text; final UTF-8 byte length is enforced after tag restoration (fail-closed).
func applyEditedOutboundText(orig parsedOutboundMessage, edited string) (wireText string, changed bool, err error) {
	if !utf8.ValidString(edited) {
		return "", false, errOutboundEditedUTF8
	}
	if strings.TrimSpace(edited) == "" {
		return "", false, errOutboundEditedEmpty
	}
	if edited == orig.editableText {
		// Unchanged editable body keeps the exact original wire representation.
		if len(orig.wireText) > maxOutboundMessageBytes {
			return "", false, errOutboundEditedLimit
		}
		return orig.wireText, false, nil
	}
	wire := edited
	if len(orig.bindings) > 0 {
		wire, err = replaceOutboundMentionTokens(edited, orig.bindings)
		if err != nil {
			return "", false, err
		}
	}
	if strings.TrimSpace(wire) == "" {
		return "", false, errOutboundEditedEmpty
	}
	if len(wire) > maxOutboundMessageBytes {
		return "", false, errOutboundEditedLimit
	}
	return wire, wire != orig.wireText, nil
}

func isEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func isOutboundCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// isOutboundMentionBoundary allows non-spaced CJK prose immediately following a
// mention (e.g. "请@Alice今天看下" or "请@张三今天看下") while still rejecting
// identifier/Latin continuations such as "@AliceSmith", "@Alice_2", or "@Alice1".
func isOutboundMentionBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if isOutboundCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
}

// replaceOutboundMentionTokens rewrites prose occurrences of @<binding.token>
// into XML-escaped <at user_id="...">...</at> tags while skipping fenced code
// blocks, inline code spans, Markdown HTTP(S) links, bare HTTP(S) URLs, and
// existing <at ...>...</at> tags.
func replaceOutboundMentionTokens(text string, bindings []outboundMentionBinding) (string, error) {
	if len(bindings) == 0 || text == "" {
		return text, nil
	}
	sorted := append([]outboundMentionBinding(nil), bindings...)
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i].token) != len(sorted[j].token) {
			return len(sorted[i].token) > len(sorted[j].token)
		}
		return sorted[i].order < sorted[j].order
	})
	rendered := make([]string, len(sorted))
	for i, b := range sorted {
		tag, err := formatOutboundAtTag(b.userID, b.wireName)
		if err != nil {
			return "", err
		}
		rendered[i] = tag
	}

	spans := findProtectedOutboundSpans(text)
	var out strings.Builder
	out.Grow(len(text))

	replaceGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := text[segStart:segEnd]
		if !strings.ContainsRune(seg, '@') {
			out.WriteString(seg)
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' {
				prevIsEmail := false
				if i > 0 {
					prevIsEmail = isEmailLocalChar(seg[i-1])
				} else if segStart > 0 {
					prevIsEmail = isEmailLocalChar(text[segStart-1])
				}
				if !prevIsEmail {
					rest := seg[i+1:]
					matched := false
					for idx, b := range sorted {
						if b.token != "" && strings.HasPrefix(rest, b.token) && isOutboundMentionBoundary(text[segStart+i+1+len(b.token):]) {
							out.WriteString(rendered[idx])
							i += 1 + len(b.token)
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			out.WriteByte(seg[i])
			i++
		}
	}

	pos := 0
	for _, sp := range spans {
		replaceGap(pos, sp.start)
		out.WriteString(text[sp.start:sp.end])
		pos = sp.end
	}
	replaceGap(pos, len(text))
	return out.String(), nil
}

// preparedOutboundMentions converts validated mention bindings into generic
// connectorwire.OutboundMention entries using the human-readable display token
// that appears literally after '@' in editableText.
func preparedOutboundMentions(bindings []outboundMentionBinding) []connectorwire.OutboundMention {
	if len(bindings) == 0 {
		return nil
	}
	out := make([]connectorwire.OutboundMention, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, connectorwire.OutboundMention{
			Ref:  b.userID,
			Name: b.token,
		})
	}
	return out
}

// survivingOutboundMentions returns only the validated mention bindings whose
// @<token> still appears in prose (outside code fences, inline code, links,
// bare URLs, email addresses, and raw <at> tags) in edited, preserving their
// original binding order and deduplicating repeated occurrences.
func survivingOutboundMentions(edited string, bindings []outboundMentionBinding) []connectorwire.OutboundMention {
	if len(bindings) == 0 || edited == "" || !strings.ContainsRune(edited, '@') {
		return nil
	}
	sorted := append([]outboundMentionBinding(nil), bindings...)
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i].token) != len(sorted[j].token) {
			return len(sorted[i].token) > len(sorted[j].token)
		}
		return sorted[i].order < sorted[j].order
	})

	survived := make(map[string]bool, len(bindings))
	scanGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := edited[segStart:segEnd]
		if !strings.ContainsRune(seg, '@') {
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' {
				prevIsEmail := false
				if i > 0 {
					prevIsEmail = isEmailLocalChar(seg[i-1])
				} else if segStart > 0 {
					prevIsEmail = isEmailLocalChar(edited[segStart-1])
				}
				if !prevIsEmail {
					rest := seg[i+1:]
					matched := false
					for _, b := range sorted {
						if b.token != "" && strings.HasPrefix(rest, b.token) && isOutboundMentionBoundary(edited[segStart+i+1+len(b.token):]) {
							survived[b.userID] = true
							i += 1 + len(b.token)
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			i++
		}
	}

	spans := findProtectedOutboundSpans(edited)
	pos := 0
	for _, sp := range spans {
		scanGap(pos, sp.start)
		pos = sp.end
	}
	scanGap(pos, len(edited))

	if len(survived) == 0 {
		return nil
	}
	out := make([]connectorwire.OutboundMention, 0, len(survived))
	for _, b := range bindings {
		if survived[b.userID] {
			out = append(out, connectorwire.OutboundMention{
				Ref:  b.userID,
				Name: b.token,
			})
		}
	}
	return out
}
