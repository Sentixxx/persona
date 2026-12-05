package projects

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *Component) registerProjectRuleRoutes(k seam.Kernel) {
	owner := func(next http.HandlerFunc) http.HandlerFunc {
		return c.projectOwner(k, next)
	}
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesList, owner(c.listProjectRules)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesCreate, owner(c.writeProjectRule)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesUpdate, owner(c.writeProjectRule)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesDelete, owner(c.deleteProjectRule)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesOrder, owner(c.orderProjectRules)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesTest, owner(c.testProjectRule)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectRulesConflicts, owner(c.projectRuleConflicts)))
}

func (c *Component) listProjectRules(w http.ResponseWriter, r *http.Request) {
	set, err := c.projectStore().ProjectRules(r.Context())
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, set)
}

func (c *Component) writeProjectRule(w http.ResponseWriter, r *http.Request) {
	var input assistantwire.ProjectRuleInput
	if err := decodeOptionalBody(w, r, &input, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	create := r.Method == http.MethodPost
	id := assistantwire.ProjectRuleID(r.PathValue("id"))
	if create {
		id = assistantwire.ProjectRuleID("rule-" + randomHex(16))
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	input.ProjectRuleSpec.Enabled = create
	if input.Enabled != nil {
		input.ProjectRuleSpec.Enabled = *input.Enabled
	}
	for i, ref := range input.Conditions.ChannelRefs {
		path, err := externalbindingadapt.Path(ref)
		if err != nil {
			writeProjectInputError(w, "project.invalid_rule")
			return
		}
		input.Conditions.ChannelRefs[i] = path[0]
	}
	projects, err := c.projectStore().ListProjects(r.Context())
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	input.ProjectRuleSpec, err = db.ResolveProjectRuleTarget(projects, input.ProjectRuleSpec)
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	rule, err := projectadapt.NormalizeProjectRule(assistantwire.ProjectRule{
		ID: id, ProjectRuleSpec: input.ProjectRuleSpec, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	c.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		index := slices.IndexFunc(set.Rules, func(existing assistantwire.ProjectRule) bool { return existing.ID == id })
		if create {
			if index >= 0 {
				return nil, db.ErrProjectConflict
			}
			if input.Priority == nil {
				rule.Priority = 1
				if n := len(set.Rules); n != 0 {
					last := set.Rules[n-1].Priority
					if last == math.MaxInt64 {
						return nil, db.ErrProjectConflict
					}
					rule.Priority = last + 1
				}
			}
			set.Rules = append(set.Rules, rule)
			index = len(set.Rules) - 1
		} else {
			if index < 0 {
				return nil, db.ErrProjectNotFound
			}
			old := set.Rules[index]
			rule.Priority, rule.CreatedAt = old.Priority, old.CreatedAt
			if input.Enabled == nil {
				rule.Enabled = old.Enabled
			}
			if now.Before(old.UpdatedAt) {
				rule.UpdatedAt = old.UpdatedAt
			}
		}
		if input.Priority != nil {
			rule.Priority = *input.Priority
		}
		if !create {
			old := set.Rules[index]
			if rule.Priority == old.Priority && db.SameProjectRuleSpec(rule.ProjectRuleSpec, old.ProjectRuleSpec) {
				return set.Rules, nil
			}
		}
		set.Rules[index] = rule
		if err := projectadapt.ValidateProjectRules(set.Rules); err != nil {
			if err.Error() == "project.rule_priority_conflict" {
				return nil, db.ErrProjectConflict
			}
			return nil, projectRuleSpecError{err}
		}
		return set.Rules, nil
	}, create)
}

func (c *Component) deleteProjectRule(w http.ResponseWriter, r *http.Request) {
	id := assistantwire.ProjectRuleID(r.PathValue("id"))
	c.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		index := slices.IndexFunc(set.Rules, func(rule assistantwire.ProjectRule) bool { return rule.ID == id })
		if index < 0 {
			return nil, db.ErrProjectNotFound
		}
		return slices.Delete(set.Rules, index, index+1), nil
	}, false)
}

type projectRuleSpecError struct{ error }

var errProjectRuleOrder = errors.New("project.invalid_rule_order")

func (c *Component) orderProjectRules(w http.ResponseWriter, r *http.Request) {
	var order assistantwire.ProjectRuleOrder
	if err := decodeOptionalBody(w, r, &order, 1<<20); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if order.Revision < 1 || order.IDs == nil {
		writeProjectInputError(w, errProjectRuleOrder.Error())
		return
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	c.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		if order.Revision != set.Revision {
			return nil, db.ErrProjectConflict
		}
		if len(order.IDs) != len(set.Rules) {
			return nil, errProjectRuleOrder
		}
		byID := make(map[assistantwire.ProjectRuleID]assistantwire.ProjectRule, len(set.Rules))
		for _, rule := range set.Rules {
			byID[rule.ID] = rule
		}
		for i, id := range order.IDs {
			rule, found := byID[id]
			if !found {
				return nil, errProjectRuleOrder
			}
			priority := int64(i + 1)
			if rule.Priority != priority {
				rule.Priority = priority
				if now.After(rule.UpdatedAt) {
					rule.UpdatedAt = now
				}
			}
			set.Rules[i] = rule
			delete(byID, id)
		}
		return set.Rules, nil
	}, false)
}

func (c *Component) editProjectRules(w http.ResponseWriter, r *http.Request,
	edit func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error), create bool,
) {
	var previousRevision int64
	saved, err := c.projectStore().ChangeProjectRules(r.Context(), func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		previousRevision = set.Revision
		return edit(set)
	})
	var specErr projectRuleSpecError
	if errors.Is(err, errProjectRuleOrder) || errors.As(err, &specErr) {
		writeProjectInputError(w, err.Error())
		return
	}
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if saved.Revision != previousRevision {
		c.syncRunsOnConnections(r.Context())
		c.queueProjectSort(nil, false, true)
	}
	if create {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
	}
	apierr.WriteJSON(w, saved)
}

func (c *Component) testProjectRule(w http.ResponseWriter, r *http.Request) {
	var input assistantwire.ProjectRuleTestInput
	if err := decodeOptionalBody(w, r, &input, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	ctx := r.Context()
	store := c.projectStore()
	var subject db.ProjectSubject
	var attrs assistantwire.ProjectRuleAttributes
	var own assistantwire.ProjectAssignment
	hasAttributes := true
	if input.Attributes != nil {
		if input.SubjectID != "" || input.SubjectKind != "" || projectadapt.ValidateSubjectKind(input.Attributes.Kind) != nil {
			writeProjectInputError(w, "project.invalid_subject")
			return
		}
		attrs = *input.Attributes
	} else {
		var err error
		subject, err = c.projectSubject(input.SubjectKind, string(input.SubjectID))
		if err != nil {
			writeProjectInputError(w, "project.invalid_subject")
			return
		}
		record, err := c.projectAttributes(ctx, store, subject)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		own, err = projectAssignmentOrEmpty(ctx, store, subject)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		hasAttributes = record != nil && record.canEvaluate(own)
		if hasAttributes {
			attrs = record.evaluableAttributes()
		} else if own.SubjectID == "" {
			c.writeProjectStoreError(w, db.ErrProjectNotFound)
			return
		}
	}
	result := assistantwire.ProjectRuleTestResult{Evaluated: []assistantwire.ProjectRuleEvaluation{}}
	if hasAttributes {
		pass, err := c.projectRulePass(ctx, store)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		result, err = pass.evaluate(ctx, attrs, own.Locked)
		if err != nil {
			if input.Attributes != nil {
				writeProjectInputError(w, err.Error())
			} else {
				c.writeProjectStoreError(w, err)
			}
			return
		}
	}
	result.Locked = own.Locked
	if hasAttributes && !own.Locked {
		own = projectadapt.ProposeRuleFiling(result)
	}
	if input.Attributes == nil {
		effective, err := c.effectiveProject(ctx, store, subject, own)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		result.EffectiveProject = effective
	} else {
		if own.State == "assigned" {
			result.EffectiveProject = &assistantwire.ProjectEffective{ProjectID: own.ProjectID, NodeKey: own.NodeKey, Path: "own"}
		}
	}
	for i := range result.Evaluated {
		evaluation := &result.Evaluated[i]
		evaluation.Message = i18n.T(i18n.FromRequest(r).Or(i18n.From(ctx)), ruleMessageKey(evaluation.Reason), nil)
	}
	apierr.WriteJSON(w, result)
}

func (c *Component) projectRuleConflicts(w http.ResponseWriter, r *http.Request) {
	pass, err := c.projectRulePass(r.Context(), c.projectStore())
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	for _, rule := range pass.set.Rules {
		for _, folder := range rule.Conditions.Folders {
			machine := string(folder.MachineID)
			if _, found := pass.homes[machine]; machine != "*" && !found {
				home, real := c.resolveMachineHomes(r.Context(), machine, "", "")
				pass.homes[machine] = [2]string{home, real}
			}
		}
	}
	warnings, err := projectadapt.ProjectRuleWarnings(normalizeProjectWarningFolders(pass.set.Rules, pass.homes), pass.projects)
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	for i := range warnings {
		warnings[i].Message = i18n.T(i18n.FromRequest(r).Or(i18n.From(r.Context())), ruleMessageKey(warnings[i].Reason), nil)
	}
	apierr.WriteJSON(w, map[string]any{"warnings": warnings})
}

func normalizeProjectWarningFolders(rules []assistantwire.ProjectRule, homes map[string][2]string) []assistantwire.ProjectRule {
	rules = slices.Clone(rules)
	for i := range rules {
		var normalized []assistantwire.ProjectFolder
		for _, folder := range rules[i].Conditions.Folders {
			add := func(folder assistantwire.ProjectFolder, home [2]string) {
				folder.Pattern = proto.NormalizeDirPattern(folder.Pattern, home[0], home[1])
				normalized = append(normalized, folder)
			}
			add(folder, homes[string(folder.MachineID)])
			if folder.MachineID == "*" {
				for machine, home := range homes {
					concrete := folder
					concrete.MachineID = wireids.MachineID(machine)
					add(concrete, home)
				}
			}
		}
		rules[i].Conditions.Folders = normalized
	}
	return rules
}

func ruleMessageKey(reason string) string {
	switch reason {
	case "matched":
		return "project.rule_matched"
	case "disabled":
		return "project.rule_disabled"
	case "inactive_target":
		return "project.rule_inactive_target"
	case "subject_kind":
		return "project.rule_subject_kind"
	case "shadowed":
		return "project.rule_shadowed"
	default:
		return "project.rule_conditions_not_met"
	}
}
