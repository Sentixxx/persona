package project

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// RuleKey orders a rule and identifies it in decisions. The zero RuleKey is missing its identity.
type RuleKey struct {
	id       Tag
	priority RulePriority
}

// RulePriority is the order of a rule. The zero RulePriority is priority zero.
type RulePriority struct{ rulePriority int64 }

// ParseRulePriority records a signed integer priority.
func ParseRulePriority(raw int64) RulePriority { return RulePriority{rulePriority: raw} }

// NewRuleKey associates an identity with a priority. Lower numbers are checked first.
func NewRuleKey(id Tag, priority RulePriority) RuleKey {
	return RuleKey{id: id, priority: priority}
}

// RuleConditions is a conjunction of lists of alternatives. The zero RuleConditions is empty.
type RuleConditions struct {
	folders  Folders
	repos    Tags
	keywords Tags
	channels Tags
}

// NewRuleConditions requires at least one condition.
func NewRuleConditions(folders Folders, repos, keywords, channels Tags) (out outcome.Of[RuleConditions, Fail]) {
	if len(folders.folders)+len(repos.tags)+len(keywords.tags)+len(channels.tags) == 0 {
		return out.Err(invalidPart("project.rule_conditions_required", "conditions"))
	}
	return out.Ok(RuleConditions{folders: folders, repos: repos, keywords: keywords, channels: channels})
}

// Rule is one entry in a Project ruleset. The zero Rule is inapplicable.
type Rule struct {
	key        RuleKey
	target     ProjectID
	available  ruleAvailability
	kinds      ruleKinds
	conditions RuleConditions
}

type ruleAvailability struct {
	enabled RuleEnabled
	status  Status
}

type ruleKinds struct{ kinds []SubjectKind }

// NewRule validates a rule and supplies the current lifecycle of its target.
func NewRule(key RuleKey, target ProjectID, kinds []SubjectKind, conditions RuleConditions) (out outcome.Of[Rule, Fail]) {
	if key.id == (Tag{}) || target == (ProjectID{}) {
		return out.Err(invalidPart("project.invalid_rule", "rule"))
	}
	if len(kinds) == 0 || slices.Contains(kinds, SubjectKind{}) {
		return out.Err(invalidPart("project.rule_kinds_required", "subject.kinds"))
	}
	if len(conditions.folders.folders)+len(conditions.repos.tags)+len(conditions.keywords.tags)+len(conditions.channels.tags) == 0 {
		return out.Err(invalidPart("project.rule_conditions_required", "conditions"))
	}
	return out.Ok(Rule{key: key, target: target, kinds: ruleKinds{kinds: slices.Clone(kinds)}, conditions: conditions})
}

// RuleEnabled says whether a rule participates. The zero RuleEnabled is disabled.
type RuleEnabled struct{ ruleEnabled bool }

// ParseRuleEnabled records whether a rule participates.
func ParseRuleEnabled(enabled bool) RuleEnabled { return RuleEnabled{ruleEnabled: enabled} }

// WithAvailability supplies whether the rule is enabled and the current status of its target.
func (r Rule) WithAvailability(enabled RuleEnabled, status Status) Rule {
	return Rule{key: r.key, target: r.target, kinds: r.kinds, conditions: r.conditions, available: ruleAvailability{enabled: enabled, status: status}}
}

// Ruleset evaluates rules in unique priority order. The zero Ruleset is empty.
type Ruleset struct{ ruleset []Rule }

// NewRuleset validates priority and identity uniqueness and orders the rules.
func NewRuleset(rules []Rule) (out outcome.Of[Ruleset, Fail]) {
	ordered := slices.Clone(rules)
	slices.SortFunc(ordered, func(a, b Rule) int { return cmp.Compare(a.key.priority.rulePriority, b.key.priority.rulePriority) })
	ids := make(map[Tag]bool, len(ordered))
	for i, rule := range ordered {
		if rule.key.id == (Tag{}) || ids[rule.key.id] {
			return out.Err(invalidPart("project.invalid_rule", "rule"))
		}
		if i > 0 && ordered[i-1].key.priority == rule.key.priority {
			return out.Err(invalidPart("project.rule_priority_conflict", "priority"))
		}
		ids[rule.key.id] = true
	}
	return out.Ok(Ruleset{ruleset: ordered})
}

// RuleAttributes holds the subject's searchable facts. The zero RuleAttributes is missing its subject kind.
type RuleAttributes struct {
	kind     SubjectKind
	folders  Folders
	repos    Tags
	channels Tags
	text     ruleText
}

type ruleText struct{ title, summary Description }

// NewRuleAttributes records matching folders resolved by the path adapter, repositories and source channels.
func NewRuleAttributes(kind SubjectKind, folders Folders, repos, channels Tags) RuleAttributes {
	return RuleAttributes{kind: kind, folders: folders, repos: repos, channels: channels}
}

// WithText supplies the two independent fields searched for whole words.
func (a RuleAttributes) WithText(title, summary Description) RuleAttributes {
	return RuleAttributes{kind: a.kind, folders: a.folders, repos: a.repos, channels: a.channels, text: ruleText{title: title, summary: summary}}
}

// RuleOutcome explains a rule evaluation. The zero RuleOutcome is no evaluation.
type RuleOutcome struct{ ruleOutcome string }

// Wire returns the evaluation reason code. Adapters only.
func (r RuleOutcome) Wire() string { return r.ruleOutcome }

// ConditionResults is the set of condition groups involved in an evaluation. The zero ConditionResults is empty.
type ConditionResults struct{ conditionResults []ConditionName }

// ConditionResultVisitor receives each condition group in evaluation order.
type ConditionResultVisitor interface{ VisitCondition(ConditionName) }

// ConditionName identifies a condition group. The zero ConditionName is missing its group.
type ConditionName struct{ conditionName string }

// Wire returns the group name. Adapters only.
func (v ConditionName) Wire() string { return v.conditionName }

// Accept tells v which groups were involved.
func (r ConditionResults) Accept(v ConditionResultVisitor) {
	for _, c := range r.conditionResults {
		v.VisitCondition(c)
	}
}

// RuleVisitor receives evaluations up to and including the first match, or a retained lock.
type RuleVisitor interface {
	VisitLocked()
	VisitRule(Tag, RuleOutcome, ConditionResults)
	VisitMatch(Tag, ProjectID, ConditionResults)
}

// Evaluate returns the first applicable match to v. A locked subject keeps its existing choice.
func (s Ruleset) Evaluate(a RuleAttributes, lock Lock, v RuleVisitor) {
	if lock == LockOwner() {
		v.VisitLocked()
		return
	}
	for _, rule := range s.ruleset {
		reason, conditions := rule.match(a)
		if reason == "matched" {
			v.VisitMatch(rule.key.id, rule.target, conditions)
			return
		}
		v.VisitRule(rule.key.id, RuleOutcome{ruleOutcome: reason}, conditions)
	}
}

func (r Rule) match(a RuleAttributes) (string, ConditionResults) {
	switch {
	case !r.available.enabled.ruleEnabled:
		return "disabled", ConditionResults{}
	case r.available.status != StatusActive():
		return "inactive_target", ConditionResults{}
	case !slices.Contains(r.kinds.kinds, a.kind):
		return "subject_kind", ConditionResults{}
	}
	conditions := r.conditions
	var matched, missed []ConditionName
	add := func(name string, count int, matches bool) {
		if count == 0 {
			return
		}
		if matches {
			matched = append(matched, ConditionName{conditionName: name})
		} else {
			missed = append(missed, ConditionName{conditionName: name})
		}
	}
	add("folders", len(conditions.folders.folders), slices.ContainsFunc(conditions.folders.folders, func(f Folder) bool { return slices.Contains(a.folders.folders, f) }))
	add("repos", len(conditions.repos.tags), tagOverlap(conditions.repos, a.repos))
	add("channels", len(conditions.channels.tags), slices.ContainsFunc(conditions.channels.tags, func(rule Tag) bool {
		return slices.ContainsFunc(a.channels.tags, func(value Tag) bool { return channelCovers(rule, value) })
	}))
	add("keywords", len(conditions.keywords.tags), slices.ContainsFunc(conditions.keywords.tags, func(term Tag) bool {
		return ParseKeywordMatch(a.text.title.description, term.tag).keywordMatch || ParseKeywordMatch(a.text.summary.description, term.tag).keywordMatch
	}))
	if len(missed) != 0 {
		return "conditions_not_met", ConditionResults{conditionResults: missed}
	}
	return "matched", ConditionResults{conditionResults: matched}
}

func tagOverlap(a, b Tags) bool {
	return slices.ContainsFunc(a.tags, func(tag Tag) bool { return slices.Contains(b.tags, tag) })
}

// RuleWarningVisitor receives inactive targets and enabled rules shadowed by an earlier enabled rule.
type RuleWarningVisitor interface {
	VisitInactive(Tag)
	VisitShadowed(Tag, Tag)
}

// Warnings reports inactive targets and provable shadowing.
func (s Ruleset) Warnings(v RuleWarningVisitor) {
	for i, later := range s.ruleset {
		if later.available.status != StatusActive() {
			v.VisitInactive(later.key.id)
		}
		if !later.available.enabled.ruleEnabled {
			continue
		}
		for _, earlier := range s.ruleset[:i] {
			if earlier.available.enabled.ruleEnabled && earlier.available.status == StatusActive() && earlier.covers(later) {
				v.VisitShadowed(later.key.id, earlier.key.id)
				break
			}
		}
	}
}

func (r Rule) covers(later Rule) bool {
	for _, kind := range later.kinds.kinds {
		if !slices.Contains(r.kinds.kinds, kind) {
			return false
		}
	}
	return foldersCover(r.conditions.folders, later.conditions.folders) &&
		tagsCover(r.conditions.repos, later.conditions.repos, "repos") &&
		tagsCover(r.conditions.channels, later.conditions.channels, "channels") &&
		tagsCover(r.conditions.keywords, later.conditions.keywords, "keywords")
}

func foldersCover(earlier, later Folders) bool {
	if len(earlier.folders) == 0 {
		return true
	}
	for _, value := range later.folders {
		if !slices.ContainsFunc(earlier.folders, func(candidate Folder) bool { return folderCovers(candidate, value) }) {
			return false
		}
	}
	return len(later.folders) != 0
}

func tagsCover(earlier, later Tags, condition string) bool {
	if len(earlier.tags) == 0 {
		return true
	}
	for _, value := range later.tags {
		if !slices.ContainsFunc(earlier.tags, func(candidate Tag) bool {
			switch condition {
			case "keywords":
				return ParseKeywordMatch(value.tag, candidate.tag).keywordMatch
			case "channels":
				return channelCovers(candidate, value)
			default:
				return candidate == value
			}
		}) {
			return false
		}
	}
	return len(later.tags) != 0
}

func channelCovers(earlier, later Tag) bool {
	if earlier == later {
		return true
	}
	if !strings.HasPrefix(earlier.tag, "github:") {
		return false
	}
	repo, number, pull := strings.Cut(later.tag, "#")
	return pull && number != "" && repo == earlier.tag
}

func folderCovers(earlier, later Folder) bool {
	if earlier.machine.machine != "*" && earlier.machine != later.machine {
		return false
	}
	a, b := earlier.pattern.folderPattern, later.pattern.folderPattern
	if a == b {
		return true
	}
	// Absolute patterns on an unspecified machine may normalize to different homes.
	if earlier.machine.machine == "*" &&
		(!strings.HasPrefix(a, "~/") || !strings.HasPrefix(b, "~/")) {
		return false
	}
	// A literal parent, or its immediate-child glob, covers every pattern anchored below it.
	if base, ok := strings.CutSuffix(a, "/*"); ok {
		a = base
	}
	if strings.ContainsAny(a, "*?[]\\") {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return strings.HasPrefix(b, a+"/")
}

// EffectivePath identifies where an effective Project was filed. The zero EffectivePath is missing its source.
type EffectivePath struct{ effectivePath string }

// Wire returns the source of the effective project. Adapters only.
func (p EffectivePath) Wire() string { return p.effectivePath }

// AncestorFilings are session filings ordered nearest first. The zero AncestorFilings is empty.
type AncestorFilings struct{ ancestorFilings []Filing }

// NewAncestorFilings records filings nearest first.
func NewAncestorFilings(filings []Filing) AncestorFilings {
	return AncestorFilings{ancestorFilings: slices.Clone(filings)}
}

// EffectiveProject is the chosen filing and the path to it. The zero EffectiveProject is no decision.
type EffectiveProject struct {
	id   ProjectID
	path EffectivePath
}

// EffectiveProjectVisitor receives the filing and the path that supplied it.
type EffectiveProjectVisitor interface {
	VisitEffective(ProjectID, EffectivePath)
}

// Accept tells v about the chosen filing or the subject's hold-out.
func (p EffectiveProject) Accept(v EffectiveProjectVisitor) {
	if p.path != (EffectivePath{}) {
		v.VisitEffective(p.id, p.path)
	}
}

// NewEffectiveProject honors the subject's hold-out before looking at its ancestors or linked to-do.
func NewEffectiveProject(own Filing, ancestors AncestorFilings, todo Filing) EffectiveProject {
	if own.state == StateHeldOut() {
		return EffectiveProject{path: EffectivePath{effectivePath: "held_out"}}
	}
	if p := effectiveFiling(own, "own"); p.id != (ProjectID{}) {
		return p
	}
	for _, ancestor := range ancestors.ancestorFilings {
		if ancestor.state == StateHeldOut() {
			break
		}
		if p := effectiveFiling(ancestor, "ancestor"); p.id != (ProjectID{}) {
			return p
		}
	}
	return effectiveFiling(todo, "todo")
}

func effectiveFiling(filing Filing, path string) (p EffectiveProject) {
	if filing.state == StateAssigned() {
		filing.project.Match(func(id ProjectID) { p = EffectiveProject{id: id, path: EffectivePath{effectivePath: path}} }, func() {})
	}
	return p
}
