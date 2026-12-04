package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// resolveNewProject finds a non-archived project in the Projects store by exact ID,
// case-insensitive name, KB slug, or alias.
func (s *Service) resolveNewProject(ctx context.Context, query string) (assistantwire.ProjectRecord, bool, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return assistantwire.ProjectRecord{}, false, nil
	}
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return assistantwire.ProjectRecord{}, false, err
	}
	var byName, byAlias *assistantwire.ProjectRecord
	for i := range projects {
		p := &projects[i]
		if retiredProject(*p) {
			continue
		}
		if string(p.ID) == query {
			return *p, true, nil
		}
		if byName == nil && strings.EqualFold(strings.TrimSpace(p.Name), query) {
			byName = p
		}
		if byAlias == nil {
			if p.KBSlug != "" && strings.EqualFold(strings.TrimSpace(p.KBSlug), query) {
				byAlias = p
			} else {
				for _, alias := range p.Aliases {
					if strings.EqualFold(strings.TrimSpace(alias), query) {
						byAlias = p
						break
					}
				}
			}
		}
	}
	if byName != nil {
		return *byName, true, nil
	}
	if byAlias != nil {
		return *byAlias, true, nil
	}
	return assistantwire.ProjectRecord{}, false, nil
}

// callerProject resolves the active project owned by a project manager/leader conversation
// or containing the caller's session-tree node.
func (s *Service) callerProject(ctx context.Context, machine, session string) (assistantwire.ProjectRecord, bool) {
	session = strings.TrimSpace(session)
	if session == "" {
		return assistantwire.ProjectRecord{}, false
	}
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) == 0 {
		return assistantwire.ProjectRecord{}, false
	}
	byID := make(map[assistantwire.ProjectID]assistantwire.ProjectRecord, len(projects))
	for _, p := range projects {
		byID[p.ID] = p
		if !retiredProject(p) && p.MasterDirectionID.String() == session {
			return p, true
		}
	}
	if machine != "" {
		if node, err := s.findSessionTreeNode(ctx, s.canonical(machine), session); err == nil && node != nil {
			if p, err := s.activeProjectForNode(ctx, *node); err == nil {
				return p, true
			}
			key := sessiontree.KeyOf(*node)
			if memberships, err := s.effectiveSessionProjects(ctx, store, []sessiontree.NodeKey{key}, []proto.SessionTreeNode{*node}, nil, nil); err == nil {
				if eff := memberships[key]; eff.ProjectID != "" {
					if p, ok := byID[eff.ProjectID]; ok && !retiredProject(p) {
						return p, true
					}
				}
			}
		}
	}
	return assistantwire.ProjectRecord{}, false
}

// assignTodoToProject records or clears a to-do's project assignment in project_assignments (subject_kind='todo').
func (s *Service) assignTodoToProject(ctx context.Context, todoID string, projectID assistantwire.ProjectID, source, actor string) error {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return nil
	}
	subject, err := s.projectSubject("todo", todoID)
	if err != nil {
		return err
	}
	source = cmp.Or(strings.TrimSpace(source), "explicit_binding")
	actor = cmp.Or(strings.TrimSpace(actor), "assistant")
	now := time.Now().UTC()
	var proposed assistantwire.ProjectAssignment
	if projectID == "" {
		proposed = assistantwire.ProjectAssignment{
			State:     "unassigned",
			Source:    source,
			UpdatedAt: now,
		}
	} else {
		proposed = assistantwire.ProjectAssignment{
			ProjectID: projectID,
			State:     "assigned",
			Source:    source,
			UpdatedAt: now,
		}
	}
	change, err := s.projectStore().AssignProject(ctx, subject.Filing(proposed), actor, projectadapt.Apply)
	if err != nil {
		return err
	}
	if change.Assignment.ProjectID != projectID || change.Assignment.State != proposed.State {
		return errors.New("the to-do has an owner-locked project assignment; change it from Projects first")
	}
	if change.Changed {
		s.todosChanged(ctx)
	}
	return nil
}

// todoAssignedProjects batch-loads active project records for the given to-do IDs from project_assignments.
func (s *Service) todoAssignedProjects(ctx context.Context, todoIDs []string) map[string]assistantwire.ProjectRecord {
	if len(todoIDs) == 0 {
		return nil
	}
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) == 0 {
		return nil
	}
	byID := make(map[assistantwire.ProjectID]assistantwire.ProjectRecord, len(projects))
	for _, p := range projects {
		byID[p.ID] = p
	}
	out := make(map[string]assistantwire.ProjectRecord)
	for batch := range slices.Chunk(todoIDs, 512) {
		filings, err := store.TodoProjectAssignments(ctx, batch)
		if err != nil {
			continue
		}
		for tid, a := range filings {
			if a.State == "assigned" && a.ProjectID != "" && !db.IsDerivedProjectSource(a.Source) {
				if p, ok := byID[a.ProjectID]; ok {
					out[tid] = p
				}
			}
		}
	}
	return out
}

// populateTodoProjects attaches project_id and project_name from project_assignments onto listedTodo rows.
func (s *Service) populateTodoProjects(ctx context.Context, items []listedTodo) {
	if len(items) == 0 {
		return
	}
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	assigned := s.todoAssignedProjects(ctx, ids)
	sessions := s.projectTodoSessionsBatch(ctx, ids)
	for i := range items {
		items[i].Sessions = sessions[items[i].ID]
		if p, ok := assigned[items[i].ID]; ok {
			items[i].ProjectID = p.ID
			items[i].ProjectName = p.Name
		}
	}
}

// projectDefaultDispatchTarget resolves default (machineID, pool, baseCWD) for a project manager's
// autonomous tree_spawn dispatch when explicit arguments are omitted.
func (s *Service) projectDefaultDispatchTarget(ctx context.Context, proj *assistantwire.ProjectRecord, parent proto.SessionTreeNode, callerMachine string, live proto.Session) (machineID, pool, baseCWD string) {
	if proj != nil {
		pool = cmp.Or(strings.TrimSpace(parent.DefaultPool), strings.TrimSpace(proj.DefaultPool))
		if pool == "" && proj.ManagerSettings != nil {
			pool = strings.TrimSpace(proj.ManagerSettings.PoolID.String())
		}
		if proj.ManagerSettings != nil && proj.ManagerSettings.MachineID != "" {
			machineID = s.canonical(proj.ManagerSettings.MachineID.String())
		}
	} else {
		pool = strings.TrimSpace(parent.DefaultPool)
	}
	if machineID == "" || machineID == "assistant" {
		rtMachine := s.canonical(sessiontree.RuntimeMachine(parent))
		if rtMachine != "" && rtMachine != "assistant" {
			machineID = rtMachine
		}
	}
	if machineID == "" || machineID == "assistant" {
		cm := s.canonical(callerMachine)
		if cm != "" && cm != "assistant" {
			machineID = cm
		}
	}
	baseCWD = cmp.Or(strings.TrimSpace(parent.Workspace.BaseCWD), strings.TrimSpace(parent.Workspace.Path))
	if baseCWD == "" && proj != nil {
		var home string
		if m, ok := s.sessionTreeDevice(ctx, machineID); ok {
			home = m.Home
		}
		var rules []assistantwire.ProjectRule
		if rs, err := s.projectStore().ProjectRules(ctx); err == nil {
			rules = rs.Rules
		}
		baseCWD = projectManagerDirectory(*proj, machineID, home, rules, s.physicalSameMachine)
	}
	if baseCWD == "" {
		baseCWD = cmp.Or(strings.TrimSpace(live.WorkspaceCwd), strings.TrimSpace(live.Cwd))
	}
	return machineID, pool, baseCWD
}

// toolTodoLinkSession binds an existing to-do to an existing session-tree node via task_links
// (kind='session_tree_node', role='delivery'), and ensures the to-do is assigned to the node's project.
func (s *Service) toolTodoLinkSession(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		TodoID    string `json:"todo_id"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	todoID := strings.TrimSpace(a.TodoID)
	sessionID := strings.TrimSpace(a.SessionID)
	if todoID == "" {
		return "", errors.New("todo_id is required")
	}
	if sessionID == "" {
		return "", errors.New("session_id is required")
	}
	if _, ok := s.todoNow(todoID); !ok {
		return "", fmt.Errorf("no to-do %q: todo_list has their ids", todoID)
	}
	targetMachine := s.canonical(cmp.Or(strings.TrimSpace(a.MachineID), strings.TrimSpace(machine)))
	node, err := s.findSessionTreeNode(ctx, targetMachine, sessionID)
	if err != nil {
		return "", err
	}
	if node == nil {
		return "", fmt.Errorf("session %s/%s is not registered in the session tree", targetMachine, sessionID)
	}
	if sessiontree.IsProjectSessionID(node.SessionID) {
		return "", errors.New("cannot bind a to-do directly to a project container node; bind a worker session instead")
	}
	rules, err := s.toolSessionReferenceRules(ctx)
	if err != nil {
		return "", err
	}
	if rules.inTree {
		if err := s.referenceError(ctx, rules.check(sessiontree.KeyOf(*node), sessiontree.ReferenceMessage)); err != nil {
			return "", err
		}
	}
	updated, err := s.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{
		MachineID: node.MachineID,
		SessionID: node.SessionID,
		TodoID:    &todoID,
	})
	if err != nil {
		return "", err
	}
	var assignedProject assistantwire.ProjectID
	if effs, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{sessiontree.KeyOf(updated)}, []proto.SessionTreeNode{updated}, nil, nil); err == nil {
		if eff := effs[sessiontree.KeyOf(updated)]; eff.ProjectID != "" {
			assignedProject = eff.ProjectID
		}
	}
	if assignedProject == "" {
		if proj, ok := s.callerProject(ctx, machine, self); ok {
			assignedProject = proj.ID
		}
	}
	if assignedProject != "" {
		if err := s.assignTodoToProject(ctx, todoID, assignedProject, "explicit_binding", cmp.Or(self, "assistant")); err != nil {
			return "", fmt.Errorf("session linked but project assignment failed: %w", err)
		}
	}
	resp := map[string]any{
		"linked":     true,
		"todo_id":    todoID,
		"node_ref":   updated.EntityRef(),
		"machine_id": updated.MachineID,
		"session_id": updated.SessionID,
	}
	if assignedProject != "" {
		resp["project_id"] = assignedProject
	}
	raw, _ := json.Marshal(resp)
	return string(raw), nil
}

// toolTodoUnlinkSession removes the task_links delivery association between a to-do and a session-tree node.
func (s *Service) toolTodoUnlinkSession(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		TodoID    string `json:"todo_id"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	todoID := strings.TrimSpace(a.TodoID)
	sessionID := strings.TrimSpace(a.SessionID)
	if todoID == "" {
		return "", errors.New("todo_id is required")
	}
	if sessionID == "" {
		return "", errors.New("session_id is required")
	}
	targetMachine := s.canonical(cmp.Or(strings.TrimSpace(a.MachineID), strings.TrimSpace(machine)))
	node, err := s.findSessionTreeNode(ctx, targetMachine, sessionID)
	if err != nil {
		return "", err
	}
	if node == nil {
		return "", fmt.Errorf("session %s/%s is not registered in the session tree", targetMachine, sessionID)
	}
	if sessiontree.IsProjectSessionID(node.SessionID) {
		return "", errors.New("cannot unbind a project container node")
	}
	rules, err := s.toolSessionReferenceRules(ctx)
	if err != nil {
		return "", err
	}
	if rules.inTree {
		if err := s.referenceError(ctx, rules.check(sessiontree.KeyOf(*node), sessiontree.ReferenceMessage)); err != nil {
			return "", err
		}
	}
	if node.TodoID != "" && node.TodoID != todoID {
		return "", fmt.Errorf("session %s/%s is bound to %s, not %s", node.MachineID, node.SessionID, node.TodoID, todoID)
	}
	empty := ""
	updated, err := s.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{
		MachineID: node.MachineID,
		SessionID: node.SessionID,
		TodoID:    &empty,
	})
	if err != nil {
		return "", err
	}
	resp := map[string]any{
		"linked":     false,
		"todo_id":    todoID,
		"node_ref":   updated.EntityRef(),
		"machine_id": updated.MachineID,
		"session_id": updated.SessionID,
	}
	raw, _ := json.Marshal(resp)
	return string(raw), nil
}

// projectManagerOwnerStepPlan reports whether a project manager's task_plan call includes at least one
// task with an explicit owner_step requiring user confirmation (spending, outward action, irreversible).
// Routine autonomous dispatch inside a project uses tree_spawn instead.
func (s *Service) projectManagerOwnerStepPlan(ctx context.Context, machine, session string, args json.RawMessage) bool {
	if _, ok := s.callerProject(ctx, machine, session); !ok {
		return false
	}
	var a struct {
		Tasks []struct {
			OwnerStep string `json:"owner_step"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(args, &a); err != nil || len(a.Tasks) == 0 {
		return false
	}
	for _, task := range a.Tasks {
		if strings.TrimSpace(task.OwnerStep) != "" {
			return true
		}
	}
	return false
}

// enrichProjectTodoAssignments attaches to-do titles, completion state, and bound session-tree nodes
// (from task_links) to todo assignments returned by GET /api/v1/projects/{id}/members.
func (s *Service) enrichProjectTodoAssignments(ctx context.Context, rows []assistantwire.ProjectAssignment) {
	if len(rows) == 0 {
		return
	}
	hasTodo := false
	for i := range rows {
		if rows[i].SubjectKind == "todo" {
			hasTodo = true
			break
		}
	}
	if !hasTodo {
		return
	}
	_ = s.ensureTodosLoaded(ctx)
	var ids []string
	for _, row := range rows {
		if row.SubjectKind == "todo" {
			ids = append(ids, string(row.SubjectID))
		}
	}
	sessions := s.projectTodoSessionsBatch(ctx, ids)
	for i := range rows {
		a := &rows[i]
		if a.SubjectKind != "todo" {
			continue
		}
		tid := string(a.SubjectID)
		if t, ok := s.todoNow(tid); ok {
			if a.Title == "" {
				a.Title = t.Title
			}
			a.TodoDone = t.DoneAt != nil && t.StartError == ""
		}
		a.Sessions = sessions[tid]
	}
}

func (s *Service) projectTodoSessionsBatch(ctx context.Context, ids []string) map[string][]assistantwire.ProjectTodoSession {
	nodes, err := s.sessionTreeStore().SessionTreeListByTodos(ctx, ids)
	if err != nil {
		return nil
	}
	sessions := make(map[string][]assistantwire.ProjectTodoSession)
	for _, n := range nodes {
		item := assistantwire.ProjectTodoSession{MachineID: wireids.MachineID(sessiontree.RuntimeMachine(n)), SessionID: wireids.SessionID(cmp.Or(n.ResumeHandle, n.SessionID)), Title: n.Title, State: string(n.State)}
		if live, ok := s.sessionTreeLiveSession(ctx, item.MachineID.String(), item.SessionID.String()); ok && live.Status != "" {
			item.LiveState = string(live.Status)
		}
		sessions[n.TodoID] = append(sessions[n.TodoID], item)
	}
	return sessions
}
