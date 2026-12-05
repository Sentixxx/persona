package projects

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type projectModelAttempts struct {
	revision string
	versions []string
}

func (b *ProjectBook) ReserveProjectModelCall(ctx context.Context, revision string, inputs []db.ProjectModelInput, budget int, now time.Time) ([]int, error) {
	nodes, err := graphTreeNodesMap(ctx, b.nodeGraph())
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.modelCalls = slices.DeleteFunc(b.modelCalls, func(at time.Time) bool {
		return !at.After(now.Add(-time.Hour))
	})
	if len(b.modelCalls) >= budget {
		return nil, nil
	}
	if b.modelAttempts == nil {
		b.modelAttempts = make(map[[2]string]projectModelAttempts)
	}
	var claimed []int
	for i, in := range inputs {
		subject, err := resolveGraphFilingSubject(nodes, in.Subject)
		if err != nil {
			return nil, err
		}
		kind, id := subject.Canonical()
		key := [2]string{kind, string(id)}
		entry := b.modelAttempts[key]
		if entry.revision != revision {
			entry = projectModelAttempts{revision: revision}
		}
		if len(entry.versions) >= 2 || slices.Contains(entry.versions, in.Version) {
			continue
		}
		entry.versions = append(entry.versions, in.Version)
		b.modelAttempts[key] = entry
		claimed = append(claimed, i)
	}
	if len(claimed) != 0 {
		b.modelCalls = append(b.modelCalls, now)
	}
	return claimed, nil
}

func (b *ProjectBook) ProjectOwnerCorrections(_ context.Context) ([]assistantwire.ProjectAssignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.ProjectAssignment
	for i := len(b.events) - 1; i >= 0 && len(out) < 8; i-- {
		if a := b.events[i].assignment; a.Source == "user" {
			out = append(out, a)
		}
	}
	return out, nil
}
