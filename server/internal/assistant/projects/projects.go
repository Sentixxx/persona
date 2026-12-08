package projects

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *Component) registerProjectRoutes(k seam.Kernel) {
	owner := func(next http.HandlerFunc) http.HandlerFunc {
		return c.projectOwner(k, next)
	}
	k.Route(seam.NewRoute(assistantwire.RouteProjectList, owner(c.listProjects)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectGet, owner(c.getProject)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectMembers, owner(c.listProjectAssignments)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectUnsorted, owner(c.listProjectAssignments)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectAssignmentGet, owner(c.getProjectAssignment)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectCreate, owner(c.writeProject)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectUpdate, owner(c.writeProject)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectMessage, owner(c.sendProjectMessage)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectManagerOpen, owner(c.openProjectManager)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectArchive, owner(c.archiveProject)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectAssign, owner(c.assignProject)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectSortAll, c.projectSortAllHandler(k)))
	k.Route(seam.NewRoute(assistantwire.RouteProjectSuggestionConfirm, owner(c.projectSuggestionAction(true))))
	k.Route(seam.NewRoute(assistantwire.RouteProjectSuggestionDismiss, owner(c.projectSuggestionAction(false))))
	c.registerProjectRuleRoutes(k)
}

func (c *Component) projectOwner(k seam.Kernel, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		if err := c.initializeProjectTree(r.Context()); err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		next(w, r)
	}
}

func (c *Component) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := c.projectStore().ListProjects(r.Context())
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if projects == nil {
		projects = []assistantwire.ProjectRecord{}
	}
	for i := range projects {
		projects[i] = c.projectManagerRecord(r.Context(), projects[i])
	}
	apierr.WriteJSON(w, map[string]any{"projects": projects})
}

func (c *Component) getProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := projectadapt.ValidateProjectID(id); err != nil {
		writeProjectInputError(w, err.Error())
		return
	}
	p, err := c.projectStore().GetProject(r.Context(), assistantwire.ProjectID(id))
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, c.projectManagerRecord(r.Context(), p))
}

func (c *Component) writeProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		assistantwire.ProjectRecord
		MasterDirectionID *wireids.ConversationID `json:"master_direction_id"`
	}
	if err := decodeOptionalBody(w, r, &in, 256<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if r.Method == http.MethodPut && r.PathValue("id") == "unsorted" {
		c.host.UpdateUnsortedLeader(w, r, in.ManagerSettings)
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
			c.writeProjectStoreError(w, db.ErrProjectManagerBound)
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

	store := c.projectStore()
	boundManager := p.MasterDirectionID
	if !create {
		previous, loadErr := store.GetProject(r.Context(), p.ID)
		if loadErr != nil {
			c.writeProjectStoreError(w, loadErr)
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
		p, err = c.createProjectWithManager(r.Context(), p)
	} else {
		p, err = store.UpdateProject(r.Context(), p)
	}
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if retiredProject(p) {
		c.retireProjectManager(context.WithoutCancel(r.Context()), p)
	} else {
		c.syncProjectRoles(r.Context(), p)
		if !create {
			c.nameProjectManager(r.Context(), p)
		}
	}
	c.queueProjectSort(nil, true, true)
	c.broadcastTreeChanged(r.Context())
	if create && p.Status == "active" {
		c.startNewProjectManager(p)
	}
	if create {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
	}
	apierr.WriteJSON(w, c.projectManagerRecord(r.Context(), p))
}

func (c *Component) archiveProject(w http.ResponseWriter, r *http.Request) {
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
	st := c.projectStore()
	p, err := st.GetProject(r.Context(), assistantwire.ProjectID(id))
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if in.Revision != nil && *in.Revision != p.Revision {
		c.writeProjectStoreError(w, db.ErrProjectConflict)
		return
	}
	if p.Status != "archived" {
		p.Status, p.MergedInto = "archived", ""
		p.UpdatedAt = time.Now().UTC()
		p, err = st.UpdateProject(r.Context(), p)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		c.queueProjectSort(nil, false, true)
	}
	c.retireProjectManager(context.WithoutCancel(r.Context()), p)
	c.broadcastTreeChanged(r.Context())
	apierr.WriteJSON(w, c.projectManagerRecord(r.Context(), p))
}

func (c *Component) listProjectAssignments(w http.ResponseWriter, r *http.Request) {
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
	st := c.projectStore()
	if id != "" {
		if err := projectadapt.ValidateProjectID(id); err != nil {
			writeProjectInputError(w, err.Error())
			return
		}
		if _, err := st.GetProject(ctx, assistantwire.ProjectID(id)); err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
	}
	var rows []assistantwire.ProjectAssignment
	var err error
	if id == "" {
		rows, err = c.unsortedProjects(ctx, kind, cursor, limit+1)
	} else {
		rows, err = st.ListProjectAssignments(ctx, assistantwire.ProjectID(id), kind, cursor[0], assistantwire.ProjectSubjectID(cursor[1]), limit+1)
	}
	if err != nil {
		c.writeProjectStoreError(w, err)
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
		out.Manager, out.ManagerSettings, err = c.host.UnsortedLeader(ctx)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
	} else if len(out.Assignments) > 0 {
		c.enrichProjectMemberTitles(ctx, st, out.Assignments)
	}
	markProjectSuggestionActions(out.Assignments)
	apierr.WriteJSON(w, out)
}

func (c *Component) enrichProjectMemberTitles(ctx context.Context, st ProjectStore, rows []assistantwire.ProjectAssignment) {
	needSession := false
	for i := range rows {
		if rows[i].SubjectKind == "session" && (rows[i].Title == "" || rows[i].NodeKey == "") {
			needSession = true
			break
		}
	}

	var live map[string]proto.Session
	var nodesByKey map[string]proto.SessionTreeNode
	if needSession {
		live = make(map[string]proto.Session)
		for _, s := range c.projectLiveSessions(nil, false) {
			if s.SessionID == "" {
				continue
			}
			live[db.ProjectSessionKey(s.MachineID, s.SessionID)] = s
			if phys, _ := c.host.ResolvePhysicalMachine(s.MachineID); phys != "" {
				live[db.ProjectSessionKey(phys, s.SessionID)] = s
			}
		}
		if nodes, err := c.projectInventoryNodes(ctx, st); err == nil {
			nodesByKey = make(map[string]proto.SessionTreeNode, len(nodes))
			for _, n := range nodes {
				if n.SessionID == "" {
					continue
				}
				nodesByKey[db.ProjectSessionKey(n.MachineID, n.SessionID)] = n
				if n.ResumeHandle != "" {
					nodesByKey[db.ProjectSessionKey(sessiontree.RuntimeMachine(n), n.ResumeHandle)] = n
				}
			}
		}
	}

	for i := range rows {
		a := &rows[i]
		switch a.SubjectKind {
		case "session":
			sid := string(a.SubjectID)
			vis, hasVis := live[sid]
			node, hasNode := nodesByKey[sid]
			if !hasVis && hasNode && node.ResumeHandle != "" {
				vis, hasVis = live[db.ProjectSessionKey(sessiontree.RuntimeMachine(node), node.ResumeHandle)]
			}
			if a.Title == "" {
				a.Title = cmp.Or(
					strings.TrimSpace(vis.Title),
					strings.TrimSpace(node.Title),
					baseDirTitle(vis.Cwd),
					baseDirTitle(node.Workspace.Path),
				)
			}
			if a.NodeKey == "" && hasNode {
				a.NodeKey = string(node.EntityRef())
			}
		case "todo":
			if a.Title == "" {
				if todo, found, _ := c.host.TodoSummary(ctx, string(a.SubjectID), false); found {
					a.Title = strings.TrimSpace(todo.title)
				}
			}
		case "inbox_item":
			if a.Title == "" {
				if item, err := c.host.ProjectInboxItem(ctx, string(a.SubjectID)); err == nil && item != nil {
					a.Title = strings.TrimSpace(item.title)
				}
			}
		}
	}
}

func baseDirTitle(p string) string {
	clean := strings.TrimRight(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")), "/")
	if clean == "" {
		return ""
	}
	base := path.Base(clean)
	if base == "." || base == "/" {
		return ""
	}
	return base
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

func (c *Component) projectSubject(kind, id string) (db.ProjectSubject, error) {
	return db.ResolveProjectSubject(kind, id, c.host.ResolvePhysicalMachine)
}

func (c *Component) getProjectAssignment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subject, err := c.projectSubject(q.Get("subject_kind"), q.Get("subject_id"))
	if err != nil {
		writeProjectInputError(w, "project.invalid_subject")
		return
	}
	ctx := r.Context()
	store := c.projectStore()
	a, err := projectAssignmentOrEmpty(ctx, store, subject)
	if db.IsDerivedProjectSource(a.Source) {
		a = assistantwire.ProjectAssignment{}
	}
	if err == nil {
		a.EffectiveProject, err = c.effectiveProject(ctx, store, subject, a)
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
		c.writeProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, a)
}

func (c *Component) assignProject(w http.ResponseWriter, r *http.Request) {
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
	subject, err := c.projectSubject(in.SubjectKind, in.SubjectID)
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
	saved, err := c.projectStore().AssignProject(r.Context(), filing, actor, projectadapt.Apply)
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if saved.Changed && saved.Assignment.SubjectKind == "session" {
		c.syncProjectFiling(r.Context(), saved.Assignment)
	}
	if saved.Changed && (saved.Assignment.SubjectKind == "session" || saved.Assignment.SubjectKind == "todo") {
		c.broadcastTreeChanged(r.Context())
	}
	saved.Assignment.EffectiveProject, _ = c.effectiveProject(r.Context(), c.projectStore(), subject, saved.Assignment)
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

func (c *Component) writeProjectStoreError(w http.ResponseWriter, err error) {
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
		c.host.Logf("assistant: project store: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	}
}
