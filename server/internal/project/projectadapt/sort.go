package projectadapt

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func NormalizeProjectRule(rule assistantwire.ProjectRule) (assistantwire.ProjectRule, error) {
	if len(rule.ID) > 128 || strings.Trim(string(rule.ID), "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" || len(rule.Note) > 4096 {
		return rule, errors.New("project.invalid_rule")
	}
	for i, folder := range rule.Conditions.Folders {
		pattern, ok := proto.CleanDirPattern(folder.Pattern)
		if !ok || !proto.ValidDirPattern(pattern) {
			return rule, errors.New("project.invalid_folder_pattern")
		}
		rule.Conditions.Folders[i].Pattern = pattern
	}
	rule.Conditions.Repos = cleanValues(rule.Conditions.Repos, strings.TrimSpace)
	rule.Conditions.Keywords = cleanValues(rule.Conditions.Keywords, strings.TrimSpace)
	rule.Conditions.Channels = cleanValues(rule.Conditions.Channels, strings.TrimSpace)
	rule.SubjectKinds = cleanValues(rule.SubjectKinds, strings.TrimSpace)
	var in decoder
	read(&in, project.ParseDescription(rule.Note))
	decodeRule(&in, rule, "")
	return rule, in.err
}

func cleanValues(values []string, normalize func(string) string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = normalize(value)
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func repositoryValue(raw string) string {
	if canonical := repositorywire.CanonicalGitOrigin(raw); canonical != "" {
		return canonical
	}
	raw = strings.TrimSpace(raw)
	if strings.Trim(raw, "/") == "" {
		return raw
	}
	return strings.TrimRight(raw, "/")
}

func channelValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "github:") || strings.HasPrefix(raw, "mail:") {
		return strings.ToLower(raw)
	}
	const github = "https://github.com/"
	if rest, ok := strings.CutPrefix(strings.ToLower(raw), github); ok {
		return "github:" + strings.TrimRight(strings.Replace(rest, "/pull/", "#", 1), "/")
	}
	return raw
}

func decodeRule(in *decoder, rule assistantwire.ProjectRule, status string) project.Rule {
	conditions := rule.Conditions
	terms := read(in, project.NewRuleConditions(in.folders(conditions.Folders),
		in.tags(cleanValues(conditions.Repos, repositoryValue)), in.tags(conditions.Keywords),
		in.tags(ruleChannels(conditions.Channels, conditions.ChannelRefs))))
	key := project.NewRuleKey(read(in, project.ParseTag(string(rule.ID))), project.ParseRulePriority(rule.Priority))
	kinds := make([]project.SubjectKind, 0, len(rule.SubjectKinds))
	for _, kind := range rule.SubjectKinds {
		kinds = append(kinds, read(in, project.ParseSubjectKind(kind)))
	}
	r := read(in, project.NewRule(key, read(in, project.ParseProjectID(string(rule.ProjectID))), kinds, terms))
	lifecycle := project.StatusArchived()
	if status != "" {
		lifecycle = read(in, project.ParseStatus(status))
	}
	return r.WithAvailability(project.ParseRuleEnabled(rule.Enabled), lifecycle)
}

func ruleChannels(channels []string, refs []assistantwire.ExternalRef) []string {
	values := cleanValues(channels, channelValue)
	for _, ref := range refs {
		// The distinct prefix keeps scoped references out of shorthand matching.
		raw, _ := json.Marshal(ref)
		values = append(values, "ref:"+string(raw))
	}
	return values
}

// CompileProjectRules prepares the ordered rules once for all subjects in a pass.
func CompileProjectRules(rules []assistantwire.ProjectRule, projects []assistantwire.ProjectRecord) (project.Ruleset, error) {
	statuses := make(map[assistantwire.ProjectID]string, len(projects))
	byNode := make(map[string]assistantwire.ProjectRecord, len(projects))
	for _, p := range projects {
		statuses[p.ID] = p.Status
		if p.NodeKey != "" {
			byNode[p.NodeKey] = p
		}
	}
	var in decoder
	entries := make([]project.Rule, 0, len(rules))
	for _, rule := range rules {
		status := statuses[rule.ProjectID]
		if rule.NodeKey != "" {
			p := byNode[rule.NodeKey]
			status = p.Status
			if p.ID != "" {
				rule.ProjectID = p.ID
			}
		}
		entries = append(entries, decodeRule(&in, rule, status))
	}
	set := read(&in, project.NewRuleset(entries))
	return set, in.err
}

func ValidateProjectRules(rules []assistantwire.ProjectRule) error {
	_, err := CompileProjectRules(rules, nil)
	return err
}

// EvaluateProjectRules uses the same ordered evaluation for a filing and for its preview.
func EvaluateProjectRules(rules []assistantwire.ProjectRule, projects []assistantwire.ProjectRecord,
	attrs assistantwire.ProjectRuleAttributes, home, real string, locked bool,
) (assistantwire.ProjectRuleTestResult, error) {
	set, err := CompileProjectRules(rules, projects)
	if err != nil {
		return assistantwire.ProjectRuleTestResult{}, err
	}
	return EvaluateCompiledProjectRules(set, rules, attrs, home, real, locked)
}

// EvaluateCompiledProjectRules evaluates a subject against the rule pass's compiled ruleset.
func EvaluateCompiledProjectRules(set project.Ruleset, rules []assistantwire.ProjectRule, attrs assistantwire.ProjectRuleAttributes,
	home, real string, locked bool,
) (assistantwire.ProjectRuleTestResult, error) {
	var matching []assistantwire.ProjectFolder
	if attrs.Folder != "" {
		for _, rule := range rules {
			for _, folder := range rule.Conditions.Folders {
				if (folder.MachineID == "*" || string(folder.MachineID) == attrs.Machine) &&
					proto.DirPatternMatchedOn(attrs.Folder, home, real, []string{folder.Pattern}) != "" {
					matching = append(matching, folder)
				}
			}
		}
	}
	nonempty := func(values []string, normalize func(string) string) []string {
		return slices.DeleteFunc(cleanValues(values, normalize), func(s string) bool { return s == "" })
	}
	var in decoder
	kind := read(&in, project.ParseSubjectKind(attrs.Kind))
	a := project.NewRuleAttributes(kind, in.folders(matching), in.tags(nonempty(attrs.Repos, repositoryValue)),
		in.tags(ruleChannels(nonempty(attrs.Channels, channelValue), attrs.ChannelRefs))).
		WithText(read(&in, project.ParseDescription(attrs.Title)), read(&in, project.ParseDescription(attrs.Summary)))
	if in.err != nil {
		return assistantwire.ProjectRuleTestResult{}, in.err
	}
	lock := project.LockOpen()
	if locked {
		lock = project.LockOwner()
	}
	w := ruleWriter{result: assistantwire.ProjectRuleTestResult{Evaluated: []assistantwire.ProjectRuleEvaluation{}}}
	set.Evaluate(a, lock, &w)
	if w.matched != "" {
		for i := range rules {
			if rules[i].ID == w.matched {
				w.result.MatchedRule = &rules[i]
				break
			}
		}
	}
	return w.result, nil
}

type ruleWriter struct {
	result  assistantwire.ProjectRuleTestResult
	matched assistantwire.ProjectRuleID
}

func (*ruleWriter) VisitLocked() {}

func (w *ruleWriter) VisitRule(id project.Tag, reason project.RuleOutcome, conditions project.ConditionResults) {
	w.result.Evaluated = append(w.result.Evaluated, assistantwire.ProjectRuleEvaluation{
		RuleID: assistantwire.ProjectRuleID(id.Wire()), Reason: reason.Wire(), Conditions: conditionStrings(conditions),
	})
}

func (w *ruleWriter) VisitMatch(id project.Tag, _ project.ProjectID, conditions project.ConditionResults) {
	w.matched = assistantwire.ProjectRuleID(id.Wire())
	w.result.Evaluated = append(w.result.Evaluated, assistantwire.ProjectRuleEvaluation{
		RuleID: w.matched, Matched: true, Reason: "matched", Conditions: conditionStrings(conditions),
	})
}

func conditionStrings(conditions project.ConditionResults) []string {
	var w conditionWriter
	conditions.Accept(&w)
	return w.names
}

type conditionWriter struct{ names []string }

func (w *conditionWriter) VisitCondition(name project.ConditionName) {
	w.names = append(w.names, name.Wire())
}

func ProjectRuleWarnings(rules []assistantwire.ProjectRule, projects []assistantwire.ProjectRecord) ([]assistantwire.ProjectRuleWarning, error) {
	set, err := CompileProjectRules(rules, projects)
	if err != nil {
		return nil, err
	}
	w := warningWriter{warnings: []assistantwire.ProjectRuleWarning{}}
	set.Warnings(&w)
	return w.warnings, nil
}

type warningWriter struct {
	warnings []assistantwire.ProjectRuleWarning
}

func (w *warningWriter) VisitInactive(id project.Tag) {
	w.warnings = append(w.warnings, assistantwire.ProjectRuleWarning{RuleID: assistantwire.ProjectRuleID(id.Wire()), Reason: "inactive_target"})
}

func (w *warningWriter) VisitShadowed(id, earlier project.Tag) {
	w.warnings = append(w.warnings, assistantwire.ProjectRuleWarning{RuleID: assistantwire.ProjectRuleID(id.Wire()), Reason: "shadowed", ShadowedBy: assistantwire.ProjectRuleID(earlier.Wire())})
}

func ProposeRuleFiling(result assistantwire.ProjectRuleTestResult) assistantwire.ProjectAssignment {
	proposed := assistantwire.ProjectAssignment{State: "unassigned", Source: "rule"}
	if rule := result.MatchedRule; rule != nil {
		proposed.State, proposed.ProjectID, proposed.Confidence = "assigned", rule.ProjectID, 1
		proposed.NodeKey = rule.NodeKey
		proposed.Reason = "rule " + string(rule.ID) + ": " + strings.Join(result.Evaluated[len(result.Evaluated)-1].Conditions, ", ")
	}
	return proposed
}

// ApplySort skips an empty result for a subject that has never been filed.
func ApplySort(current *assistantwire.ProjectAssignment, proposed assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
	if current != nil && current.Source == "explicit_binding" {
		return assistantwire.ProjectAssignmentChange{Assignment: *current}, nil
	}
	if current == nil && proposed.ProjectID == "" {
		return assistantwire.ProjectAssignmentChange{}, nil
	}
	return Apply(current, proposed)
}

func EffectiveProject(own assistantwire.ProjectAssignment, ancestors []assistantwire.ProjectAssignment, todo assistantwire.ProjectAssignment) *assistantwire.ProjectEffective {
	filing := func(a assistantwire.ProjectAssignment) project.Filing {
		var in decoder
		if a.State != "assigned" && a.State != "held_out" {
			var empty project.Filing
			return empty
		}
		state := read(&in, project.ParseState(a.State))
		return read(&in, project.NewFiling(state, in.optionalID(a.ProjectID)))
	}
	var w effectiveWriter
	parents := make([]project.Filing, 0, len(ancestors))
	for _, a := range ancestors {
		parents = append(parents, filing(a))
	}
	project.NewEffectiveProject(filing(own), project.NewAncestorFilings(parents), filing(todo)).Accept(&w)
	return w.effective
}

type effectiveWriter struct {
	effective *assistantwire.ProjectEffective
}

func (w *effectiveWriter) VisitEffective(id project.ProjectID, path project.EffectivePath) {
	w.effective = &assistantwire.ProjectEffective{ProjectID: assistantwire.ProjectID(id.Wire()), Path: path.Wire()}
}
