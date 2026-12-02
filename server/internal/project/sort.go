package project

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SignalPriority is the owner's relative priority for a Project's rules. The zero SignalPriority is normal priority.
type SignalPriority struct{ signalPriority int }

// ParseSignalPriority records a rule priority. Zero is the default.
func ParseSignalPriority(priority int) SignalPriority {
	return SignalPriority{signalPriority: priority}
}

// Wire returns the persisted priority. Adapters only.
func (p SignalPriority) Wire() int { return p.signalPriority }

// SortRank orders rule matches by priority, machine scope, and pattern length. The zero SortRank is unscoped.
type SortRank struct {
	priority SignalPriority
	machine  machineSpecific
	length   patternLength
}

type machineSpecific struct{ machineSpecific int }
type patternLength struct{ patternLength int }

// ParseSortRank ranks a match, preferring a computer-specific pattern on a tie.
func ParseSortRank(priority SignalPriority, scoped bool, length int) SortRank {
	scope := 0
	if scoped {
		scope = 1
	}
	return SortRank{priority: priority, machine: machineSpecific{machineSpecific: scope}, length: patternLength{patternLength: length}}
}

type sortLevel struct{ sortLevel uint8 }

func sortRule() sortLevel    { return sortLevel{1} }
func sortBinding() sortLevel { return sortLevel{2} }
func sortMaster() sortLevel  { return sortLevel{3} }
func sortTodo() sortLevel    { return sortLevel{4} }
func sortRoot() sortLevel    { return sortLevel{5} }

// SortMatch is one candidate backed by evidence for an active Project. The zero SortMatch is no match.
type SortMatch struct {
	id    ProjectID
	level sortLevel
	rank  SortRank
}

func RootProjectMatch(id ProjectID) SortMatch   { return SortMatch{id: id, level: sortRoot()} }
func TodoProjectMatch(id ProjectID) SortMatch   { return SortMatch{id: id, level: sortTodo()} }
func MasterProjectMatch(id ProjectID) SortMatch { return SortMatch{id: id, level: sortMaster()} }
func BoundProjectMatch(id ProjectID) SortMatch  { return SortMatch{id: id, level: sortBinding()} }
func RuleProjectMatch(id ProjectID, rank SortRank) SortMatch {
	return SortMatch{id: id, level: sortRule(), rank: rank}
}

// SortVisitor receives the winning evidence and its distinct, ordered Project IDs.
type SortVisitor interface {
	VisitSortMatch(Source, ProjectCandidates)
}

// SortMatches is the evidence for one subject. The zero SortMatches is empty.
type SortMatches struct{ sortMatches []SortMatch }

// NewSortMatches collects the evidence for one subject.
func NewSortMatches(matches []SortMatch) SortMatches {
	return SortMatches{sortMatches: slices.Clone(matches)}
}

// Accept tells v the highest-ranked evidence. A tie leaves the choice unresolved.
func (s SortMatches) Accept(v SortVisitor) {
	matches := s.sortMatches
	if len(matches) == 0 {
		return
	}
	best := slices.MaxFunc(matches, compareSortMatch)
	ids := make([]ProjectID, 0, len(matches))
	for _, match := range matches {
		if compareSortMatch(match, best) == 0 {
			ids = append(ids, match.id)
		}
	}
	slices.SortFunc(ids, func(a, b ProjectID) int { return cmp.Compare(a.project, b.project) })
	source := SourceRule()
	switch best.level {
	case sortRoot(), sortMaster():
		source = SourceParentInherit()
	case sortTodo():
		source = SourceTodoLink()
	case sortBinding():
		source = SourceExplicitBinding()
	}
	v.VisitSortMatch(source, ProjectCandidates{projectCandidates: slices.Compact(ids)})
}

func compareSortMatch(a, b SortMatch) int {
	return cmp.Or(cmp.Compare(a.level.sortLevel, b.level.sortLevel),
		cmp.Compare(a.rank.priority.signalPriority, b.rank.priority.signalPriority),
		cmp.Compare(a.rank.machine.machineSpecific, b.rank.machine.machineSpecific),
		cmp.Compare(a.rank.length.patternLength, b.rank.length.patternLength))
}

// KeywordMatch is the result of a whole-word title check. The zero KeywordMatch is a miss.
type KeywordMatch struct{ keywordMatch bool }

// Wire indicates whether the keyword matched. Adapters only.
func (m KeywordMatch) Wire() bool { return m.keywordMatch }

// ParseKeywordMatch checks for a whole word or phrase, using Unicode word boundaries.
func ParseKeywordMatch(title, keyword string) KeywordMatch {
	title, keyword = strings.Map(foldKeywordRune, title), strings.Map(foldKeywordRune, strings.TrimSpace(keyword))
	if keyword == "" {
		return KeywordMatch{}
	}
	for offset := 0; offset < len(title); {
		pos := strings.Index(title[offset:], keyword)
		if pos < 0 {
			return KeywordMatch{}
		}
		beg := offset + pos
		end := beg + len(keyword)
		before, beforeSize := utf8.DecodeLastRuneInString(title[:beg])
		after, afterSize := utf8.DecodeRuneInString(title[end:])
		if (beforeSize == 0 || !keywordRune(before)) && (afterSize == 0 || !keywordRune(after)) {
			return KeywordMatch{keywordMatch: true}
		}
		offset = beg + 1
		for offset < len(title) && !utf8.RuneStart(title[offset]) {
			offset++
		}
	}
	return KeywordMatch{}
}

func foldKeywordRune(r rune) rune {
	folded := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		folded = min(folded, next)
	}
	return folded
}

func keywordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_'
}
