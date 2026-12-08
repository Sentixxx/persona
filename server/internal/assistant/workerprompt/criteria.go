// Package workerprompt removes repeated acceptance text while preserving the assignment and supervisor criteria.
//
//persona:layer library
package workerprompt

import (
	"github.com/nwverse/persona/server/internal/lazyre"
	"strings"
	"unicode/utf8"
)

var workerChecklistMarker = lazyre.New(`^(?:(?:[-*+•]|\p{Nd}+[.)]) +|\p{Nd}+[、．）] *)?(?:\[[ xX]\] +)?`)
var workerCriterionMarkup = lazyre.New("(`+[^`]+`+)|" + `\*\*([^*]+)\*\*|__([^_]+)__`)

const workerCriterionPunctuation = ".,;:!?…。，、；：！？"

// workerPromptCriteria removes criteria already supplied as checklist lines or longer clauses in the assignment.
// The supervisor keeps the original criteria and the worker sees the original wording of any remaining criteria.
func Criteria(prompt, context string, doneWhen []string) []string {
	if len(doneWhen) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var paragraphs []string
	for _, body := range []string{prompt, context} {
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			lines[i] = normalizeWorkerCriterionLine(line)
			seen[trimWorkerCriterion(lines[i])] = true
		}
		for paragraph := range strings.SplitSeq(strings.Join(lines, "\n"), "\n\n") {
			paragraphs = append(paragraphs, strings.Join(strings.Fields(paragraph), " "))
		}
	}
	var criteria []string
	for _, criterion := range doneWhen {
		normalized := trimWorkerCriterion(normalizeWorkerCriterionLine(criterion))
		if !seen[normalized] && !workerCriterionInParagraphs(normalized, paragraphs) {
			criteria = append(criteria, criterion)
		}
	}
	return criteria
}

func normalizeWorkerCriterionLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = workerChecklistMarker.ReplaceAllString(text, "")
	// Keep emphasis-like characters inside inline code literal.
	text = workerCriterionMarkup.ReplaceAllString(text, "$1$2$3")
	return strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
}

func trimWorkerCriterion(text string) string {
	return strings.Trim(text, " \"'“”‘’"+workerCriterionPunctuation)
}

// workerCriterionInParagraphs checks longer criteria at clause boundaries so short phrases and partial clauses
// cannot erase a new requirement merely because they share words with the assignment.
func workerCriterionInParagraphs(criterion string, paragraphs []string) bool {
	if utf8.RuneCountInString(criterion) < 20 {
		return false
	}
	for _, paragraph := range paragraphs {
		for start := 0; start < len(paragraph); {
			index := strings.Index(paragraph[start:], criterion)
			if index < 0 {
				break
			}
			i := start + index
			start = i + len(criterion)
			before := strings.TrimSpace(paragraph[:i])
			after := strings.TrimSpace(paragraph[start:])
			left, _ := utf8.DecodeLastRuneInString(before)
			right, _ := utf8.DecodeRuneInString(after)
			if (before == "" || strings.ContainsRune(workerCriterionPunctuation, left)) &&
				(after == "" || strings.ContainsRune(workerCriterionPunctuation, right)) {
				return true
			}
		}
	}
	return false
}
