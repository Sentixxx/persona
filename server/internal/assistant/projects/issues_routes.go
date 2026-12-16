package projects

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/roleswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *Component) registerIssueRoutes(k seam.Kernel) {
	owner := func(pattern string, fn http.HandlerFunc) { k.Route(seam.NewRoute(pattern, c.projectOwner(k, fn))) }
	owner(assistantwire.RouteProjectWorkspaces, c.listIssueWorkspaces)
	owner(assistantwire.RouteProjectWorkspace, c.getIssueWorkspace)
	owner(assistantwire.RouteProjectIssueCreate, c.createIssue)
	owner(assistantwire.RouteProjectIssueUpdate, c.updateIssue)
	owner(assistantwire.RouteProjectIssueDelete, c.deleteIssue)
	owner(assistantwire.RouteProjectIssueAssign, c.assignIssue)
	owner(assistantwire.RouteProjectIssueComment, c.commentIssue)
	owner(assistantwire.RouteProjectSessionMove, c.moveIssueSession)
	owner(assistantwire.RouteProjectSessionPromote, c.promoteIssueSession)
}

func parseIncludeDormantParam(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	default:
		return false, errIssueInput
	}
}

func (c *Component) listIssueWorkspaces(w http.ResponseWriter, r *http.Request) {
	includeDormant, err := parseIncludeDormantParam(r.URL.Query().Get("include_dormant"))
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	ws, err := c.readIssueWorkspace(r.Context(), true)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	ws = filterIssueWorkspaceDormant(ws, includeDormant)
	needs := []projectIssue{}
	for _, issues := range ws.Issues {
		for _, issue := range issues {
			if issue.NeedsYou {
				needs = append(needs, issue)
			}
		}
	}
	slices.SortFunc(needs, compareIssues)
	apierr.WriteJSON(w, struct {
		issueWorkspace
		NeedsYou []projectIssue `json:"needs_you"`
	}{ws, needs})
}

func (c *Component) getIssueWorkspace(w http.ResponseWriter, r *http.Request) {
	includeDormant, err := parseIncludeDormantParam(r.URL.Query().Get("include_dormant"))
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	ws = filterIssueWorkspaceDormant(ws, includeDormant)
	folder, ok := ws.folder(id)
	if !ok {
		c.writeIssueError(w, db.ErrProjectNotFound)
		return
	}
	roles := []issueRole{}
	if client := c.host.Roles(); client != nil && !folder.IsGeneral {
		scoped, loaded := ws.Roles[id]
		if !loaded {
			scoped, err = client.ListRolesByScope(ctx, projectRoleScope, roleswire.ScopeID(id))
			if err != nil {
				c.writeIssueError(w, err)
				return
			}
		}
		for _, record := range scoped {
			if assignableIssueRole(record) {
				roles = append(roles, issueRole{record.ID, record.Spec.Name, record.Spec.Description})
			}
		}
	}
	apierr.WriteJSON(w, struct {
		issueWorkspace
		Project  projectFolder      `json:"project"`
		Issues   []projectIssue     `json:"issues"`
		Sessions []issueSession     `json:"sessions"`
		Routines []routedRoutineRow `json:"routines"`
		Roles    []issueRole        `json:"roles"`
	}{ws, folder, append([]projectIssue{}, ws.Issues[id]...), append([]issueSession{}, ws.Sessions[id]...),
		append([]routedRoutineRow{}, ws.Routines[id]...), roles})
}

func (c *Component) createIssue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		issueAssignment
		TodoID   string   `json:"todo_id"`
		Title    string   `json:"title"`
		Notes    string   `json:"notes"`
		DoneWhen []string `json:"done_when"`
	}
	if err := decodeOptionalBody(w, r, &in, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	title := strings.TrimSpace(in.Title)
	if (title == "" && in.TodoID == "") || !in.valid() {
		c.writeIssueError(w, errIssueInput)
		return
	}
	ctx, pid := r.Context(), r.PathValue("id")
	c.issues.write.Lock()
	defer c.issues.write.Unlock()
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	folder, ok := ws.folder(pid)
	if !ok || !folder.Enabled {
		c.writeIssueError(w, db.ErrProjectNotFound)
		return
	}
	records, err := c.readIssueRecords(ctx)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	if in.TodoID != "" {
		if folder.IsGeneral || in.Kind != "" && in.Kind != noAssignee {
			c.writeIssueError(w, errIssueInput)
			return
		}
		if err := c.filePersonalIssue(ctx, in.TodoID, pid, records); err != nil {
			c.writeIssueError(w, err)
			return
		}
		c.writeIssue(w, ctx, in.TodoID, "dispatch", "filed")
		return
	}
	row := issueTodoRow(pid, title, strings.TrimSpace(in.Notes))
	rec := projectIssueRecord{TodoID: row.ID, ProjectID: pid, AssigneeKind: noAssignee, Origin: "manual",
		DoneWhen: cleanIssueCriteria(in.DoneWhen), UpdatedAt: row.UpdatedAt}
	if err := c.insertIssue(ctx, row, rec, records); err != nil {
		c.writeIssueError(w, err)
		return
	}
	dispatch := "created"
	if in.Kind != "" && in.Kind != noAssignee {
		t := IssueTodo{id: row.ID, title: row.Title, notes: row.Notes}
		dispatch, err = c.issueDispatch(ctx, folder, t, rec, records, in.issueAssignment)
		if err != nil {
			c.host.Logf("project issue %s: dispatch: %v", row.ID, err)
			dispatch = "dispatch_failed"
		}
	} else {
		c.KickIntake() // an Issue nobody was assigned: its project's manager hears of it on the patrol's next turn
	}
	c.writeIssue(w, ctx, row.ID, "dispatch", dispatch)
}

func (c *Component) filePersonalIssue(ctx context.Context, id, projectID string, records map[string]projectIssueRecord) error {
	todos, err := c.host.IssueTodos(ctx)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(todos, func(t IssueTodo) bool { return t.id == id })
	if idx < 0 {
		return errIssueNotFound
	}
	todo := todos[idx]
	original, existed := records[id]
	if todo.itemType != db.ItemTypePersonal || existed && !todo.personalExplicit {
		if string(todo.effectiveProject) == projectID && original.ProjectID == projectID {
			return nil // This filing already committed.
		}
		return errIssueConflict
	}
	if err := c.checkIssueMove(ctx, todo, projectID); err != nil {
		return err
	}
	rec := original
	rec.TodoID, rec.ProjectID, rec.UpdatedAt = id, projectID, time.Now().UTC()
	rec.Origin = cmp.Or(rec.Origin, "manual")
	records[id] = rec
	if err := c.saveIssueRecords(ctx, records); err != nil {
		return err
	}
	kind := db.ItemTypeTask
	if err := c.host.EditIssueTodo(ctx, id, db.TodoEdit{Project: &projectID, ItemType: &kind}); err != nil {
		if existed {
			records[id] = original
		} else {
			delete(records, id)
		}
		return errors.Join(err, c.saveIssueRecords(ctx, records))
	}
	return nil
}

func issueTodoRow(projectID, title, notes string) db.TodoRow {
	now := time.Now().UTC()
	return db.TodoRow{ID: "todo_" + randomHex(8), Title: title, Notes: notes, Project: issueAttachmentID(projectID),
		CreatedAt: now, UpdatedAt: now, DirectionStored: true, ItemType: db.ItemTypeTask}
}

func cleanIssueCriteria(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func (c *Component) insertIssue(ctx context.Context, row db.TodoRow, rec projectIssueRecord, records map[string]projectIssueRecord) error {
	// Write the overlay first. Until the to-do exists, the overlay cannot appear in any read.
	records[row.ID] = rec
	if err := c.saveIssueRecords(ctx, records); err != nil {
		return err
	}
	if err := c.host.CreateIssueTodo(ctx, row); err != nil {
		delete(records, row.ID)
		return errors.Join(err, c.saveIssueRecords(ctx, records))
	}
	return nil
}

type issueEdit struct {
	Title     *string   `json:"title"`
	Notes     *string   `json:"notes"`
	Done      *bool     `json:"done"`
	ProjectID *string   `json:"project_id"`
	DoneWhen  *[]string `json:"done_when"`
}

func (c *Component) updateIssue(w http.ResponseWriter, r *http.Request) {
	var in issueEdit
	if err := decodeOptionalBody(w, r, &in, 64<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if in.Title != nil {
		*in.Title = strings.TrimSpace(*in.Title)
		if *in.Title == "" {
			c.writeIssueError(w, errIssueInput)
			return
		}
	}
	c.changeIssue(w, r, func(ctx context.Context, t IssueTodo, rec projectIssueRecord, _ projectFolder, records map[string]projectIssueRecord) (string, string, error) {
		edit := db.TodoEdit{Title: in.Title, Notes: in.Notes, Done: in.Done}
		original, existed := records[t.id]
		if in.ProjectID != nil && *in.ProjectID != rec.ProjectID {
			if rec.Delivery != nil && rec.DispatchedAt == nil {
				return "", "", errIssueConflict
			}
			if *in.ProjectID != unfiledProject {
				target, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(*in.ProjectID))
				if err != nil || target.Status != "active" {
					return "", "", cmp.Or(err, db.ErrProjectNotFound)
				}
			}
			if err := c.checkIssueMove(ctx, t, *in.ProjectID); err != nil {
				return "", "", err
			}
			rec.ProjectID = *in.ProjectID
			project := issueAttachmentID(rec.ProjectID)
			edit.Project = &project
		}
		if in.DoneWhen != nil {
			rec.DoneWhen = cleanIssueCriteria(*in.DoneWhen)
		}
		rec.UpdatedAt = time.Now().UTC()
		records[t.id] = rec
		if err := c.saveIssueRecords(ctx, records); err != nil {
			return "", "", err
		}
		if err := c.host.EditIssueTodo(ctx, t.id, edit); err != nil {
			if existed {
				records[t.id] = original
			} else {
				delete(records, t.id)
			}
			return "", "", errors.Join(err, c.saveIssueRecords(ctx, records))
		}
		return "", "", nil
	})
}

func (c *Component) deleteIssue(w http.ResponseWriter, r *http.Request) {
	c.changeIssue(w, r, func(ctx context.Context, t IssueTodo, rec projectIssueRecord, _ projectFolder, records map[string]projectIssueRecord) (string, string, error) {
		if rec.Delivery != nil && rec.DispatchedAt == nil {
			return "", "", errIssueConflict
		}
		if err := c.host.RemoveIssueTodo(ctx, t.id); err != nil {
			return "", "", err
		}
		delete(records, t.id)
		if err := c.saveIssueRecords(ctx, records); err != nil {
			c.host.Logf("project issue %s: removing obsolete overlay: %v", t.id, err)
		}
		return "deleted", "", nil
	})
}

func (c *Component) assignIssue(w http.ResponseWriter, r *http.Request) {
	var in issueAssignment
	if err := decodeOptionalBody(w, r, &in, 32<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	c.changeIssue(w, r, func(ctx context.Context, t IssueTodo, rec projectIssueRecord, folder projectFolder, records map[string]projectIssueRecord) (string, string, error) {
		note, err := c.issueDispatch(ctx, folder, t, rec, records, in)
		return "dispatch", note, err
	})
}

func (c *Component) commentIssue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body string `json:"body"`
	}
	if err := decodeOptionalBody(w, r, &in, 32<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if in.Body = strings.TrimSpace(in.Body); in.Body == "" {
		c.writeIssueError(w, errIssueInput)
		return
	}
	c.changeIssue(w, r, func(ctx context.Context, t IssueTodo, rec projectIssueRecord, _ projectFolder, records map[string]projectIssueRecord) (string, string, error) {
		rec.UpdatedAt = time.Now().UTC()
		rec.Comments = appendIssueComment(rec.Comments, in.Body, rec.UpdatedAt)
		records[t.id] = rec
		if err := c.saveIssueRecords(ctx, records); err != nil {
			return "", "", err
		}
		return "delivered", c.sendIssueComment(ctx, t, rec, rec.Comments[len(rec.Comments)-1]), nil
	})
}

func (c *Component) changeIssue(w http.ResponseWriter, r *http.Request,
	change func(context.Context, IssueTodo, projectIssueRecord, projectFolder, map[string]projectIssueRecord) (string, string, error),
) {
	ctx, id := r.Context(), r.PathValue("issue_id")
	c.issues.write.Lock()
	defer c.issues.write.Unlock()
	records, err := c.readIssueRecords(ctx)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	t, rec, folder, err := c.issueInProject(ctx, r.PathValue("id"), id, records)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	key, value, err := change(ctx, t, rec, folder, records)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	if key == "deleted" {
		apierr.WriteJSON(w, map[string]any{"deleted": true, "id": id})
		return
	}
	c.writeIssue(w, ctx, id, key, value)
}

func (c *Component) moveIssueSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Target   string `json:"target_project_id"`
		Remember bool   `json:"remember_folder"`
	}
	if err := decodeOptionalBody(w, r, &in, 16<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	ctx := r.Context()
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	target, ok := ws.folder(in.Target)
	if !ok || !target.Enabled {
		c.writeIssueError(w, db.ErrProjectNotFound)
		return
	}
	row, err := c.issueSessionRow(ctx, ws, r.PathValue("id"), r.PathValue("mid"), r.PathValue("sid"))
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	subject, err := c.projectSubject("session", row.MachineID+"/"+row.SessionID)
	if err != nil {
		c.writeIssueError(w, errIssueInput)
		return
	}
	now := time.Now().UTC()
	proposed := assistantwire.ProjectAssignment{ProjectID: assistantwire.ProjectID(issueAttachmentID(in.Target)),
		State: "assigned", Source: "user", Confidence: 1, UpdatedAt: now}
	if target.IsGeneral {
		proposed.State = "held_out"
	}
	saved, err := c.projectStore().AssignProject(ctx, subject.Filing(proposed), "owner", projectadapt.Apply)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	if saved.Changed {
		c.syncProjectFiling(ctx, saved.Assignment)
		c.broadcastTreeChanged(ctx)
	}
	added := false
	if in.Remember && row.Cwd != "" && !target.IsGeneral {
		added, err = c.rememberIssueFolder(ctx, proposed.ProjectID, target.NodeKey, row.MachineID, row.Cwd, now)
		if err != nil {
			c.host.Logf("project workspace: save folder rule after moving session: %v", err)
		}
	}
	apierr.WriteJSON(w, map[string]any{"moved": true, "project_id": in.Target, "rule_added": added, "rule_failed": err != nil})
}

func (c *Component) rememberIssueFolder(ctx context.Context, projectID assistantwire.ProjectID, node, machine, cwd string, now time.Time) (bool, error) {
	if strings.ContainsAny(cwd, "*?[") {
		return false, errIssueInput
	}
	folder := assistantwire.ProjectFolder{MachineID: wireids.MachineID(machine), Pattern: cwd}
	var previous int64
	set, err := c.projectStore().ChangeProjectRules(ctx, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		previous = set.Revision
		for _, rule := range set.Rules {
			if rule.Enabled && rule.ProjectID == projectID && folderOnlySessionRule(rule) && slices.Contains(rule.Conditions.Folders, folder) {
				return set.Rules, nil
			}
		}
		priority := int64(1)
		if len(set.Rules) > 0 {
			priority = set.Rules[len(set.Rules)-1].Priority
			if priority == math.MaxInt64 {
				return nil, errIssueConflict
			}
			priority++
		}
		rule, err := projectadapt.NormalizeProjectRule(assistantwire.ProjectRule{
			ID: assistantwire.ProjectRuleID("rule-" + randomHex(16)), Priority: priority, CreatedAt: now, UpdatedAt: now,
			ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, SubjectKinds: []string{"session"},
				NodeKey: node, ProjectID: projectID, Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{folder}}},
		})
		if err != nil {
			return nil, err
		}
		rules := append(set.Rules, rule)
		return rules, projectadapt.ValidateProjectRules(rules)
	})
	if err != nil || set.Revision == previous {
		return false, err
	}
	c.syncRunsOnConnections(ctx)
	c.queueProjectSort(nil, false, true)
	return true, nil
}

func (c *Component) promoteIssueSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string `json:"title"`
		Notes string `json:"notes"`
	}
	if err := decodeOptionalBody(w, r, &in, 32<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	ctx, pid := r.Context(), r.PathValue("id")
	c.issues.write.Lock()
	defer c.issues.write.Unlock()
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	row, err := c.issueSessionRow(ctx, ws, pid, r.PathValue("mid"), r.PathValue("sid"))
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	if row.IssueID != "" {
		c.writeIssue(w, ctx, row.IssueID, "", "")
		return
	}
	records, err := c.readIssueRecords(ctx)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	todo := issueTodoRow(pid, cmp.Or(strings.TrimSpace(in.Title), row.Title, row.SessionID), strings.TrimSpace(in.Notes))
	rec := projectIssueRecord{TodoID: todo.ID, ProjectID: pid, Origin: "promoted", AssigneeKind: agent, UpdatedAt: todo.UpdatedAt}
	if err := c.insertIssue(ctx, todo, rec, records); err != nil {
		c.writeIssueError(w, err)
		return
	}
	target := issueRunFromSession(row.routedSessionRow)
	if err := c.bindIssueTarget(ctx, IssueTodo{id: todo.ID}, target); err != nil {
		if cleanup := c.host.RemoveIssueTodo(ctx, todo.ID); cleanup == nil {
			delete(records, todo.ID)
			err = errors.Join(err, c.saveIssueRecords(ctx, records))
		} else {
			err = errors.Join(err, cleanup)
		}
		c.writeIssueError(w, err)
		return
	}
	c.writeIssue(w, ctx, todo.ID, "", "")
}

func (c *Component) writeIssue(w http.ResponseWriter, ctx context.Context, id, key, val string) {
	issue, err := c.findIssue(ctx, id)
	if err != nil {
		c.writeIssueError(w, err)
		return
	}
	body := map[string]any{"issue": issue}
	if key != "" {
		body[key] = val
	}
	apierr.WriteJSON(w, body)
}

func (c *Component) writeIssueError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errIssueNotFound), errors.Is(err, db.ErrTodoNotFound), errors.Is(err, db.ErrProjectNotFound):
		apierr.Write(w, http.StatusNotFound, errIssueNotFound)
	case errors.Is(err, errIssueConflict), errors.Is(err, db.ErrTodoCompleted), errors.Is(err, db.ErrProjectConflict):
		apierr.Write(w, http.StatusConflict, errIssueConflict)
	case issueErrorIsInput(err):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		c.host.Logf("project workspace: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, errIssueTarget)
	}
}
