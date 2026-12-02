package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type projectStore interface {
	ListProjects(context.Context) ([]assistantwire.ProjectRecord, error)
	GetProject(context.Context, assistantwire.ProjectID) (assistantwire.ProjectRecord, error)
	CreateProject(context.Context, assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error)
	UpdateProject(context.Context, assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error)
	GetProjectAssignment(context.Context, string, assistantwire.ProjectSubjectID) (assistantwire.ProjectAssignment, error)
	ListProjectAssignments(context.Context, assistantwire.ProjectID, string, string, assistantwire.ProjectSubjectID, int) ([]assistantwire.ProjectAssignment, error)
	AssignProject(context.Context, assistantwire.ProjectAssignment, string,
		func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
	) (assistantwire.ProjectAssignmentChange, error)
	ImportProjects(context.Context, string, []assistantwire.ProjectRecord, func([]assistantwire.ProjectRecord) []assistantwire.ProjectAssignment) error
}

func (s *Service) projectStore() projectStore {
	if st, ok := s.store().(interface{ Projects() db.ProjectStore }); ok {
		return st.Projects()
	}
	return &s.projects
}

// projectBook is the fallback when the assistant runs without Postgres.
type projectBook struct {
	mu          sync.Mutex
	projects    map[assistantwire.ProjectID]assistantwire.ProjectRecord
	assignments map[[2]string]assistantwire.ProjectAssignment
	events      []projectEvent
	imports     map[string]bool
}

type projectEvent struct {
	assignment assistantwire.ProjectAssignment
	from       assistantwire.ProjectID
	actor      string
}

func (b *projectBook) ListProjects(_ context.Context) ([]assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]assistantwire.ProjectRecord, 0, len(b.projects))
	for _, id := range slices.Sorted(maps.Keys(b.projects)) {
		out = append(out, cloneProject(b.projects[id]))
	}
	return out, nil
}

func (b *projectBook) GetProject(_ context.Context, id assistantwire.ProjectID) (assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.projects[id]
	if !ok {
		return p, db.ErrProjectNotFound
	}
	return cloneProject(p), nil
}

func (b *projectBook) CreateProject(_ context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.createLocked(p)
}

func (b *projectBook) createLocked(p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	if _, exists := b.projects[p.ID]; exists {
		return assistantwire.ProjectRecord{}, db.ErrProjectConflict
	}
	if len(b.projects) >= assistantwire.ProjectLimit {
		return assistantwire.ProjectRecord{}, db.ErrProjectLimit
	}
	if b.projects == nil {
		b.projects = make(map[assistantwire.ProjectID]assistantwire.ProjectRecord)
	}
	p.Revision, p.UpdatedAt = 1, p.CreatedAt
	b.projects[p.ID] = cloneProject(p)
	return cloneProject(p), nil
}

func (b *projectBook) UpdateProject(_ context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old, ok := b.projects[p.ID]
	if !ok {
		return assistantwire.ProjectRecord{}, db.ErrProjectNotFound
	}
	if p.Revision != old.Revision {
		return assistantwire.ProjectRecord{}, db.ErrProjectConflict
	}
	p.Revision++
	p.CreatedAt = old.CreatedAt
	if p.UpdatedAt.Before(old.UpdatedAt) {
		p.UpdatedAt = old.UpdatedAt
	}
	b.projects[p.ID] = cloneProject(p)
	return cloneProject(p), nil
}

func cloneProject(p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	p.Aliases = slices.Clone(p.Aliases)
	p.Signals.Folders = slices.Clone(p.Signals.Folders)
	p.Signals.Repos = slices.Clone(p.Signals.Repos)
	p.Signals.ExternalRefs = slices.Clone(p.Signals.ExternalRefs)
	p.Signals.Keywords = slices.Clone(p.Signals.Keywords)
	return p
}

func (b *projectBook) GetProjectAssignment(_ context.Context, kind string, id assistantwire.ProjectSubjectID) (assistantwire.ProjectAssignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.assignments[[2]string{kind, string(id)}]
	if !ok {
		return a, db.ErrProjectNotFound
	}
	return a, nil
}

func (b *projectBook) ListProjectAssignments(_ context.Context, projectID assistantwire.ProjectID, kind, afterKind string, afterID assistantwire.ProjectSubjectID, limit int) ([]assistantwire.ProjectAssignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := make([]assistantwire.ProjectAssignment, 0)
	for key, a := range b.assignments {
		if kind != "" && key[0] != kind || key[0] < afterKind || key[0] == afterKind && key[1] <= string(afterID) {
			continue
		}
		if projectID == "" {
			if a.State != "suggested" && a.State != "unassigned" {
				continue
			}
		} else if a.ProjectID != projectID || a.State != "assigned" {
			continue
		}
		rows = append(rows, a)
	}
	slices.SortFunc(rows, func(a, b assistantwire.ProjectAssignment) int {
		return cmp.Or(cmp.Compare(a.SubjectKind, b.SubjectKind), cmp.Compare(a.SubjectID, b.SubjectID))
	})
	return rows[:min(len(rows), limit)], nil
}

func (b *projectBook) AssignProject(_ context.Context, proposed assistantwire.ProjectAssignment, actor string,
	decide func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
) (assistantwire.ProjectAssignmentChange, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{proposed.SubjectKind, string(proposed.SubjectID)}
	current, found := b.assignments[key]
	var old *assistantwire.ProjectAssignment
	if found {
		if current.Locked && proposed.Source != "user" {
			return assistantwire.ProjectAssignmentChange{Assignment: current}, nil
		}
		old = &current
	}
	next, err := decide(old, proposed)
	if err != nil || !next.Changed {
		return next, err
	}
	if next.Assignment.ProjectID != "" {
		if _, exists := b.projects[next.Assignment.ProjectID]; !exists {
			return assistantwire.ProjectAssignmentChange{}, db.ErrProjectNotFound
		}
	}
	b.recordLocked(key, next.Assignment, current.ProjectID, actor)
	return next, nil
}

func (b *projectBook) recordLocked(key [2]string, a assistantwire.ProjectAssignment, from assistantwire.ProjectID, actor string) {
	if b.assignments == nil {
		b.assignments = make(map[[2]string]assistantwire.ProjectAssignment)
	}
	b.assignments[key] = a
	b.events = append(b.events, projectEvent{assignment: a, from: from, actor: actor})
}

func (b *projectBook) ImportProjects(_ context.Context, marker string, projects []assistantwire.ProjectRecord, filings func([]assistantwire.ProjectRecord) []assistantwire.ProjectAssignment) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.imports[marker] {
		return nil
	}
	inserted := make([]assistantwire.ProjectRecord, 0, len(projects))
	for _, p := range projects {
		if saved, err := b.createLocked(p); err == nil {
			inserted = append(inserted, saved)
		}
	}
	for _, a := range filings(inserted) {
		key := [2]string{a.SubjectKind, string(a.SubjectID)}
		if _, exists := b.assignments[key]; exists {
			continue
		}
		b.recordLocked(key, a, "", "import")
	}
	if b.imports == nil {
		b.imports = make(map[string]bool)
	}
	b.imports[marker] = true
	return nil
}
