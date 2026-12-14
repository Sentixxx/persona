package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/closeout"
)

// acceptOpenDecisionError protects the current owner request for a task with a declared contract.
// Review prose and Agent reports are evaluated by the supervisor.
func (s *Service) acceptOpenDecisionError(t Todo) error {
	if t.Supervision == nil || len(t.Supervision.DoneWhen) == 0 {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	if !brief.workModeDeclared() && !brief.CompletionModeNow.Valid() {
		return nil
	}
	a, readable, ok := s.askCopyReadable(t.ID)
	if !readable {
		return errors.New("bare accepted refused: the owner request ledger could not be read. Retry the review")
	}
	if ok && a.AcceptedAt.IsZero() && !acceptAskStale(&a, t) && !acceptAskEnded(&a, t) {
		return errors.New("bare accepted refused: the owner request is still open. Resolve it or withdraw an unneeded decision before accepting")
	}
	return nil
}

// Older agents used a translated Missing label. Normalize only whole field prefixes;
// deliveryCloseout still enforces a complete, final, unquoted report.
var acceptanceReportLabels = strings.NewReplacer("\n- 还缺：", "\n- Missing: ", "\n- 还缺:", "\n- Missing:") // i18n-ignore: legacy report field

const (
	acceptanceGapCriterionSource = "criterion not met"
	acceptanceGapEvidenceSource  = "check evidence"
	acceptanceGapMissingSource   = "Closeout Missing"
	acceptanceGapWaitingSource   = "Closeout Waiting"
)

// acceptanceGap keeps the unstable report text together with the check and, when
// available, the current done_when criterion that gives it a stable identity.
type acceptanceGap struct {
	Text       string
	Criterion  string
	CheckIndex int
	Source     string
}

// acceptanceGapDisposition is the supervisor's deferred-scope hand-off. Follow-up
// existence and linkage are enforced again by the review write boundary.
type acceptanceGapDisposition struct {
	scope         string
	followUpID    string
	followUp      Todo
	followUpKnown bool
	doneWhen      []string
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptanceGapDisposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
	if followUpID != "" {
		d.followUp, d.followUpKnown = s.todoNow(followUpID)
	}
	return d
}

func checkAcceptanceGap(check ReviewCheck, index int, doneWhen []string) (acceptanceGap, bool) {
	criterion := stableAcceptanceCriterion(check.Criterion, doneWhen)
	switch {
	case !check.Met:
		return acceptanceGap{Text: check.Criterion, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapCriterionSource}, true
	case evidencestore.EvidenceHasGap(check.Evidence):
		return acceptanceGap{Text: check.Evidence, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapEvidenceSource}, true
	default:
		return acceptanceGap{}, false
	}
}

// stableAcceptanceCriterion only adopts a criterion from the current ledger. A
// caller cannot make arbitrary evidence easier to defer by renaming its check.
func stableAcceptanceCriterion(criterion string, doneWhen []string) string {
	key := acceptanceNormalizedWords(criterion)
	if key == "" {
		return ""
	}
	for _, current := range doneWhen {
		if acceptanceNormalizedWords(current) == key {
			return current
		}
	}
	return ""
}

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	var gaps []acceptanceGap
	for i, check := range checks {
		if gap, ok := checkAcceptanceGap(check, i, disposition.doneWhen); ok {
			gaps = append(gaps, gap)
		}
	}
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		if current, linked := s.taskOf(ctx, agent.MachineID, agent.SessionID); !linked || current.ID != t.ID {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		// Apply the same task attribution as reportedTaskPR: a latest turn that
		// answers another request, a peer/side/injected exchange, or a reply older
		// than the link is not this task's report and cannot gate it. Unlike the PR
		// reader, re-fetch a clipped final report in full so a Missing/Waiting line
		// past the preview limit is still seen (ARK review #21629).
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnExchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			if c, _, ok := closeout.Parse(report); ok {
				// An outstanding Closeout Waiting line is the same hand-off signal as
				// Missing: bare acceptance must name a disposition for it too (#21629).
				if c.Missing != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Missing, Source: acceptanceGapMissingSource})
				}
				if c.Waiting != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Waiting, Source: acceptanceGapWaitingSource})
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if disposition.covers(gap) {
			continue
		}
		if !evidencestore.ReviewDeclinesGap(note+"\n"+reason, gap.Text) {
			location := gap.Source
			if gap.CheckIndex > 0 {
				location = fmt.Sprintf("%s, check %d", gap.Source, gap.CheckIndex)
			}
			criterionHint := ""
			if gap.Criterion != "" && acceptanceNormalizedWords(gap.Criterion) != acceptanceNormalizedWords(gap.Text) {
				criterionHint = fmt.Sprintf(" For this check, deferred_scope may name its current criterion %q instead of unstable or clipped evidence text.", clip(gap.Criterion, 300))
			}
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap (%s) %q. Use rework, needs_user, deferred_scope naming the criterion or the linked follow-up's title/scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note.%s nothing was written", location, clip(gap.Text, 300), criterionHint)
		}
	}
	return nil
}

// covers reports whether the supervisor named this gap through the deferred
// scope. An ID alone never covers a gap, and the no-follow-up rationale path is
// deliberately unchanged: it still has to quote the exact unstable gap text.
func (d acceptanceGapDisposition) covers(gap acceptanceGap) bool {
	if d.followUpID == "" || strings.TrimSpace(d.scope) == "" {
		return false
	}
	// Preserve the original exact, case-insensitive one-line behavior.
	if strings.Contains(strings.ToLower(oneLine(d.scope)), strings.ToLower(oneLine(gap.Text))) {
		return true
	}
	if gap.Criterion != "" && acceptanceTextMentions(d.scope, gap.Criterion) {
		return true
	}
	if !d.followUpKnown {
		return false
	}
	for _, part := range acceptanceFollowUpParts(d.followUp) {
		if !acceptanceTextsCorrespond(d.scope, part) {
			continue
		}
		if acceptanceTextsCorrespond(gap.Text, part) || gap.Criterion != "" && acceptanceTextsCorrespond(gap.Criterion, part) {
			return true
		}
	}
	return false
}

func (d acceptanceGapDisposition) coversCheck(text, criterion string) bool {
	return d.covers(acceptanceGap{Text: text, Criterion: stableAcceptanceCriterion(criterion, d.doneWhen)})
}

// acceptanceTextMentions is a normalized phrase test. Punctuation and spacing
// may differ, but a short Latin word must match on a token boundary.
func acceptanceTextMentions(text, phrase string) bool {
	haystack := acceptanceNormalizedWords(text)
	needle := acceptanceNormalizedWords(phrase)
	if haystack == "" || needle == "" {
		return false
	}
	for start := 0; ; {
		at := strings.Index(haystack[start:], needle)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(needle)
		beforeOK := at == 0 || !acceptanceASCIIWord(haystack[at-1]) || !acceptanceASCIIWord(needle[0])
		afterOK := end == len(haystack) || !acceptanceASCIIWord(haystack[end]) || !acceptanceASCIIWord(needle[len(needle)-1])
		if beforeOK && afterOK {
			return true
		}
		start = at + 1
		if start >= len(haystack) {
			return false
		}
	}
}

func acceptanceASCIIWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

func acceptanceNormalizedWords(text string) string {
	var b strings.Builder
	space := false
	flushSpace := func() {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			space = false
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushSpace()
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// acceptanceTextsCorrespond accepts the same normalized text or substantial
// overlap of distinctive tokens. At least two tokens must agree, so one shared
// keyword cannot connect unrelated scope, follow-up and gap prose.
func acceptanceTextsCorrespond(a, b string) bool {
	na, nb := acceptanceNormalizedWords(a), acceptanceNormalizedWords(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ta, tb := acceptanceTextTokens(a), acceptanceTextTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	shared := 0
	for token := range ta {
		if _, ok := tb[token]; ok {
			shared++
		}
	}
	if shared < 2 {
		return false
	}
	small := min(len(ta), len(tb))
	if shared == small {
		// Every distinctive token of the shorter side is present. The longer side
		// may add words such as "sign-off" or "real release".
		return true
	}
	return float64(shared)/float64(small) >= 0.5
}

var acceptanceGenericTokens = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "by": {},
	"check": {}, "checks": {}, "complete": {}, "completed": {}, "done": {}, "evidence": {},
	"for": {}, "from": {}, "in": {}, "into": {}, "is": {}, "it": {}, "missing": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "pending": {}, "remaining": {}, "report": {},
	"still": {}, "task": {}, "tasks": {}, "that": {}, "the": {}, "this": {}, "to": {},
	"up": {}, "waiting": {}, "when": {}, "with": {}, "work": {},
}

func acceptanceTextTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := latin.String()
		if len(word) >= 2 {
			if _, generic := acceptanceGenericTokens[word]; !generic {
				tokens[word] = struct{}{}
			}
		}
		latin.Reset()
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) == 1 {
			tokens[string(cjk)] = struct{}{}
		}
		for i := 0; i+1 < len(cjk); i++ {
			tokens[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = nil
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			flushCJK()
			latin.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flushLatin()
			cjk = append(cjk, r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

func acceptanceFollowUpParts(followUp Todo) []string {
	parts := []string{}
	if strings.TrimSpace(followUp.Title) != "" {
		parts = append(parts, followUp.Title)
	}
	for _, line := range strings.FieldsFunc(followUp.Notes, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ';' || r == '；' || r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
	}) {
		// i18n-ignore: match list markers in the linked task's original notes.
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*#0123456789.)、 "))
		if line != "" {
			parts = append(parts, line)
		}
	}
	return parts
}
