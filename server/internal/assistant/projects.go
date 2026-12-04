package assistant

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) projectRoutes() {
	s.handle(assistantwire.RouteProjectList, s.projectOwner(s.listProjects))
	s.handle(assistantwire.RouteProjectGet, s.projectOwner(s.getProject))
	s.handle(assistantwire.RouteProjectMembers, s.projectOwner(s.listProjectAssignments))
	s.handle(assistantwire.RouteProjectUnsorted, s.projectOwner(s.listProjectAssignments))
	s.handle(assistantwire.RouteProjectAssignmentGet, s.projectOwner(s.getProjectAssignment))
	s.handle(assistantwire.RouteProjectCreate, s.projectOwner(s.writeProject))
	s.handle(assistantwire.RouteProjectUpdate, s.projectOwner(s.writeProject))
	s.handle(assistantwire.RouteProjectMessage, s.projectOwner(s.sendProjectMessage))
	s.handle(assistantwire.RouteProjectManagerOpen, s.projectOwner(s.openProjectManager))
	s.handle(assistantwire.RouteProjectArchive, s.projectOwner(s.archiveProject))
	s.handle(assistantwire.RouteProjectAssign, s.projectOwner(s.assignProject))
	s.handle(assistantwire.RouteProjectSortAll, s.projectSortAll)
	s.handle(assistantwire.RouteProjectSuggestionConfirm, s.projectOwner(s.projectSuggestionAction(true)))
	s.handle(assistantwire.RouteProjectSuggestionDismiss, s.projectOwner(s.projectSuggestionAction(false)))
	s.projectRuleRoutes()
}

func (s *Service) projectOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		if err := s.initializeProjectTree(r.Context()); err != nil {
			s.writeProjectStoreError(w, err)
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
	for i := range projects {
		projects[i] = s.projectManagerRecord(r.Context(), projects[i])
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
	apierr.WriteJSON(w, s.projectManagerRecord(r.Context(), p))
}

func (s *Service) writeProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		assistantwire.ProjectRecord
		MasterDirectionID *wireids.ConversationID `json:"master_direction_id"`
	}
	if err := decodeOptionalBody(w, r, &in, 256<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if r.Method == http.MethodPut && r.PathValue("id") == "unsorted" {
		s.updateUnsortedLeader(w, r, in.ManagerSettings)
		return
	}
	p := in.ProjectRecord
	if in.MasterDirectionID != nil {
		p.MasterDirectionID = *in.MasterDirectionID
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
		if in.MasterDirectionID != nil && *in.MasterDirectionID == "" {
			s.writeProjectStoreError(w, db.ErrProjectManagerBound)
			return
		}
	}
	p.CreatedAt = time.Now().UTC()
	p.UpdatedAt = p.CreatedAt
	p, err := projectadapt.NormalizeProject(p)
	if err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	p.ManagerSettings, err = normalizeLeaderSettings(in.ManagerSettings)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}

	store := s.projectStore()
	boundManager := p.MasterDirectionID
	if !create {
		previous, loadErr := store.GetProject(r.Context(), p.ID)
		if loadErr != nil {
			s.writeProjectStoreError(w, loadErr)
			return
		}
		boundManager = previous.MasterDirectionID
		p.EscalationTargets, p.ReportTo = previous.EscalationTargets, previous.ReportTo
		carryLegacyLeaderSettings(p.ManagerSettings, previous.ManagerSettings)
	} else {
		carryLegacyLeaderSettings(p.ManagerSettings, nil)
	}
	if in.EscalationTargets != nil {
		p.EscalationTargets, err = cleanTargetIDList(in.EscalationTargets, boundManager.String())
		if err != nil {
			writeProjectInputError(w, "project.invalid_escalation_targets")
			return
		}
	}
	if create {
		p, err = s.createProjectWithManager(r.Context(), p)
	} else {
		s.sessionTreeRT.lifecycle.Lock()
		p, err = store.UpdateProject(r.Context(), p)
		s.sessionTreeRT.lifecycle.Unlock()
	}
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if retiredProject(p) {
		s.retireProjectManager(context.WithoutCancel(r.Context()), p)
	} else if !create {
		s.nameProjectManager(r.Context(), p)
	}
	s.queueProjectSort(nil, true, true)
	s.broadcastSessionTreeChanged(r.Context())
	if create && p.Status == "active" {
		s.startNewProjectManager(p)
	}
	if create {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
	}
	apierr.WriteJSON(w, s.projectManagerRecord(r.Context(), p))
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
		s.sessionTreeRT.lifecycle.Lock()
		p, err = st.UpdateProject(r.Context(), p)
		s.sessionTreeRT.lifecycle.Unlock()
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
		s.queueProjectSort(nil, false, true)
	}
	s.retireProjectManager(context.WithoutCancel(r.Context()), p)
	s.broadcastSessionTreeChanged(r.Context())
	apierr.WriteJSON(w, s.projectManagerRecord(r.Context(), p))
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
	var rows []assistantwire.ProjectAssignment
	var err error
	if id == "" {
		rows, err = s.unsortedProjects(ctx, kind, cursor, limit+1)
	} else {
		rows, err = st.ListProjectAssignments(ctx, assistantwire.ProjectID(id), kind, cursor[0], assistantwire.ProjectSubjectID(cursor[1]), limit+1)
	}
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
	if id == "" {
		out.Manager, out.ManagerSettings, err = s.unsortedLeader(ctx)
		if err != nil {
			s.writeProjectStoreError(w, err)
			return
		}
	}
	markProjectSuggestionActions(out.Assignments)
	s.enrichProjectTodoAssignments(ctx, out.Assignments)
	apierr.WriteJSON(w, out)
}

// markProjectSuggestionActions flags model suggestions the owner can confirm
// or dismiss, including those nested under observed tree nodes.
func markProjectSuggestionActions(rows []assistantwire.ProjectAssignment) {
	for i := range rows {
		a := &rows[i]
		a.SuggestionActions = a.State == "suggested" && a.Source == "model" && !a.Locked
		markProjectSuggestionActions(a.Children)
	}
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
	if err != nil || json.Unmarshal(data, &key) != nil || string(data) != runtimeListID(key[0], key[1]) {
		return key, false
	}
	_, err = db.ResolveProjectSubject(key[0], key[1], nil)
	return key, err == nil
}

func (s *Service) projectSubject(kind, id string) (db.ProjectSubject, error) {
	return db.ResolveProjectSubject(kind, id, s.resolvePhysicalMachine)
}

func (s *Service) getProjectAssignment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subject, err := s.projectSubject(q.Get("subject_kind"), q.Get("subject_id"))
	if err != nil {
		writeProjectInputError(w, "project.invalid_subject")
		return
	}
	ctx := r.Context()
	store := s.projectStore()
	a, err := projectAssignmentOrEmpty(ctx, store, subject)
	if db.IsDerivedProjectSource(a.Source) {
		a = assistantwire.ProjectAssignment{}
	}
	if err == nil {
		a.EffectiveProject, err = s.effectiveProject(ctx, store, subject, a)
	}
	if err == nil && a.SubjectID == "" {
		if a.EffectiveProject == nil {
			err = db.ErrProjectNotFound
		} else {
			a = subject.Bind(a)
			a.State = "unassigned"
			a.NodeKey = a.EffectiveProject.NodeKey
		}
	}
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
	subject, err := s.projectSubject(in.SubjectKind, in.SubjectID)
	if err != nil {
		writeProjectInputError(w, "project.invalid_subject")
		return
	}
	if in.ProjectID == nil {
		writeProjectInputError(w, "project.project_id_required")
		return
	}
	proposed := assistantwire.ProjectAssignment{
		ProjectID: assistantwire.ProjectID(*in.ProjectID),
		Source:    "user", State: "assigned", Reason: in.Reason, Confidence: 1, UpdatedAt: time.Now().UTC(),
	}
	if proposed.ProjectID == "" {
		proposed.State = "held_out"
	}
	// Reject invalid input before opening a transaction. The decision inside the store sees the current row.
	filing := subject.Filing(proposed)
	if _, err := projectadapt.Apply(nil, filing.Assignment()); err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	actor := cmp.Or(r.Header.Get(assistantwire.DeviceIDHeader), "owner")
	saved, err := s.projectStore().AssignProject(r.Context(), filing, actor, projectadapt.Apply)
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if saved.Changed && saved.Assignment.SubjectKind == "session" {
		s.syncProjectFiling(r.Context(), saved.Assignment)
	}
	if saved.Changed && (saved.Assignment.SubjectKind == "session" || saved.Assignment.SubjectKind == "todo") {
		s.broadcastSessionTreeChanged(r.Context())
	}
	saved.Assignment.EffectiveProject, _ = s.effectiveProject(r.Context(), s.projectStore(), subject, saved.Assignment)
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
	case errors.Is(err, db.ErrProjectManagerBound):
		apierr.Write(w, http.StatusConflict, i18n.Err("project.manager_bound"))
	case errors.Is(err, db.ErrProjectConflict):
		apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
	case errors.Is(err, db.ErrProjectLimit):
		apierr.WriteCode(w, http.StatusConflict, "project.limit", i18n.Err("project.limit"))
	case errors.Is(err, db.ErrProjectLinkTarget):
		writeProjectInputError(w, "project.link_target_missing")
	case errors.Is(err, sessiontree.ErrMaxDepthExceeded), errors.Is(err, db.ErrProjectSubject):
		writeProjectInputError(w, "project.invalid_input")
	case errors.Is(err, db.ErrProjectLinkCycle):
		writeProjectInputError(w, "project.link_cycle")
	default:
		s.logf("assistant: project store: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	}
}
