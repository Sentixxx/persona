package assistant

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func (s *Service) projectRuleRoutes() {
	s.handle(assistantwire.RouteProjectRulesList, projectOwner(s.listProjectRules))
	s.handle(assistantwire.RouteProjectRulesCreate, projectOwner(s.writeProjectRule))
	s.handle(assistantwire.RouteProjectRulesUpdate, projectOwner(s.writeProjectRule))
	s.handle(assistantwire.RouteProjectRulesDelete, projectOwner(s.deleteProjectRule))
	s.handle(assistantwire.RouteProjectRulesOrder, projectOwner(s.orderProjectRules))
	s.handle(assistantwire.RouteProjectRulesTest, projectOwner(s.testProjectRule))
	s.handle(assistantwire.RouteProjectRulesConflicts, projectOwner(s.projectRuleConflicts))
}

func (s *Service) listProjectRules(w http.ResponseWriter, r *http.Request) {
	set, err := s.projectStore().ProjectRules(r.Context())
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, set)
}

func (s *Service) writeProjectRule(w http.ResponseWriter, r *http.Request) {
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
	rule, err := projectadapt.NormalizeProjectRule(assistantwire.ProjectRule{
		ID: id, ProjectRuleSpec: input.ProjectRuleSpec, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	s.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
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

func (s *Service) deleteProjectRule(w http.ResponseWriter, r *http.Request) {
	id := assistantwire.ProjectRuleID(r.PathValue("id"))
	s.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		index := slices.IndexFunc(set.Rules, func(rule assistantwire.ProjectRule) bool { return rule.ID == id })
		if index < 0 {
			return nil, db.ErrProjectNotFound
		}
		return slices.Delete(set.Rules, index, index+1), nil
	}, false)
}

type projectRuleSpecError struct{ error }

var errProjectRuleOrder = errors.New("project.invalid_rule_order")

func (s *Service) orderProjectRules(w http.ResponseWriter, r *http.Request) {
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
	s.editProjectRules(w, r, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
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

func (s *Service) editProjectRules(w http.ResponseWriter, r *http.Request,
	edit func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error), create bool,
) {
	saved, err := s.projectStore().ChangeProjectRules(r.Context(), edit)
	var specErr projectRuleSpecError
	if errors.Is(err, errProjectRuleOrder) || errors.As(err, &specErr) {
		writeProjectInputError(w, err.Error())
		return
	}
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	s.queueProjectSort(nil, false, true)
	if create {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
	}
	apierr.WriteJSON(w, saved)
}

func (s *Service) testProjectRule(w http.ResponseWriter, r *http.Request) {
	var input assistantwire.ProjectRuleTestInput
	if err := decodeOptionalBody(w, r, &input, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	ctx := r.Context()
	store := s.projectStore()
	var subject db.ProjectSubject
	var attrs assistantwire.ProjectRuleAttributes
	var own assistantwire.ProjectAssignment
	if input.Attributes != nil {
		if input.SubjectID != "" || input.SubjectKind != "" || projectadapt.ValidateSubjectKind(input.Attributes.Kind) != nil {
			writeProjectInputError(w, "project.invalid_subject")
			return
		}
		attrs = *input.Attributes
	} else {
		var err error
		subject, err = s.projectSubject(input.SubjectKind, string(input.SubjectID))
		if err != nil {
			writeProjectInputError(w, "project.invalid_subject")
			return
		}
		var exists bool
		attrs, exists, err = s.projectAttributes(ctx, store, subject)
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
		own, err = projectAssignmentOrEmpty(ctx, store, subject)
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
		if !exists && own.SubjectID == "" {
			s.writeProjectStoreError(w, db.ErrProjectNotFound)
			return
		}
	}
	pass, err := s.projectRulePass(ctx, store)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	result, err := pass.evaluate(ctx, attrs, own.Locked)
	if err != nil {
		if input.Attributes != nil {
			writeProjectInputError(w, err.Error())
		} else {
			s.writeProjectStoreError(w, err)
		}
		return
	}
	result.Locked = own.Locked
	if !own.Locked {
		own = projectadapt.ProposeRuleFiling(result)
	}
	if input.Attributes == nil {
		result.EffectiveProject, err = s.effectiveProject(ctx, store, subject, own)
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
	} else {
		result.EffectiveProject = projectadapt.EffectiveProject(own, nil, assistantwire.ProjectAssignment{})
	}
	for i := range result.Evaluated {
		evaluation := &result.Evaluated[i]
		evaluation.Message = i18n.T(i18n.FromRequest(r).Or(i18n.From(ctx)), ruleMessageKey(evaluation.Reason), nil)
	}
	apierr.WriteJSON(w, result)
}

func (s *Service) projectRuleConflicts(w http.ResponseWriter, r *http.Request) {
	pass, err := s.projectRulePass(r.Context(), s.projectStore())
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	warnings, err := projectadapt.ProjectRuleWarnings(pass.set.Rules, pass.projects)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	for i := range warnings {
		warnings[i].Message = i18n.T(i18n.FromRequest(r).Or(i18n.From(r.Context())), ruleMessageKey(warnings[i].Reason), nil)
	}
	apierr.WriteJSON(w, map[string]any{"warnings": warnings})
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
