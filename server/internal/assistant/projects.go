package assistant

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func (s *Service) projectRoutes() {
	s.handle(assistantwire.RouteProjectList, projectRead(s.listProjects))
	s.handle(assistantwire.RouteProjectGet, projectRead(s.getProject))
	s.handle(assistantwire.RouteProjectMembers, projectOwner(s.listProjectAssignments))
	s.handle(assistantwire.RouteProjectUnsorted, projectOwner(s.listProjectAssignments))
	s.handle(assistantwire.RouteProjectAssignmentGet, projectOwner(s.getProjectAssignment))
	s.handle(assistantwire.RouteProjectCreate, projectOwner(s.writeProject))
	s.handle(assistantwire.RouteProjectUpdate, projectOwner(s.writeProject))
	s.handle(assistantwire.RouteProjectArchive, projectOwner(s.archiveProject))
	s.handle(assistantwire.RouteProjectAssign, projectOwner(s.assignProject))
}

// A relayed extension read already passed the hub's agents.read check.
func projectRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		next(w, r)
	}
}

func projectOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		next(w, r)
	}
}

func (s *Service) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.projectStore().ListProjects(r.Context())
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if projects == nil {
		projects = []assistantwire.ProjectRecord{}
	}
	apierr.WriteJSON(w, map[string]any{"projects": projects})
}

func (s *Service) getProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := projectadapt.ValidateProjectID(id); err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	p, err := s.projectStore().GetProject(r.Context(), assistantwire.ProjectID(id))
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, p)
}

func (s *Service) writeProject(w http.ResponseWriter, r *http.Request) {
	var p assistantwire.ProjectRecord
	if err := decodeOptionalBody(w, r, &p, 256<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	create := r.Method == http.MethodPost
	if create {
		p.Status = cmp.Or(p.Status, "active")
		p.Revision = 1
	} else {
		id := r.PathValue("id")
		if p.ID != "" && p.ID != assistantwire.ProjectID(id) {
			writeProjectInputError(w, "project.invalid_id")
			return
		}
		p.ID = assistantwire.ProjectID(id)
	}
	p.CreatedAt = time.Now().UTC()
	p.UpdatedAt = p.CreatedAt
	p, err := projectadapt.NormalizeProject(p)
	if err != nil {
		writeProjectInputError(w, err.Error())
		return
	}

	store := s.projectStore()
	if create {
		p, err = store.CreateProject(r.Context(), p)
	} else {
		p, err = store.UpdateProject(r.Context(), p)
	}
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if create {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
	}
	apierr.WriteJSON(w, p)
}

func (s *Service) archiveProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision *int64 `json:"revision"`
	}
	if err := decodeOptionalBody(w, r, &in, 4<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	id := r.PathValue("id")
	if err := projectadapt.ValidateProjectID(id); err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	st := s.projectStore()
	p, err := st.GetProject(r.Context(), assistantwire.ProjectID(id))
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if in.Revision != nil && *in.Revision != p.Revision {
		s.writeProjectStoreError(w, db.ErrProjectConflict)
		return
	}
	if p.Status != "archived" {
		p.Status, p.MergedInto = "archived", ""
		p.UpdatedAt = time.Now().UTC()
		p, err = st.UpdateProject(r.Context(), p)
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
	}
	apierr.WriteJSON(w, p)
}

func (s *Service) listProjectAssignments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind != "" && projectadapt.ValidateSubjectKind(kind) != nil {
		writeProjectInputError(w, "project.invalid_subject_kind")
		return
	}
	cursor, ok := parseProjectCursor(q.Get("cursor"))
	if !ok || cursor[0] != "" && kind != "" && cursor[0] != kind {
		writeProjectInputError(w, "project.invalid_cursor")
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			writeProjectInputError(w, "project.invalid_limit")
			return
		}
	}
	id := r.PathValue("id")
	st := s.projectStore()
	if id != "" {
		if err := projectadapt.ValidateProjectID(id); err != nil {
			writeProjectInputError(w, err.Error())
			return
		}
		if _, err := st.GetProject(ctx, assistantwire.ProjectID(id)); err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
	}
	rows, err := st.ListProjectAssignments(ctx, assistantwire.ProjectID(id), kind, cursor[0], assistantwire.ProjectSubjectID(cursor[1]), limit+1)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	out := assistantwire.ProjectAssignmentPage{Assignments: rows}
	if out.Assignments == nil {
		out.Assignments = []assistantwire.ProjectAssignment{}
	}
	if len(rows) > limit {
		out.Assignments = rows[:limit]
		last := rows[limit-1]
		out.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(runtimeListID(last.SubjectKind, string(last.SubjectID))))
	}
	apierr.WriteJSON(w, out)
}

func parseProjectCursor(raw string) ([2]string, bool) {
	if raw == "" {
		return [2]string{}, true
	}
	if len(raw) > 12<<10 {
		return [2]string{}, false
	}
	var key [2]string
	data, err := base64.RawURLEncoding.DecodeString(raw)
	ok := err == nil && json.Unmarshal(data, &key) == nil && validProjectSubject(key[0], key[1]) &&
		string(data) == runtimeListID(key[0], key[1])
	return key, ok
}

func validProjectSubject(kind, id string) bool {
	if projectadapt.ValidateSubject(kind, id) != nil {
		return false
	}
	if kind != "session" {
		return true
	}
	_, ok := parseProjectSession(id)
	return ok
}

func parseProjectSession(id string) ([2]string, bool) {
	var ref [2]string
	ok := json.Unmarshal([]byte(id), &ref) == nil && strings.TrimSpace(ref[0]) != "" && strings.TrimSpace(ref[1]) != "" &&
		id == runtimeListID(ref[0], ref[1])
	return ref, ok
}

func (s *Service) canonicalProjectSubject(kind, id string) (assistantwire.ProjectSubjectID, bool) {
	if projectadapt.ValidateSubject(kind, id) != nil {
		return "", false
	}
	if kind == "session" {
		ref, ok := parseProjectSession(id)
		if !ok {
			return "", false
		}
		if machine := s.canonical(ref[0]); machine != ref[0] {
			id = runtimeListID(machine, ref[1])
			return assistantwire.ProjectSubjectID(id), projectadapt.ValidateSubject(kind, id) == nil
		}
	}
	return assistantwire.ProjectSubjectID(id), true
}

func (s *Service) getProjectAssignment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := q.Get("subject_kind")
	id, ok := s.canonicalProjectSubject(kind, q.Get("subject_id"))
	if !ok {
		writeProjectInputError(w, "project.invalid_subject")
		return
	}
	a, err := s.projectStore().GetProjectAssignment(r.Context(), kind, id)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, a)
}

func (s *Service) assignProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SubjectKind string  `json:"subject_kind"`
		SubjectID   string  `json:"subject_id"`
		ProjectID   *string `json:"project_id"`
		Reason      string  `json:"reason"`
	}
	if err := decodeOptionalBody(w, r, &in, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	id, ok := s.canonicalProjectSubject(in.SubjectKind, in.SubjectID)
	if !ok {
		writeProjectInputError(w, "project.invalid_subject")
		return
	}
	if in.ProjectID == nil {
		writeProjectInputError(w, "project.project_id_required")
		return
	}
	proposed := assistantwire.ProjectAssignment{
		SubjectKind: in.SubjectKind, SubjectID: id, ProjectID: assistantwire.ProjectID(*in.ProjectID),
		Source: "user", State: "assigned", Reason: in.Reason, Confidence: 1, UpdatedAt: time.Now().UTC(),
	}
	if proposed.ProjectID == "" {
		proposed.State = "held_out"
	}
	// Reject invalid input before opening a transaction. The decision inside the store sees the current row.
	if _, err := projectadapt.Apply(nil, proposed); err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	actor := cmp.Or(r.Header.Get(assistantwire.DeviceIDHeader), "owner")
	saved, err := s.projectStore().AssignProject(r.Context(), proposed, actor, projectadapt.Apply)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, saved.Assignment)
}

func writeProjectBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.Write(w, http.StatusRequestEntityTooLarge, i18n.Err("http-status.too_large"))
		return
	}
	writeProjectInputError(w, "project.invalid_json")
}

func writeProjectInputError(w http.ResponseWriter, code string) {
	apierr.WriteCode(w, http.StatusBadRequest, code, i18n.Err("project.invalid_input"))
}

func (s *Service) writeProjectStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrProjectNotFound):
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
	case errors.Is(err, db.ErrProjectConflict):
		apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
	case errors.Is(err, db.ErrProjectLimit):
		apierr.WriteCode(w, http.StatusConflict, "project.limit", i18n.Err("project.limit"))
	case errors.Is(err, db.ErrProjectLinkTarget):
		writeProjectInputError(w, "project.link_target_missing")
	case errors.Is(err, db.ErrProjectLinkCycle):
		writeProjectInputError(w, "project.link_cycle")
	default:
		s.logf("assistant: project store: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	}
}
