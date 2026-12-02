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

// First-class Project Folder Workspace and Issue-First task orchestration.
//
// Core invariants:
//   - Projects are top-level folders (backed by RoutingProject + a built-in "general" catch-all folder).
//   - Issues are strictly owner-initiated (or explicitly promoted/confirmed); standalone/background
//     sessions never pollute a Project's Issue list automatically.
//   - Dual-track assignment: an Issue can be assigned to the folder's Project Master (orchestration
//     mode via Master conversation / Session Tree), directly to a Node Execution Pool (Multica fast
//     path in an isolated session), or left unassigned in Backlog.
//   - Sessions routed into a folder via static folder mappings or L1.5/L2 triage can be moved
//     between folders (optionally remembering the folder mapping) or explicitly promoted to an Issue.

const (
	projectIssuesSettingKey = "assistant.project_issues"

	projectFolderGeneralID = "general"

	issueStatusBacklog    = "backlog"
	issueStatusInProgress = "in_progress"
	issueStatusNeedsYou   = "needs_you"
	issueStatusInReview   = "in_review"
	issueStatusDone       = "done"

	issueAssigneeNone   = "none"
	issueAssigneePool   = "pool"
	issueAssigneeMaster = "master"
	issueAssigneeRole   = "role"

	maxProjectIssueComments = 50
)

type projectIssueComment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"` // owner | master | agent | system
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type projectIssueRecord struct {
	TodoID           string                `json:"todo_id"`
	ProjectID        string                `json:"project_id"`
	Status           string                `json:"status"`
	AssigneeKind     string                `json:"assignee_kind"`
	AssigneePoolID   string                `json:"assignee_pool_id,omitempty"`
	AssigneeMasterID string                `json:"assignee_master_id,omitempty"`
	AssigneeRoleID   string                `json:"assignee_role_id,omitempty"`
	DoneWhen         []string              `json:"done_when,omitempty"`
	Origin           string                `json:"origin"` // manual | promoted | proposal
	Comments         []projectIssueComment `json:"comments,omitempty"`
	DispatchedAt     *time.Time            `json:"dispatched_at,omitempty"`
	UpdatedAt        time.Time             `json:"updated_at"`
}

type projectIssuesBook struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	loaded  bool
	gen     uint64
	records map[string]projectIssueRecord // keyed by todo_id
}

type projectIssueCounts struct {
	Backlog    int `json:"backlog"`
	InProgress int `json:"in_progress"`
	NeedsYou   int `json:"needs_you"`
	InReview   int `json:"in_review"`
	Done       int `json:"done"`
	Open       int `json:"open"`
}

type projectFolderSummary struct {
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	Description       string             `json:"description,omitempty"`
	IsGeneral         bool               `json:"is_general,omitempty"`
	MachineID         string             `json:"machine_id,omitempty"`
	Folders           []string           `json:"folders,omitempty"`
	DefaultPoolID     string             `json:"default_pool_id,omitempty"`
	MasterID          string             `json:"master_id,omitempty"`
	MasterName        string             `json:"master_name,omitempty"`
	MasterMachineID   string             `json:"master_machine_id,omitempty"`
	MasterStatus      string             `json:"master_status"` // ready | starting | unassigned | error
	MasterError       string             `json:"master_error,omitempty"`
	EscalationTargets []string           `json:"escalation_targets,omitempty"`
	ReportTo          []string           `json:"report_to,omitempty"`
	Enabled           bool               `json:"enabled"`
	IssueCounts       projectIssueCounts `json:"issue_counts"`
	SessionCount      int                `json:"session_count"`
	RoutineCount      int                `json:"routine_count"`
}

type projectIssueRunView struct {
	MachineID  string     `json:"machine_id"`
	SessionID  string     `json:"session_id"`
	Title      string     `json:"title,omitempty"`
	Cwd        string     `json:"cwd,omitempty"`
	Agent      string     `json:"agent,omitempty"`
	State      string     `json:"state,omitempty"`
	StartError string     `json:"start_error,omitempty"`
	Active     bool       `json:"active"`
	LinkedAt   time.Time  `json:"linked_at"`
	ReleasedAt *time.Time `json:"released_at,omitempty"`
}

type projectIssueView struct {
	ID               string                `json:"id"`
	ProjectID        string                `json:"project_id"`
	ProjectName      string                `json:"project_name,omitempty"`
	Title            string                `json:"title"`
	Notes            string                `json:"notes"`
	Status           string                `json:"status"`
	AssigneeKind     string                `json:"assignee_kind"`
	AssigneePoolID   string                `json:"assignee_pool_id,omitempty"`
	AssigneePoolName string                `json:"assignee_pool_name,omitempty"`
	AssigneeMasterID string                `json:"assignee_master_id,omitempty"`
	AssigneeRoleID   string                `json:"assignee_role_id,omitempty"`
	AssigneeRoleName string                `json:"assignee_role_name,omitempty"`
	DoneWhen         []string              `json:"done_when,omitempty"`
	Origin           string                `json:"origin"`
	PRURL            string                `json:"pr_url,omitempty"`
	Stage            string                `json:"stage,omitempty"`
	NeedsYou         bool                  `json:"needs_you"`
	Runs             []projectIssueRunView `json:"runs"`
	Comments         []projectIssueComment `json:"comments"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
	DoneAt           *time.Time            `json:"done_at,omitempty"`
	DispatchedAt     *time.Time            `json:"dispatched_at,omitempty"`
}

type projectSessionRowView struct {
	routedSessionRow
	IssueID    string `json:"issue_id,omitempty"`
	IssueTitle string `json:"issue_title,omitempty"`
}

type projectWorkspaceResponse struct {
	Project     projectFolderSummary    `json:"project"`
	Projects    []projectFolderSummary  `json:"projects"`
	Issues      []projectIssueView      `json:"issues"`
	Sessions    []projectSessionRowView `json:"sessions"`
	Routines    []routedRoutineRow      `json:"routines"`
	NodePools   []routedPoolSummary     `json:"node_pools"`
	Roles       []agentRoleRecord       `json:"roles"`
	CanWrite    bool                    `json:"can_write"`
	GeneratedAt time.Time               `json:"generated_at"`
}

func validIssueStatus(st string) bool {
	switch st {
	case issueStatusBacklog, issueStatusInProgress, issueStatusNeedsYou, issueStatusInReview, issueStatusDone:
		return true
	}
	return false
}

func validAssigneeKind(k string) bool {
	switch k {
	case "", issueAssigneeNone, issueAssigneePool, issueAssigneeMaster, issueAssigneeRole:
		return true
	}
	return false
}

func normalizeProjectID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || strings.EqualFold(id, projectFolderGeneralID) {
		return projectFolderGeneralID
	}
	return id
}

func (s *Service) projectIssuesMap(ctx context.Context) map[string]projectIssueRecord {
	s.projectIssues.mu.RLock()
	if s.projectIssues.loaded {
		out := make(map[string]projectIssueRecord, len(s.projectIssues.records))
		for k, v := range s.projectIssues.records {
			cp := v
			cp.DoneWhen = slices.Clone(v.DoneWhen)
			cp.Comments = slices.Clone(v.Comments)
			out[k] = cp
		}
		s.projectIssues.mu.RUnlock()
		return out
	}
	gen := s.projectIssues.gen
	s.projectIssues.mu.RUnlock()

	loaded := map[string]projectIssueRecord{}
	if st := s.store(); st != nil {
		var decoded map[string]projectIssueRecord
		if found, err := st.Setting(ctx, projectIssuesSettingKey, &decoded); err == nil && found && decoded != nil {
			loaded = decoded
		}
	}

	s.projectIssues.mu.Lock()
	if !s.projectIssues.loaded && s.projectIssues.gen == gen {
		s.projectIssues.records = loaded
		s.projectIssues.loaded = true
	}
	out := make(map[string]projectIssueRecord, len(s.projectIssues.records))
	for k, v := range s.projectIssues.records {
		cp := v
		cp.DoneWhen = slices.Clone(v.DoneWhen)
		cp.Comments = slices.Clone(v.Comments)
		out[k] = cp
	}
	s.projectIssues.mu.Unlock()
	return out
}

func (s *Service) saveProjectIssues(ctx context.Context, records map[string]projectIssueRecord) error {
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, projectIssuesSettingKey, records); err != nil {
			return err
		}
	}
	s.projectIssues.mu.Lock()
	cp := make(map[string]projectIssueRecord, len(records))
	for k, v := range records {
		rec := v
		rec.DoneWhen = slices.Clone(v.DoneWhen)
		rec.Comments = slices.Clone(v.Comments)
		cp[k] = rec
	}
	s.projectIssues.records = cp
	s.projectIssues.loaded = true
	s.projectIssues.gen++
	s.projectIssues.mu.Unlock()
	return nil
}

func (s *Service) upsertProjectIssueRecord(ctx context.Context, rec projectIssueRecord) error {
	s.projectIssues.writeMu.Lock()
	defer s.projectIssues.writeMu.Unlock()
	all := s.projectIssuesMap(ctx)
	all[rec.TodoID] = rec
	return s.saveProjectIssues(ctx, all)
}

func (s *Service) deleteProjectIssueRecord(ctx context.Context, todoID string) error {
	s.projectIssues.writeMu.Lock()
	defer s.projectIssues.writeMu.Unlock()
	all := s.projectIssuesMap(ctx)
	if _, ok := all[todoID]; !ok {
		return nil
	}
	delete(all, todoID)
	return s.saveProjectIssues(ctx, all)
}

func (s *Service) findRoutingProject(cfg SessionRoutingConfig, projectID string) (RoutingProject, bool) {
	pid := normalizeProjectID(projectID)
	if pid == projectFolderGeneralID {
		return RoutingProject{
			ID:       projectFolderGeneralID,
			Name:     "General / Unfiled",
			MasterID: cfg.GeneralMasterID,
			Enabled:  true,
		}, true
	}
	for _, p := range cfg.Projects {
		if p.ID == pid {
			return p, true
		}
	}
	return RoutingProject{}, false
}

func deriveIssueStatus(rec projectIssueRecord, td Todo, liveStates map[[2]string]proto.Session) (string, bool) {
	if td.DoneAt != nil {
		return issueStatusDone, false
	}
	if rec.Status == issueStatusDone {
		// Todo was reopened after being marked done.
		if rec.AssigneeKind != issueAssigneeNone {
			return issueStatusInProgress, false
		}
		return issueStatusBacklog, false
	}
	// Check live agent states for needs_you signals.
	hasActiveRun := false
	for _, a := range td.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		hasActiveRun = true
		if ls, ok := liveStates[[2]string{a.MachineID, a.SessionID}]; ok {
			st := ls.FoldedState()
			if st == proto.StateNeedsYou || ls.Status == proto.StatusInterrupted {
				return issueStatusNeedsYou, true
			}
		}
		if a.StartError != "" {
			return issueStatusNeedsYou, true
		}
	}
	if td.Supervision != nil && td.Supervision.State == "needs_user" {
		return issueStatusNeedsYou, true
	}
	if rec.Status == issueStatusNeedsYou {
		return issueStatusNeedsYou, true
	}
	if rec.Status == issueStatusInReview {
		return issueStatusInReview, true
	}
	if rec.Status == issueStatusInProgress || hasActiveRun {
		return issueStatusInProgress, false
	}
	return cmp.Or(rec.Status, issueStatusBacklog), false
}

func (s *Service) lookupSessionMeta(ctx context.Context, mid, sid string) (proto.Session, bool) {
	if list, _, err := s.sessionsMuted(ctx, mid); err == nil {
		for _, ls := range list {
			if ls.SessionID == sid {
				if ls.MachineID == "" {
					ls.MachineID = mid
				}
				return ls, true
			}
		}
	}
	for _, ls := range s.liveFleetSessions() {
		if ls.MachineID == mid && ls.SessionID == sid {
			return ls, true
		}
	}
	return proto.Session{}, false
}

func (s *Service) liveSessionStateMap() map[[2]string]proto.Session {
	out := map[[2]string]proto.Session{}
	for _, ls := range s.liveFleetSessions() {
		out[[2]string{ls.MachineID, ls.SessionID}] = ls
	}
	return out
}

func (s *Service) buildProjectFoldersAndIssues(ctx context.Context) ([]projectFolderSummary, map[string][]projectIssueView, []projectIssueView, []routedSessionRow, []routedRoutineRow, []routedPoolSummary) {
	cfg := s.sessionRoutingConfig(ctx)
	payload := s.routingResponsePayload(ctx, cfg, true)
	_, nodePools := s.routingPoolSummaries(ctx)
	poolNameByID := make(map[string]string, len(nodePools))
	for _, p := range nodePools {
		poolNameByID[p.ID] = p.Name
	}

	routedSessions := s.listRoutedSessions(ctx)
	routines, _ := payload["routines"].([]routedRoutineRow)
	projViews, _ := payload["projects"].([]routedProjectView)
	generalView, _ := payload["general_master"].(routedGeneralMasterView)

	// Collect summaries for configured projects + built-in General folder.
	folders := make([]projectFolderSummary, 0, len(projViews)+1)
	folderIdx := make(map[string]int, len(projViews)+1)
	projectNameByID := map[string]string{
		projectFolderGeneralID: "General / Unfiled",
	}
	for _, pv := range projViews {
		if pv.Derived {
			continue
		}
		folderIdx[pv.ID] = len(folders)
		projectNameByID[pv.ID] = pv.Name
		folders = append(folders, projectFolderSummary{
			ID:                pv.ID,
			Name:              pv.Name,
			Description:       pv.Description,
			MachineID:         pv.MachineID,
			Folders:           slices.Clone(pv.Folders),
			DefaultPoolID:     pv.DefaultPoolID,
			MasterID:          pv.MasterID,
			MasterName:        pv.MasterName,
			MasterMachineID:   pv.MasterMachineID,
			MasterStatus:      pv.MasterStatus,
			MasterError:       pv.MasterError,
			EscalationTargets: slices.Clone(pv.EffectiveEscalations),
			ReportTo:          slices.Clone(pv.ReportTo),
			Enabled:           pv.Enabled,
			SessionCount:      pv.SessionCount,
			RoutineCount:      pv.RoutineCount,
		})
	}
	folderIdx[projectFolderGeneralID] = len(folders)
	folders = append(folders, projectFolderSummary{
		ID:                projectFolderGeneralID,
		Name:              "General / Unfiled",
		Description:       "Catch-all folder for unmapped sessions and general issues.",
		IsGeneral:         true,
		MasterID:          generalView.ID,
		MasterName:        generalView.Name,
		MasterMachineID:   generalView.MachineID,
		MasterStatus:      cmp.Or(generalView.Status, "unassigned"),
		MasterError:       generalView.Error,
		EscalationTargets: slices.Clone(generalView.EscalationTargets),
		Enabled:           true,
		SessionCount:      generalView.SessionCount,
		RoutineCount:      generalView.RoutineCount,
	})

	// Build explicit Issue views (strictly filtered to owner-created / promoted records).
	_ = s.ensureTodosLoaded(ctx)
	records := s.projectIssuesMap(ctx)
	liveStates := s.liveSessionStateMap()

	issuesByProject := make(map[string][]projectIssueView, len(folders))
	var needsYouAll []projectIssueView

	for todoID, rec := range records {
		td, ok := s.todoNow(todoID)
		if !ok {
			continue
		}
		pid := normalizeProjectID(rec.ProjectID)
		if _, exists := folderIdx[pid]; !exists {
			pid = projectFolderGeneralID
		}
		status, needsYou := deriveIssueStatus(rec, td, liveStates)
		runs := make([]projectIssueRunView, 0, len(td.Agents))
		for _, a := range td.Agents {
			if a.DismissedAt != nil {
				continue
			}
			runState := ""
			if ls, ok := liveStates[[2]string{a.MachineID, a.SessionID}]; ok {
				runState = ls.FoldedState()
			}
			runs = append(runs, projectIssueRunView{
				MachineID:  a.MachineID,
				SessionID:  a.SessionID,
				Title:      a.Title,
				Cwd:        a.Cwd,
				Agent:      a.Agent,
				State:      runState,
				StartError: a.StartError,
				Active:     a.ReleasedAt == nil,
				LinkedAt:   a.LinkedAt,
				ReleasedAt: a.ReleasedAt,
			})
		}
		comments := slices.Clone(rec.Comments)
		if comments == nil {
			comments = []projectIssueComment{}
		}
		roleName := ""
		if rec.AssigneeRoleID != "" {
			if r, found := s.resolveAgentRole(ctx, pid, rec.AssigneeRoleID); found {
				roleName = r.Name
			}
		}
		iv := projectIssueView{
			ID:               td.ID,
			ProjectID:        pid,
			ProjectName:      projectNameByID[pid],
			Title:            td.Title,
			Notes:            td.Notes,
			Status:           status,
			AssigneeKind:     cmp.Or(rec.AssigneeKind, issueAssigneeNone),
			AssigneePoolID:   rec.AssigneePoolID,
			AssigneePoolName: poolNameByID[rec.AssigneePoolID],
			AssigneeMasterID: rec.AssigneeMasterID,
			AssigneeRoleID:   rec.AssigneeRoleID,
			AssigneeRoleName: roleName,
			DoneWhen:         slices.Clone(rec.DoneWhen),
			Origin:           cmp.Or(rec.Origin, "manual"),
			PRURL:            td.PRURL,
			Stage:            td.Stage,
			NeedsYou:         needsYou,
			Runs:             runs,
			Comments:         comments,
			CreatedAt:        td.CreatedAt,
			UpdatedAt:        td.UpdatedAt,
			DoneAt:           td.DoneAt,
			DispatchedAt:     rec.DispatchedAt,
		}
		issuesByProject[pid] = append(issuesByProject[pid], iv)
		idx := folderIdx[pid]
		switch status {
		case issueStatusBacklog:
			folders[idx].IssueCounts.Backlog++
			folders[idx].IssueCounts.Open++
		case issueStatusInProgress:
			folders[idx].IssueCounts.InProgress++
			folders[idx].IssueCounts.Open++
		case issueStatusNeedsYou:
			folders[idx].IssueCounts.NeedsYou++
			folders[idx].IssueCounts.Open++
		case issueStatusInReview:
			folders[idx].IssueCounts.InReview++
			folders[idx].IssueCounts.Open++
		case issueStatusDone:
			folders[idx].IssueCounts.Done++
		}
		if needsYou {
			needsYouAll = append(needsYouAll, iv)
		}
	}

	sortIssues := func(list []projectIssueView) {
		rank := func(st string) int {
			switch st {
			case issueStatusNeedsYou:
				return 0
			case issueStatusInReview:
				return 1
			case issueStatusInProgress:
				return 2
			case issueStatusBacklog:
				return 3
			default:
				return 4
			}
		}
		slices.SortFunc(list, func(a, b projectIssueView) int {
			if c := cmp.Compare(rank(a.Status), rank(b.Status)); c != 0 {
				return c
			}
			if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	for pid := range issuesByProject {
		sortIssues(issuesByProject[pid])
	}
	sortIssues(needsYouAll)

	return folders, issuesByProject, needsYouAll, routedSessions, routines, nodePools
}

func formatIssueBrief(proj projectFolderSummary, td Todo, rec projectIssueRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Issue %s · Project: %s]\n", td.ID, proj.Name)
	fmt.Fprintf(&b, "Title: %s\n", td.Title)
	if strings.TrimSpace(td.Notes) != "" {
		fmt.Fprintf(&b, "\nDescription:\n%s\n", strings.TrimSpace(td.Notes))
	}
	if len(rec.DoneWhen) > 0 {
		b.WriteString("\nAcceptance criteria:\n")
		for _, item := range rec.DoneWhen {
			if s := strings.TrimSpace(item); s != "" {
				fmt.Fprintf(&b, "- %s\n", s)
			}
		}
	}
	return b.String()
}

func (s *Service) dispatchProjectIssue(ctx context.Context, projectID, issueID, assigneeKind, poolID, roleID string) (projectIssueRecord, string, error) {
	assigneeKind = strings.TrimSpace(assigneeKind)
	if assigneeKind == "" {
		assigneeKind = issueAssigneeNone
	}
	if !validAssigneeKind(assigneeKind) {
		return projectIssueRecord{}, "", fmt.Errorf("invalid assignee_kind %q", assigneeKind)
	}
	cfg := s.sessionRoutingConfig(ctx)
	proj, ok := s.findRoutingProject(cfg, projectID)
	if !ok {
		return projectIssueRecord{}, "", fmt.Errorf("project %q not found", projectID)
	}
	td, found, err := s.todo(ctx, issueID)
	if err != nil {
		return projectIssueRecord{}, "", err
	}
	if !found {
		return projectIssueRecord{}, "", fmt.Errorf("issue %q not found", issueID)
	}

	all := s.projectIssuesMap(ctx)
	rec, ok := all[issueID]
	if !ok {
		rec = projectIssueRecord{
			TodoID:    issueID,
			ProjectID: proj.ID,
			Status:    issueStatusBacklog,
			Origin:    "manual",
		}
	}
	now := time.Now().UTC()

	// Unassign -> back to Backlog.
	if assigneeKind == issueAssigneeNone {
		rec.AssigneeKind = issueAssigneeNone
		rec.AssigneePoolID = ""
		rec.AssigneeMasterID = ""
		rec.AssigneeRoleID = ""
		if rec.Status != issueStatusDone {
			rec.Status = issueStatusBacklog
		}
		rec.UpdatedAt = now
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			return rec, "", err
		}
		return rec, "unassigned", nil
	}

	folders, _, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
	var projSummary projectFolderSummary
	for _, f := range folders {
		if f.ID == proj.ID {
			projSummary = f
			break
		}
	}

	if assigneeKind == issueAssigneeMaster {
		masterID := strings.TrimSpace(proj.MasterID)
		if masterID == "" && proj.ID == projectFolderGeneralID {
			masterID = cmp.Or(strings.TrimSpace(cfg.GeneralMasterID), strings.TrimSpace(s.settings(ctx).Main))
		}
		if masterID == "" {
			return rec, "", fmt.Errorf("project %q has no Project Master assigned yet", proj.Name)
		}
		machineID := cmp.Or(s.conversationMachine(ctx, masterID, cmp.Or(proj.MachineID, s.settings(ctx).MachineID)), proj.MachineID)
		brief := formatIssueBrief(projSummary, td, rec) + "\nYou are assigned as the Project Master for this Issue. Plan, coordinate, or spawn isolated workers as needed, keep child runs under this Issue, and report back when ready for review or when an owner decision is needed."
		dispatchNote := "queued_for_master"
		if machineID != "" {
			if m, found := s.device(ctx, machineID); found && (m.Reachable || m.Online) {
				if err := s.call(ctx, m.ID, DeviceAssistantSend, map[string]any{
					"session_id": masterID,
					"text":       brief,
				}, nil); err != nil {
					return rec, "", fmt.Errorf("failed to dispatch issue to Project Master: %w", err)
				}
				dispatchNote = "dispatched_to_master"
			}
		}
		rec.AssigneeKind = issueAssigneeMaster
		rec.AssigneeMasterID = masterID
		rec.AssigneePoolID = ""
		rec.AssigneeRoleID = ""
		rec.Status = issueStatusInProgress
		rec.DispatchedAt = &now
		rec.UpdatedAt = now
		rec.Comments = appendIssueComment(rec.Comments, "system", fmt.Sprintf("Assigned to Project Master (%s).", cmp.Or(projSummary.MasterName, short(masterID))), now)
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			return rec, "", err
		}
		return rec, dispatchNote, nil
	}

	// assigneeKind == issueAssigneePool or issueAssigneeRole (Multica / Role fast path).
	var resolvedRole *agentRoleRecord
	if assigneeKind == issueAssigneeRole {
		r, ok := s.resolveAgentRole(ctx, proj.ID, roleID)
		if !ok {
			return rec, "", fmt.Errorf("agent role %q is not available in project %q", roleID, proj.Name)
		}
		resolvedRole = &r
	}

	rolePool := ""
	if resolvedRole != nil {
		rolePool = strings.TrimSpace(resolvedRole.PoolID)
	}
	chosenPool := cmp.Or(strings.TrimSpace(poolID), rolePool, strings.TrimSpace(proj.DefaultPoolID))
	var poolRes *proto.ExecutionPoolResolveResult
	if chosenPool != "" {
		res, rerr := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
			Pool:          chosenPool,
			StickyMachine: proj.MachineID,
		}, s.lang(ctx))
		if rerr != nil {
			return rec, "", fmt.Errorf("resolve execution pool %q: %w", chosenPool, rerr)
		}
		poolRes = &res
	}

	targetMachine := strings.TrimSpace(proj.MachineID)
	if poolRes != nil && strings.TrimSpace(poolRes.Machine) != "" {
		targetMachine = strings.TrimSpace(poolRes.Machine)
	}
	if targetMachine == "" {
		targetMachine = strings.TrimSpace(s.settings(ctx).MachineID)
	}

	cwd := ""
	for _, f := range proj.Folders {
		clean := strings.TrimSpace(f)
		if clean != "" && !strings.ContainsAny(clean, "*?[") {
			cwd = clean
			break
		}
	}

	brief := formatIssueBrief(projSummary, td, rec)
	if resolvedRole != nil {
		brief += formatRoleInjectionBlock(*resolvedRole)
	}
	brief += "\nWork directly on this Issue and summarize your changes/verification when ready for review."
	dispatchNote := "assigned_pool"
	if resolvedRole != nil {
		dispatchNote = "assigned_role"
	}
	if targetMachine != "" {
		if m, found := s.device(ctx, targetMachine); found && (m.Reachable || m.Online) {
			params := map[string]any{
				"tab_name": cmp.Or(strings.TrimSpace(td.Title), td.ID),
				"prompt":   brief,
			}
			if cwd != "" {
				params["cwd"] = cwd
			}
			if poolRes != nil {
				if poolRes.Launcher != "" {
					params["launcher"] = poolRes.Launcher
				}
				if poolRes.Spec.Model != "" {
					params["model"] = poolRes.Spec.Model
				}
				if poolRes.Spec.Effort != "" {
					params["effort"] = poolRes.Spec.Effort
				}
				if poolRes.PermissionMode != "" {
					params["permission_mode"] = poolRes.PermissionMode
				}
			}
			if resolvedRole != nil && resolvedRole.WorkspaceMode == roleWorkspaceSharedRO {
				params["permission_mode"] = "plan"
			}
			var started struct {
				Session proto.Session `json:"session"`
			}
			if err := s.call(ctx, m.ID, DeviceSessionStart, params, &started); err != nil {
				return rec, "", fmt.Errorf("failed to start agent on %s: %w", m.ID, err)
			}
			if started.Session.SessionID != "" {
				_ = s.linkTodoAgent(ctx, td.ID, m.ID, started.Session.SessionID, cmp.Or(started.Session.Title, td.Title), cmp.Or(started.Session.Cwd, cwd), started.Session.Agent)
			}
			if resolvedRole != nil {
				dispatchNote = "started_role_run"
			} else {
				dispatchNote = "started_pool_run"
			}
		}
	}

	rec.AssigneeKind = assigneeKind
	rec.AssigneePoolID = chosenPool
	rec.AssigneeMasterID = ""
	if resolvedRole != nil {
		rec.AssigneeRoleID = resolvedRole.ID
	} else {
		rec.AssigneeRoleID = ""
	}
	rec.Status = issueStatusInProgress
	rec.DispatchedAt = &now
	rec.UpdatedAt = now
	if resolvedRole != nil {
		rec.Comments = appendIssueComment(rec.Comments, "system", fmt.Sprintf("Assigned to Role @%s (%s).", resolvedRole.Name, resolvedRole.Scope), now)
	} else {
		poolLabel := cmp.Or(chosenPool, "default agent")
		rec.Comments = appendIssueComment(rec.Comments, "system", fmt.Sprintf("Assigned to Execution Pool (%s).", poolLabel), now)
	}
	if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
		return rec, "", err
	}
	return rec, dispatchNote, nil
}

func appendIssueComment(list []projectIssueComment, author, body string, at time.Time) []projectIssueComment {
	body = strings.TrimSpace(body)
	if body == "" {
		return list
	}
	out := append(slices.Clone(list), projectIssueComment{
		ID:        "cmt_" + randomHex(6),
		Author:    cmp.Or(strings.TrimSpace(author), "owner"),
		Body:      body,
		CreatedAt: at,
	})
	if len(out) > maxProjectIssueComments {
		out = out[len(out)-maxProjectIssueComments:]
	}
	return out
}

func (s *Service) moveSessionToProject(ctx context.Context, mid, sid, targetProjectID string, rememberFolder bool) (RoutingProject, bool, error) {
	mid = strings.TrimSpace(mid)
	sid = strings.TrimSpace(sid)
	if mid == "" || sid == "" {
		return RoutingProject{}, false, errors.New("machine_id and session_id are required")
	}
	cfg := s.sessionRoutingConfig(ctx)
	target, ok := s.findRoutingProject(cfg, targetProjectID)
	if !ok {
		return RoutingProject{}, false, fmt.Errorf("target project %q not found", targetProjectID)
	}

	// Find session metadata from machine session list / live sessions.
	sess, _ := s.lookupSessionMeta(ctx, mid, sid)
	cwd := strings.TrimSpace(sess.Cwd)

	// Update owner_filing (assistant.direction_sessions) when target has a Master, or clear when moving to General without Master.
	if target.MasterID != "" {
		if st := s.store(); st != nil {
			records := map[string]directionFiling{}
			_, _ = st.Setting(ctx, directionSessionsKey, &records)
			records[mid+"/"+sid] = directionFiling{
				Direction: target.MasterID,
				By:        directionByUser,
				At:        time.Now().UTC(),
				Title:     cmp.Or(strings.TrimSpace(sess.Title), short(sid)),
				Parent:    sess.ParentSessionID,
			}
			if err := st.PutSetting(ctx, directionSessionsKey, records); err != nil {
				s.logf("project move %s/%s -> %s: put direction_sessions: %v", mid, sid, target.ID, err)
			} else {
				s.directionFilings.mu.Lock()
				s.directionFilings.loaded = false
				s.directionFilings.mu.Unlock()
			}
		}
	} else if target.ID == projectFolderGeneralID {
		_ = s.dropDirectionSession(ctx, mid, sid)
	}

	ruleAdded := false
	if rememberFolder && cwd != "" && target.ID != projectFolderGeneralID {
		for i := range cfg.Projects {
			if cfg.Projects[i].ID == target.ID {
				if !slices.Contains(cfg.Projects[i].Folders, cwd) {
					cfg.Projects[i].Folders = append(cfg.Projects[i].Folders, cwd)
					if !cfg.Enabled {
						cfg.Enabled = true
					}
					if _, err := s.SetSessionRoutingConfig(ctx, cfg); err != nil {
						return target, false, err
					}
					target = cfg.Projects[i]
					ruleAdded = true
				}
				break
			}
		}
	}

	return target, ruleAdded, nil
}

func (s *Service) projectWorkspaceRoutes() {
	// GET /api/v1/projects — list all top-level Project folders + General catch-all + global Needs You summary.
	s.handle("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		folders, _, needsYou, _, _, nodePools := s.buildProjectFoldersAndIssues(ctx)
		if needsYou == nil {
			needsYou = []projectIssueView{}
		}
		apierr.WriteJSON(w, map[string]any{
			"projects":     folders,
			"needs_you":    needsYou,
			"node_pools":   nodePools,
			"can_write":    fullRole(r),
			"generated_at": time.Now().UTC(),
		})
	})

	// GET /api/v1/projects/{id}/workspace — full workspace payload for one Project folder.
	s.handle("GET /api/v1/projects/{id}/workspace", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		pid := normalizeProjectID(r.PathValue("id"))
		folders, issuesByProject, _, routedSessions, routines, nodePools := s.buildProjectFoldersAndIssues(ctx)

		var current *projectFolderSummary
		for i := range folders {
			if folders[i].ID == pid {
				cp := folders[i]
				current = &cp
				break
			}
		}
		if current == nil {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("project %q not found", pid))
			return
		}

		issues := issuesByProject[pid]
		if issues == nil {
			issues = []projectIssueView{}
		}
		// Index active linked sessions -> issue so Sessions tab shows which sessions already belong to an Issue.
		sessionToIssue := map[[2]string]projectIssueView{}
		for _, iv := range issues {
			for _, run := range iv.Runs {
				if run.Active {
					sessionToIssue[[2]string{run.MachineID, run.SessionID}] = iv
				}
			}
		}

		var projSessions []projectSessionRowView
		for _, row := range routedSessions {
			belongs := false
			if pid == projectFolderGeneralID {
				belongs = row.ProjectID == "" || row.IsGeneralMaster || row.ProjectID == projectFolderGeneralID
			} else {
				belongs = row.ProjectID == pid || (current.MasterID != "" && row.DirectionID == current.MasterID)
			}
			if !belongs {
				continue
			}
			sv := projectSessionRowView{routedSessionRow: row}
			if iv, ok := sessionToIssue[[2]string{row.MachineID, row.SessionID}]; ok {
				sv.IssueID = iv.ID
				sv.IssueTitle = iv.Title
			}
			projSessions = append(projSessions, sv)
		}
		if projSessions == nil {
			projSessions = []projectSessionRowView{}
		}

		var projRoutines []routedRoutineRow
		for _, rt := range routines {
			if pid == projectFolderGeneralID {
				if rt.ProjectID == "" || rt.IsGeneralMaster || rt.ProjectID == projectFolderGeneralID {
					projRoutines = append(projRoutines, rt)
				}
			} else if rt.ProjectID == pid || (current.MasterID != "" && rt.DirectionID == current.MasterID) {
				projRoutines = append(projRoutines, rt)
			}
		}
		if projRoutines == nil {
			projRoutines = []routedRoutineRow{}
		}

		_, _, effectiveRoles := s.visibleRolesForProject(ctx, pid)
		apierr.WriteJSON(w, projectWorkspaceResponse{
			Project:     *current,
			Projects:    folders,
			Issues:      issues,
			Sessions:    projSessions,
			Routines:    projRoutines,
			NodePools:   nodePools,
			Roles:       effectiveRoles,
			CanWrite:    fullRole(r),
			GeneratedAt: time.Now().UTC(),
		})
	})

	// POST /api/v1/projects/{id}/issues — create an explicit owner-initiated Issue inside a Project folder.
	s.handle("POST /api/v1/projects/{id}/issues", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may create project issues"))
			return
		}
		ctx := r.Context()
		pid := normalizeProjectID(r.PathValue("id"))
		cfg := s.sessionRoutingConfig(ctx)
		proj, ok := s.findRoutingProject(cfg, pid)
		if !ok {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("project %q not found", pid))
			return
		}
		var req struct {
			Title        string   `json:"title"`
			Notes        string   `json:"notes"`
			DoneWhen     []string `json:"done_when"`
			AssigneeKind string   `json:"assignee_kind"` // none | pool | master | role
			PoolID       string   `json:"pool_id"`
			RoleID       string   `json:"role_id"`
		}
		if err := decodeBody(w, r, &req, 64<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("issue title is required"))
			return
		}
		assigneeKind := cmp.Or(strings.TrimSpace(req.AssigneeKind), issueAssigneeNone)
		if !validAssigneeKind(assigneeKind) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid assignee_kind %q", assigneeKind))
			return
		}

		var doneWhen []string
		for _, item := range req.DoneWhen {
			if s := strings.TrimSpace(item); s != "" {
				doneWhen = append(doneWhen, s)
			}
		}

		now := time.Now().UTC()
		td, err := s.insertTodo(ctx, db.TodoRow{
			ID:          "todo_" + randomHex(8),
			Title:       title,
			Notes:       strings.TrimSpace(req.Notes),
			CreatedAt:   now,
			UpdatedAt:   now,
			Project:     proj.ID,
			DirectionID: proj.MasterID,
		})
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}

		rec := projectIssueRecord{
			TodoID:       td.ID,
			ProjectID:    proj.ID,
			Status:       issueStatusBacklog,
			AssigneeKind: issueAssigneeNone,
			DoneWhen:     doneWhen,
			Origin:       "manual",
			UpdatedAt:    now,
		}
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}

		dispatchNote := "created"
		if assigneeKind != issueAssigneeNone {
			updatedRec, note, derr := s.dispatchProjectIssue(ctx, proj.ID, td.ID, assigneeKind, req.PoolID, req.RoleID)
			if derr != nil {
				// Issue is still created in Backlog; return warning rather than losing user input.
				dispatchNote = "dispatch_failed: " + derr.Error()
			} else {
				rec = updatedRec
				dispatchNote = note
			}
		}

		_, issuesByProject, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
		var created *projectIssueView
		for _, iv := range issuesByProject[proj.ID] {
			if iv.ID == td.ID {
				cp := iv
				created = &cp
				break
			}
		}
		apierr.WriteJSON(w, map[string]any{
			"issue":    created,
			"dispatch": dispatchNote,
		})
	})

	// PATCH /api/v1/projects/{id}/issues/{issue_id} — update title, notes, status, done_when, or move project.
	s.handle("PATCH /api/v1/projects/{id}/issues/{issue_id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may update project issues"))
			return
		}
		ctx := r.Context()
		issueID := strings.TrimSpace(r.PathValue("issue_id"))
		td, ok, err := s.todo(ctx, issueID)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("issue %q not found", issueID))
			return
		}
		all := s.projectIssuesMap(ctx)
		rec, exists := all[issueID]
		if !exists {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("issue %q is not registered in project workspace", issueID))
			return
		}

		var req struct {
			Title     *string   `json:"title"`
			Notes     *string   `json:"notes"`
			Status    *string   `json:"status"`
			ProjectID *string   `json:"project_id"`
			DoneWhen  *[]string `json:"done_when"`
		}
		if err := decodeBody(w, r, &req, 64<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}

		now := time.Now().UTC()
		edit := db.TodoEdit{}
		needTodoEdit := false
		if req.Title != nil {
			t := strings.TrimSpace(*req.Title)
			if t == "" {
				apierr.Write(w, http.StatusBadRequest, errors.New("title cannot be empty"))
				return
			}
			edit.Title = &t
			needTodoEdit = true
		}
		if req.Notes != nil {
			n := strings.TrimSpace(*req.Notes)
			edit.Notes = &n
			needTodoEdit = true
		}
		if req.ProjectID != nil {
			targetPID := normalizeProjectID(*req.ProjectID)
			cfg := s.sessionRoutingConfig(ctx)
			if _, found := s.findRoutingProject(cfg, targetPID); !found {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("target project %q not found", targetPID))
				return
			}
			rec.ProjectID = targetPID
			edit.Project = &targetPID
			needTodoEdit = true
		}
		if req.DoneWhen != nil {
			var cleaned []string
			for _, item := range *req.DoneWhen {
				if s := strings.TrimSpace(item); s != "" {
					cleaned = append(cleaned, s)
				}
			}
			rec.DoneWhen = cleaned
		}
		if req.Status != nil {
			st := strings.TrimSpace(*req.Status)
			if !validIssueStatus(st) {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid status %q", st))
				return
			}
			rec.Status = st
			if st == issueStatusDone && td.DoneAt == nil {
				done := true
				edit.Done = &done
				needTodoEdit = true
			} else if st != issueStatusDone && td.DoneAt != nil {
				done := false
				edit.Done = &done
				needTodoEdit = true
			}
		}

		if needTodoEdit {
			if ts, ok := s.store().(todoStore); ok && ts != nil {
				row, uerr := ts.EditTodo(ctx, issueID, edit, now)
				if uerr != nil {
					apierr.Write(w, http.StatusServiceUnavailable, uerr)
					return
				}
				if row != nil {
					s.applyTodoRow(ctx, issueID, *row, nil)
					s.todosChanged(ctx)
				}
			} else {
				// In-memory store fallback when running without Postgres.
				s.todos.mu.Lock()
				if cur, ok := s.todos.todos[issueID]; ok {
					if edit.Title != nil {
						cur.Title = *edit.Title
					}
					if edit.Notes != nil {
						cur.Notes = *edit.Notes
					}
					if edit.Project != nil {
						cur.Project = *edit.Project
					}
					if edit.Done != nil {
						if *edit.Done {
							t := now
							cur.DoneAt = &t
						} else {
							cur.DoneAt = nil
						}
					}
					cur.UpdatedAt = now
				}
				s.todos.mu.Unlock()
				s.todosChanged(ctx)
			}
		}

		rec.UpdatedAt = now
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}

		_, issuesByProject, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
		var updated *projectIssueView
		for _, iv := range issuesByProject[rec.ProjectID] {
			if iv.ID == issueID {
				cp := iv
				updated = &cp
				break
			}
		}
		apierr.WriteJSON(w, map[string]any{"issue": updated})
	})

	// DELETE /api/v1/projects/{id}/issues/{issue_id} — remove an Issue.
	s.handle("DELETE /api/v1/projects/{id}/issues/{issue_id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may delete project issues"))
			return
		}
		ctx := r.Context()
		issueID := strings.TrimSpace(r.PathValue("issue_id"))
		if err := s.deleteProjectIssueRecord(ctx, issueID); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		_ = s.removeTodo(ctx, issueID)
		apierr.WriteJSON(w, map[string]any{"deleted": true, "id": issueID})
	})

	// POST /api/v1/projects/{id}/issues/{issue_id}/assign — dual-track assignment (master | pool | none).
	s.handle("POST /api/v1/projects/{id}/issues/{issue_id}/assign", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may assign project issues"))
			return
		}
		ctx := r.Context()
		pid := normalizeProjectID(r.PathValue("id"))
		issueID := strings.TrimSpace(r.PathValue("issue_id"))
		var req struct {
			AssigneeKind string `json:"assignee_kind"`
			PoolID       string `json:"pool_id"`
			RoleID       string `json:"role_id"`
		}
		if err := decodeBody(w, r, &req, 16<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		rec, note, err := s.dispatchProjectIssue(ctx, pid, issueID, req.AssigneeKind, req.PoolID, req.RoleID)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		_, issuesByProject, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
		var updated *projectIssueView
		for _, iv := range issuesByProject[rec.ProjectID] {
			if iv.ID == issueID {
				cp := iv
				updated = &cp
				break
			}
		}
		apierr.WriteJSON(w, map[string]any{
			"issue":    updated,
			"dispatch": note,
		})
	})

	// POST /api/v1/projects/{id}/issues/{issue_id}/comment — send follow-up/answer from the Issue detail bar.
	s.handle("POST /api/v1/projects/{id}/issues/{issue_id}/comment", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may comment on project issues"))
			return
		}
		ctx := r.Context()
		issueID := strings.TrimSpace(r.PathValue("issue_id"))
		td, ok, err := s.todo(ctx, issueID)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("issue %q not found", issueID))
			return
		}
		all := s.projectIssuesMap(ctx)
		rec, exists := all[issueID]
		if !exists {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("issue %q is not registered in project workspace", issueID))
			return
		}
		var req struct {
			Body string `json:"body"`
		}
		if err := decodeBody(w, r, &req, 32<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		body := strings.TrimSpace(req.Body)
		if body == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("comment body is required"))
			return
		}

		now := time.Now().UTC()
		rec.Comments = appendIssueComment(rec.Comments, "owner", body, now)
		if rec.Status == issueStatusNeedsYou {
			rec.Status = issueStatusInProgress
		}
		rec.UpdatedAt = now
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}

		delivered := "recorded"
		// Forward to active run if assigned to pool/agent, otherwise to assigned Project Master.
		if rec.AssigneeKind == issueAssigneeMaster && rec.AssigneeMasterID != "" {
			cfg := s.sessionRoutingConfig(ctx)
			proj, _ := s.findRoutingProject(cfg, rec.ProjectID)
			machineID := cmp.Or(s.conversationMachine(ctx, rec.AssigneeMasterID, cmp.Or(proj.MachineID, s.settings(ctx).MachineID)), proj.MachineID)
			if machineID != "" {
				if m, found := s.device(ctx, machineID); found && (m.Reachable || m.Online) {
					msg := fmt.Sprintf("[Issue %s · %s] Owner update:\n%s", td.ID, td.Title, body)
					if err := s.call(ctx, m.ID, DeviceAssistantSend, map[string]any{
						"session_id": rec.AssigneeMasterID,
						"text":       msg,
					}, nil); err == nil {
						delivered = "sent_to_master"
					}
				}
			}
		} else {
			for i := len(td.Agents) - 1; i >= 0; i-- {
				a := td.Agents[i]
				if a.ReleasedAt == nil && a.DismissedAt == nil {
					if m, found := s.device(ctx, a.MachineID); found && (m.Reachable || m.Online) {
						if err := s.call(ctx, m.ID, DeviceSessionSend, map[string]any{
							"session_id": a.SessionID,
							"text":       body,
						}, nil); err == nil {
							delivered = "sent_to_run"
						}
					}
					break
				}
			}
		}

		_, issuesByProject, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
		var updated *projectIssueView
		for _, iv := range issuesByProject[rec.ProjectID] {
			if iv.ID == issueID {
				cp := iv
				updated = &cp
				break
			}
		}
		apierr.WriteJSON(w, map[string]any{
			"issue":     updated,
			"delivered": delivered,
		})
	})

	// POST /api/v1/projects/{id}/sessions/{mid}/{sid}/move — file a session into another Project folder, optionally saving its cwd as a static folder mapping.
	s.handle("POST /api/v1/projects/{id}/sessions/{mid}/{sid}/move", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may move sessions between projects"))
			return
		}
		ctx := r.Context()
		mid := strings.TrimSpace(r.PathValue("mid"))
		sid := strings.TrimSpace(r.PathValue("sid"))
		var req struct {
			TargetProjectID string `json:"target_project_id"`
			RememberFolder  bool   `json:"remember_folder"`
		}
		if err := decodeBody(w, r, &req, 16<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		target, ruleAdded, err := s.moveSessionToProject(ctx, mid, sid, req.TargetProjectID, req.RememberFolder)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{
			"moved":      true,
			"project_id": target.ID,
			"rule_added": ruleAdded,
		})
	})

	// POST /api/v1/projects/{id}/sessions/{mid}/{sid}/promote — explicitly promote a standalone session into a Project Issue.
	s.handle("POST /api/v1/projects/{id}/sessions/{mid}/{sid}/promote", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may promote sessions to issues"))
			return
		}
		ctx := r.Context()
		pid := normalizeProjectID(r.PathValue("id"))
		mid := strings.TrimSpace(r.PathValue("mid"))
		sid := strings.TrimSpace(r.PathValue("sid"))
		cfg := s.sessionRoutingConfig(ctx)
		proj, ok := s.findRoutingProject(cfg, pid)
		if !ok {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("project %q not found", pid))
			return
		}
		var req struct {
			Title string `json:"title"`
			Notes string `json:"notes"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeBody(w, r, &req, 32<<10); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}

		// Look up live session metadata if present.
		sess, _ := s.lookupSessionMeta(ctx, mid, sid)
		title := cmp.Or(strings.TrimSpace(req.Title), strings.TrimSpace(sess.Title), short(sid))
		now := time.Now().UTC()
		td, err := s.insertTodo(ctx, db.TodoRow{
			ID:          "todo_" + randomHex(8),
			Title:       title,
			Notes:       strings.TrimSpace(req.Notes),
			CreatedAt:   now,
			UpdatedAt:   now,
			Project:     proj.ID,
			DirectionID: proj.MasterID,
		})
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		_ = s.linkTodoAgent(ctx, td.ID, mid, sid, cmp.Or(sess.Title, title), sess.Cwd, sess.Agent)

		rec := projectIssueRecord{
			TodoID:       td.ID,
			ProjectID:    proj.ID,
			Status:       issueStatusInProgress,
			AssigneeKind: issueAssigneePool,
			Origin:       "promoted",
			Comments:     appendIssueComment(nil, "system", fmt.Sprintf("Promoted from session %s/%s.", mid, short(sid)), now),
			UpdatedAt:    now,
		}
		if err := s.upsertProjectIssueRecord(ctx, rec); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}

		_, issuesByProject, _, _, _, _ := s.buildProjectFoldersAndIssues(ctx)
		var promoted *projectIssueView
		for _, iv := range issuesByProject[proj.ID] {
			if iv.ID == td.ID {
				cp := iv
				promoted = &cp
				break
			}
		}
		apierr.WriteJSON(w, map[string]any{"issue": promoted})
	})
}
