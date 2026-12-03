package assistant

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func (b *projectBook) ProjectRules(context.Context) (assistantwire.ProjectRuleset, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return db.CloneProjectRuleset(b.rules), nil
}

func (b *projectBook) ChangeProjectRules(_ context.Context, change func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error)) (assistantwire.ProjectRuleset, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := db.CloneProjectRuleset(b.rules)
	rules, err := change(db.CloneProjectRuleset(old))
	if err != nil {
		return assistantwire.ProjectRuleset{}, err
	}
	saved, err := db.NextProjectRules(old, rules, slices.Collect(maps.Values(b.projects)))
	if err != nil {
		return assistantwire.ProjectRuleset{}, err
	}
	b.rules = db.CloneProjectRuleset(saved)
	return saved, nil
}

func (b *projectBook) ProjectCheckoutRemote(_ context.Context, machine, checkout string) (*string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if remote, found := b.checkoutRemotes[[2]string{machine, checkout}]; found {
		return &remote, nil
	}
	return nil, nil
}

func (b *projectBook) RecordProjectCheckoutRemote(_ context.Context, machine, checkout, remote string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.checkoutRemotes == nil {
		b.checkoutRemotes = make(map[[2]string]string)
	}
	b.checkoutRemotes[[2]string{machine, checkout}] = remote
	return nil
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
		attr.ChannelRefs = slices.Clone(attr.ChannelRefs)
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
			attrs.ChannelRefs = slices.Clone(attrs.ChannelRefs)
			return attrs, nil
		}
	}
	return assistantwire.ProjectRuleAttributes{}, nil
}

func (b *projectBook) ProjectSubjectIDs(_ context.Context, kind, after string, limit int) ([]string, error) {
	return b.projectSubjectIDs(kind, after, limit, false)
}

func (b *projectBook) ProjectUnsortedSubjectIDs(_ context.Context, kind, after string, limit int) ([]string, error) {
	return b.projectSubjectIDs(kind, after, limit, true)
}

func (b *projectBook) projectSubjectIDs(kind, after string, limit int, includeLocked bool) ([]string, error) {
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
		if k[0] == kind && k[1] > after && (includeLocked || !a.Locked) {
			ids = append(ids, k[1])
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids[:min(len(ids), limit)], nil
}
