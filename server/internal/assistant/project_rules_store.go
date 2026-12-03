package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func cloneProjectRuleset(set assistantwire.ProjectRuleset) assistantwire.ProjectRuleset {
	set.Revision = max(1, set.Revision)
	set.Rules = slices.AppendSeq([]assistantwire.ProjectRule{}, slices.Values(set.Rules))
	for i := range set.Rules {
		r := &set.Rules[i]
		r.SubjectKinds = slices.Clone(r.SubjectKinds)
		r.Conditions.Folders = slices.Clone(r.Conditions.Folders)
		r.Conditions.Repos = slices.Clone(r.Conditions.Repos)
		r.Conditions.Keywords = slices.Clone(r.Conditions.Keywords)
		r.Conditions.Channels = slices.Clone(r.Conditions.Channels)
	}
	return set
}

func (b *projectBook) ProjectRules(context.Context) (assistantwire.ProjectRuleset, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cloneProjectRuleset(b.rules), nil
}

func (b *projectBook) ChangeProjectRules(_ context.Context, change func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error)) (assistantwire.ProjectRuleset, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := cloneProjectRuleset(b.rules)
	rules, err := change(old)
	if err != nil {
		return assistantwire.ProjectRuleset{}, err
	}
	saved, err := db.NextProjectRules(old.Revision, rules, func(id assistantwire.ProjectID) bool {
		_, found := b.projects[id]
		return found
	})
	if err != nil {
		return assistantwire.ProjectRuleset{}, err
	}
	b.rules = cloneProjectRuleset(saved)
	return saved, nil
}

func (b *projectBook) RecordProjectSessions(_ context.Context, attrs map[string]assistantwire.ProjectRuleAttributes) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessionAttrs == nil {
		b.sessionAttrs = make(map[string]assistantwire.ProjectRuleAttributes)
	}
	for id, attr := range attrs {
		attr.Repos = slices.Clone(attr.Repos)
		attr.Channels = slices.Clone(attr.Channels)
		b.sessionAttrs[id] = attr
	}
	return nil
}

func (b *projectBook) ProjectSessionAttributes(_ context.Context, ids []string) (assistantwire.ProjectRuleAttributes, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		if attrs, found := b.sessionAttrs[id]; found {
			attrs.Repos = slices.Clone(attrs.Repos)
			attrs.Channels = slices.Clone(attrs.Channels)
			return attrs, nil
		}
	}
	return assistantwire.ProjectRuleAttributes{}, nil
}

func (b *projectBook) ProjectSubjectIDs(_ context.Context, kind, after string, limit int) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	if kind == "session" {
		for id := range b.sessionAttrs {
			if id > after && !b.assignments[[2]string{kind, id}].Locked {
				ids = append(ids, id)
			}
		}
	}
	for k, a := range b.assignments {
		if k[0] == kind && k[1] > after && !a.Locked {
			ids = append(ids, k[1])
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids[:min(len(ids), limit)], nil
}
