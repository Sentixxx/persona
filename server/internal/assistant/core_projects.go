package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type coreProjectStore interface {
	CoreProjectList(context.Context) ([]proto.CoreProject, error)
	CoreProjectGet(context.Context, string) (*proto.CoreProject, error)
	CoreProjectUpsert(context.Context, string, proto.CoreProjectSaveRequest) (proto.CoreProject, error)
	CoreProjectDelete(context.Context, string) error
}

// coreProjectBook is the in-memory fallback store used when running without Postgres.
type coreProjectBook struct {
	mu       sync.Mutex
	projects map[string]proto.CoreProject
}

func (b *coreProjectBook) ensureLocked() {
	if b.projects == nil {
		b.projects = make(map[string]proto.CoreProject)
	}
}

func (b *coreProjectBook) CoreProjectList(_ context.Context) ([]proto.CoreProject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]proto.CoreProject, 0, len(b.projects))
	for _, p := range b.projects {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b proto.CoreProject) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (b *coreProjectBook) CoreProjectGet(_ context.Context, id string) (*proto.CoreProject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.projects[strings.TrimSpace(strings.ToLower(id))]
	if !ok {
		return nil, nil
	}
	cp := p
	cp.Directories = slices.Clone(p.Directories)
	return &cp, nil
}

func (b *coreProjectBook) CoreProjectUpsert(_ context.Context, id string, req proto.CoreProjectSaveRequest) (proto.CoreProject, error) {
	norm, err := db.NormalizeCoreProject(id, req)
	if err != nil {
		return proto.CoreProject{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureLocked()
	now := time.Now().UTC()
	if cur, exists := b.projects[norm.ID]; exists {
		if req.ExpectedRevision != nil && *req.ExpectedRevision != cur.Revision {
			return proto.CoreProject{}, fmt.Errorf("%w: expected %d, actual %d", db.ErrProjectRevision, *req.ExpectedRevision, cur.Revision)
		}
		norm.Revision = cur.Revision + 1
		norm.CreatedAt = cur.CreatedAt
		norm.UpdatedAt = now
	} else {
		if req.ExpectedRevision != nil && *req.ExpectedRevision != 0 {
			return proto.CoreProject{}, fmt.Errorf("%w: project %q does not exist", db.ErrProjectRevision, norm.ID)
		}
		norm.Revision = 1
		norm.CreatedAt = now
		norm.UpdatedAt = now
	}
	b.projects[norm.ID] = norm
	cp := norm
	cp.Directories = slices.Clone(norm.Directories)
	return cp, nil
}

func (b *coreProjectBook) CoreProjectDelete(_ context.Context, id string) error {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return fmt.Errorf("%w: id is required", db.ErrProjectInvalid)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.projects[id]; !ok {
		return fmt.Errorf("%w: %s", db.ErrProjectNotFound, id)
	}
	delete(b.projects, id)
	return nil
}

func (s *Service) coreProjectStore() coreProjectStore {
	if st, ok := s.store().(coreProjectStore); ok && st != nil {
		return st
	}
	return &s.coreProjects
}

func coreProjectHTTPStatus(err error) int {
	switch {
	case errors.Is(err, db.ErrProjectNotFound):
		return http.StatusNotFound
	case errors.Is(err, db.ErrProjectRevision):
		return http.StatusConflict
	case errors.Is(err, db.ErrProjectInvalid):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func (s *Service) coreProjectRoutes() {
	s.handle("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.coreProjectStore().CoreProjectList(r.Context())
		if err != nil {
			apierr.Write(w, coreProjectHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, proto.CoreProjectCatalogView{Projects: list})
	})

	s.handle("GET /api/v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.coreProjectStore().CoreProjectGet(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, coreProjectHTTPStatus(err), err)
			return
		}
		if p == nil {
			apierr.Write(w, http.StatusNotFound, db.ErrProjectNotFound)
			return
		}
		apierr.WriteJSON(w, map[string]any{"project": p})
	})

	s.handle("PUT /api/v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req proto.CoreProjectSaveRequest
		if err := decodeBody(w, r, &req, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		saved, err := s.coreProjectStore().CoreProjectUpsert(r.Context(), r.PathValue("id"), req)
		if err != nil {
			apierr.Write(w, coreProjectHTTPStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "project": saved})
	})

	s.handle("DELETE /api/v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(strings.ToLower(r.PathValue("id")))
		if err := s.coreProjectStore().CoreProjectDelete(r.Context(), id); err != nil {
			apierr.Write(w, coreProjectHTTPStatus(err), err)
			return
		}
		// Keep in-memory session tree fallback consistent with Postgres deletion cleanup.
		if _, hasPG := s.store().(coreProjectStore); !hasPG {
			s.sessionTree.unlinkProject(id)
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}
