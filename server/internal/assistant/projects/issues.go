package projects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleswire"
)

const (
	issueSetting   = "assistant.project_issues"
	unfiledProject = "general"

	backlog    string = "backlog"
	inProgress string = "in_progress"
	needsYou   string = "needs_you"
	inReview   string = "in_review"
	done       string = "done"

	noAssignee string = "none"
	master     string = "master"
	pool       string = "pool"
	role       string = "role"
	agent      string = "agent"
)

// IssueTodo is the project's read adapter for core's canonical to-do projection.
type IssueTodo struct {
	id, title, notes, stage, prURL, itemType string
	progress                                 string
	personalExplicit                         bool
	effectiveProject                         assistantwire.ProjectID
	section                                  assistantwire.TodoBoardSectionKey
	quiet                                    bool
	doneAt                                   *time.Time
	createdAt, updatedAt                     time.Time
	runs                                     []issueRun
	doneWhen                                 []string
}

// NewIssueTodo adapts the existing read fields and governed runs for the workspace.
func NewIssueTodo(row db.TodoRow, effective assistantwire.ProjectID, section assistantwire.TodoBoardSectionKey,
	stage, prURL string, runs []db.TodoAgentRow, doneWhen []string, itemType string) IssueTodo {
	t := IssueTodo{id: row.ID, title: row.Title, notes: row.Notes, itemType: itemType,
		personalExplicit: row.ItemType == db.ItemTypePersonal, effectiveProject: effective,
		section: section, quiet: row.Quiet, doneAt: row.DoneAt, createdAt: row.CreatedAt, updatedAt: row.UpdatedAt,
		stage: stage, prURL: prURL, doneWhen: doneWhen}
	for _, run := range runs {
		if run.DismissedAt == nil {
			t.runs = append(t.runs, issueRun{MachineID: run.MachineID, SessionID: run.SessionID, Title: run.Title,
				Cwd: run.Cwd, Agent: run.Agent, StartError: run.StartError, LinkedAt: run.LinkedAt, Active: run.ReleasedAt == nil, ReleasedAt: run.ReleasedAt})
		}
	}
	return t
}

// WithProgress returns t carrying its latest progress line (a wait reason or an outcome), for the board's summary.
func (t IssueTodo) WithProgress(progress string) IssueTodo {
	t.progress = progress
	return t
}

type issueRun struct {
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

type IssueHost interface {
	IssueTodos(context.Context) ([]IssueTodo, error)
	CreateIssueTodo(context.Context, db.TodoRow) error
	EditIssueTodo(context.Context, string, db.TodoEdit) error
	RemoveIssueTodo(context.Context, string) error
	BindIssueTodo(context.Context, string, db.TodoAgentRow) error
	SessionTreeSpawnChild(context.Context, proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error)
}

type issueComment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type projectIssueRecord struct {
	TodoID           string         `json:"todo_id"`
	ProjectID        string         `json:"project_id"`
	AssigneeKind     string         `json:"assignee_kind"`
	AssigneePoolID   string         `json:"assignee_pool_id,omitempty"`
	AssigneeMasterID string         `json:"assignee_master_id,omitempty"`
	AssigneeRoleID   string         `json:"assignee_role_id,omitempty"`
	DoneWhen         []string       `json:"done_when"`
	Origin           string         `json:"origin"`
	Comments         []issueComment `json:"comments,omitempty"`
	DispatchedAt     *time.Time     `json:"dispatched_at,omitempty"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Delivery         *issueDelivery `json:"delivery,omitempty"`
}

type issueBook struct {
	// Mutations share a stopgap settings document. Durable reads only see committed snapshots.
	write   sync.Mutex
	memory  sync.RWMutex
	records map[string]projectIssueRecord
}

func (c *Component) readIssueRecords(ctx context.Context) (map[string]projectIssueRecord, error) {
	if st := c.host.Store(); st != nil {
		var records map[string]projectIssueRecord
		_, err := st.Setting(ctx, issueSetting, &records)
		if records == nil {
			records = make(map[string]projectIssueRecord)
		}
		return records, err
	}
	c.issues.memory.RLock()
	defer c.issues.memory.RUnlock()
	out := make(map[string]projectIssueRecord, len(c.issues.records))
	maps.Copy(out, c.issues.records)
	return out, nil
}

// LegacyIssueOverlays lists existing overlays that predate explicit task classification.
func (c *Component) LegacyIssueOverlays(ctx context.Context) (map[string]bool, error) {
	records, err := c.readIssueRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(records))
	for id := range records {
		out[id] = true
	}
	return out, nil
}

func (c *Component) saveIssueRecords(ctx context.Context, records map[string]projectIssueRecord) error {
	if st := c.host.Store(); st != nil {
		return st.PutSetting(ctx, issueSetting, records)
	}
	c.issues.memory.Lock()
	c.issues.records = maps.Clone(records)
	c.issues.memory.Unlock()
	return nil
}

type issueCounts struct {
	Backlog    int `json:"backlog"`
	InProgress int `json:"in_progress"`
	NeedsYou   int `json:"needs_you"`
	InReview   int `json:"in_review"`
	Done       int `json:"done"`
	Open       int `json:"open"`
}

func (c *issueCounts) add(status string) {
	if status == done {
		c.Done++
		return
	}
	c.Open++
	switch status {
	case backlog:
		c.Backlog++
	case inProgress:
		c.InProgress++
	case needsYou:
		c.NeedsYou++
	case inReview:
		c.InReview++
	}
}

type projectFolder struct {
	routedProjectView
	IsGeneral           bool        `json:"is_general,omitempty"`
	IssueCounts         issueCounts `json:"issue_counts"`
	SessionCount        int         `json:"session_count"`
	DormantSessionCount int         `json:"dormant_session_count,omitempty"`
}

type projectIssue struct {
	ID               string         `json:"id"`
	ProjectID        string         `json:"project_id"`
	ProjectName      string         `json:"project_name,omitempty"`
	Title            string         `json:"title"`
	Notes            string         `json:"notes"`
	Status           string         `json:"status"`
	AssigneeKind     string         `json:"assignee_kind"`
	AssigneePoolID   string         `json:"assignee_pool_id,omitempty"`
	AssigneePoolName string         `json:"assignee_pool_name,omitempty"`
	AssigneeMasterID string         `json:"assignee_master_id,omitempty"`
	AssigneeRoleID   string         `json:"assignee_role_id,omitempty"`
	AssigneeRoleName string         `json:"assignee_role_name,omitempty"`
	DoneWhen         []string       `json:"done_when,omitempty"`
	Origin           string         `json:"origin"`
	PRURL            string         `json:"pr_url,omitempty"`
	Stage            string         `json:"stage,omitempty"`
	Progress         string         `json:"progress,omitempty"`
	StreamID         string         `json:"stream_id,omitempty"`
	NeedsYou         bool           `json:"needs_you"`
	Runs             []issueRun     `json:"runs"`
	DormantRunCount  int            `json:"dormant_run_count,omitempty"`
	Comments         []issueComment `json:"comments"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	DoneAt           *time.Time     `json:"done_at,omitempty"`
	DispatchedAt     *time.Time     `json:"dispatched_at,omitempty"`
	DeliveryPending  bool           `json:"delivery_pending,omitempty"`
	// section is the to-do board section behind Status (backlog folds several).
	section assistantwire.TodoBoardSectionKey
}

type issueSession struct {
	routedSessionRow
	IssueID    string `json:"issue_id,omitempty"`
	IssueTitle string `json:"issue_title,omitempty"`
}

type issueRole struct {
	ID          roleswire.RoleID `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
}

type issueWorkspace struct {
	Projects    []projectFolder                   `json:"projects"`
	NodePools   []routedPoolSummary               `json:"node_pools"`
	CanWrite    bool                              `json:"can_write"`
	GeneratedAt time.Time                         `json:"generated_at"`
	Issues      map[string][]projectIssue         `json:"-"`
	Sessions    map[string][]issueSession         `json:"-"`
	Routines    map[string][]routedRoutineRow     `json:"-"`
	Roles       map[string][]roleswire.RoleRecord `json:"-"`
}

func issueState(t IssueTodo) string {
	switch t.section {
	case assistantwire.TodoBoardSectionKeyDone, assistantwire.TodoBoardSectionKeyCancelled:
		return done
	case assistantwire.TodoBoardSectionKeyNeedsYou:
		return needsYou
	case assistantwire.TodoBoardSectionKeyPendingReview:
		return inReview
	case assistantwire.TodoBoardSectionKeyInProgress, assistantwire.TodoBoardSectionKeyWaiting:
		return inProgress
	default:
		return backlog
	}
}

func issuePlacement(t IssueTodo, record projectIssueRecord, known map[string]int) (string, bool) {
	// An explicit personal classification wins even if a legacy attachment or overlay exists.
	if t.personalExplicit || t.itemType == db.ItemTypePersonal && record.TodoID == "" {
		return "", false
	}
	pid := string(t.effectiveProject)
	if _, ok := known[pid]; ok {
		return pid, true
	}
	if record.TodoID == "" {
		return "", false
	}
	// Pre-port records may only have the routing ledger's attachment.
	if _, ok := known[record.ProjectID]; ok {
		return record.ProjectID, true
	}
	return unfiledProject, true
}

func (c *Component) issueView(ctx context.Context, t IssueTodo, rec projectIssueRecord, folder projectFolder, pools []routedPoolSummary, roles []roleswire.RoleRecord) projectIssue {
	status := issueState(t)
	out := projectIssue{
		ID: t.id, ProjectID: folder.ID, ProjectName: folder.Name, Title: t.title, Notes: t.notes, Status: status,
		AssigneeKind: cmp.Or(rec.AssigneeKind, noAssignee), AssigneePoolID: rec.AssigneePoolID,
		AssigneeMasterID: rec.AssigneeMasterID, AssigneeRoleID: rec.AssigneeRoleID, Origin: cmp.Or(rec.Origin, "manual"),
		DoneWhen: rec.DoneWhen, Stage: t.stage, PRURL: t.prURL, Progress: t.progress, NeedsYou: status == needsYou && !t.quiet,
		Runs: append([]issueRun{}, t.runs...), Comments: append([]issueComment{}, rec.Comments...),
		CreatedAt: t.createdAt, UpdatedAt: t.updatedAt, DoneAt: t.doneAt, DispatchedAt: rec.DispatchedAt, DeliveryPending: rec.Delivery != nil && rec.DispatchedAt == nil,
		section: t.section,
	}
	if out.DoneWhen == nil {
		out.DoneWhen = t.doneWhen
	}
	if rec.UpdatedAt.After(out.UpdatedAt) {
		out.UpdatedAt = rec.UpdatedAt
	}
	for _, p := range pools {
		if p.ID == rec.AssigneePoolID {
			out.AssigneePoolName = p.Name
			break
		}
	}
	for _, role := range roles {
		if string(role.ID) == rec.AssigneeRoleID {
			out.AssigneeRoleName = role.Spec.Name
			break
		}
	}
	for i, run := range out.Runs {
		if session, ok := c.host.Session(ctx, run.MachineID, run.SessionID); ok {
			out.Runs[i].State = session.FoldedState()
		}
	}
	return out
}

// isDormantSessionState reports the folded session states that leave the default issue and project lists.
// "done" is not one of them: it means the session just finished its turn and is still there to talk to, so it
// stays listed (and never counts as dormant) until the session actually goes offline or is put away.
func isDormantSessionState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "offline", "completed", "canceled", "archived":
		return true
	}
	return false
}

func isDormantIssueRun(run issueRun) bool {
	return !run.Active || run.ReleasedAt != nil || isDormantSessionState(run.State)
}

func filterIssueWorkspaceDormant(ws issueWorkspace, includeDormant bool) issueWorkspace {
	out := ws
	out.Projects = slices.Clone(ws.Projects)
	out.Issues = make(map[string][]projectIssue, len(ws.Issues))
	out.Sessions = make(map[string][]issueSession, len(ws.Sessions))
	for pid, issues := range ws.Issues {
		filteredIssues := make([]projectIssue, len(issues))
		for i, iv := range issues {
			dormantRuns := 0
			activeRuns := make([]issueRun, 0, len(iv.Runs))
			for _, run := range iv.Runs {
				if isDormantIssueRun(run) {
					dormantRuns++
				} else {
					activeRuns = append(activeRuns, run)
				}
			}
			iv.DormantRunCount = dormantRuns
			if !includeDormant {
				iv.Runs = activeRuns
			}
			filteredIssues[i] = iv
		}
		out.Issues[pid] = filteredIssues
	}
	for i := range out.Projects {
		pid := out.Projects[i].ID
		rows := ws.Sessions[pid]
		activeRows := make([]issueSession, 0, len(rows))
		dormantSessions := 0
		for _, row := range rows {
			if isDormantSessionState(row.State) {
				dormantSessions++
			} else {
				activeRows = append(activeRows, row)
			}
		}
		out.Projects[i].DormantSessionCount = dormantSessions
		if !includeDormant {
			out.Sessions[pid] = activeRows
			out.Projects[i].SessionCount = len(activeRows)
		} else {
			out.Sessions[pid] = rows
		}
	}
	return out
}

func (c *Component) readIssueWorkspace(ctx context.Context, canWrite bool) (issueWorkspace, error) {
	records, err := c.readIssueRecords(ctx)
	if err != nil {
		return issueWorkspace{}, err
	}
	todos, err := c.host.IssueTodos(ctx)
	if err != nil {
		return issueWorkspace{}, err
	}
	ws, err := c.projectIssueWorkspace(ctx, canWrite, records, todos)
	if err != nil {
		return ws, err
	}
	// Stream memberships only annotate the Issues: a store that cannot read them leaves the workspace as it was.
	members, merr := c.streamStore().TodoProjectStreams(ctx)
	if merr != nil {
		c.host.Logf("project workspace: stream memberships: %v", merr)
		return ws, nil
	}
	for _, issues := range ws.Issues {
		for i := range issues {
			issues[i].StreamID = string(members[issues[i].ID])
		}
	}
	return ws, nil
}

func (c *Component) issueRoutingSnapshot(ctx context.Context) *SessionRoutingSnapshot {
	cfg := c.sessionRoutingConfig(ctx)
	cfg.treeProjects = true
	return c.routingSnapshot(ctx, cfg)
}

func (c *Component) projectIssueWorkspace(ctx context.Context, canWrite bool, records map[string]projectIssueRecord, todos []IssueTodo) (issueWorkspace, error) {
	snap := c.issueRoutingSnapshot(ctx)
	payload := c.routingPayload(ctx, snap, canWrite)
	pools, _ := payload["node_pools"].([]routedPoolSummary)
	projects, _ := payload["projects"].([]routedProjectView)
	routines, _ := payload["routines"].([]routedRoutineRow)
	general, _ := payload["general_master"].(routedGeneralMasterView)
	out := issueWorkspace{CanWrite: canWrite, GeneratedAt: time.Now().UTC(), NodePools: pools,
		Issues: make(map[string][]projectIssue), Sessions: make(map[string][]issueSession),
		Routines: make(map[string][]routedRoutineRow), Roles: make(map[string][]roleswire.RoleRecord)}
	out.Projects = append(out.Projects, projectFolder{IsGeneral: true, routedProjectView: routedProjectView{
		RoutingProject: RoutingProject{ID: unfiledProject, Name: i18n.T(c.host.Lang(ctx), "project-issues.unfiled"), Enabled: true, MasterID: general.ID},
		MasterStatus:   general.Status, MasterMachineID: general.MachineID, MasterName: general.Name, MasterError: general.Error,
	}})
	known := map[string]int{unfiledProject: 0}
	for _, p := range projects {
		if p.Derived || p.ID == unfiledProject {
			continue
		}
		known[p.ID] = len(out.Projects)
		out.Projects = append(out.Projects, projectFolder{routedProjectView: p})
	}
	roleClient := c.host.Roles()
	var err error
	sessionIssues := make(map[[2]string]projectIssue)
	for _, t := range todos {
		rec := records[t.id]
		pid, ok := issuePlacement(t, rec, known)
		if !ok {
			continue
		}
		if rec.AssigneeRoleID != "" && roleClient != nil && pid != unfiledProject {
			if _, loaded := out.Roles[pid]; !loaded {
				out.Roles[pid], err = roleClient.ListRolesByScope(ctx, projectRoleScope, roleswire.ScopeID(pid))
				if err != nil {
					return issueWorkspace{}, err
				}
			}
		}
		idx := known[pid]
		iv := c.issueView(ctx, t, rec, out.Projects[idx], pools, out.Roles[pid])
		out.Projects[idx].IssueCounts.add(iv.Status)
		out.Issues[pid] = append(out.Issues[pid], iv)
		for _, run := range iv.Runs {
			if run.Active {
				sessionIssues[[2]string{c.host.Canonical(run.MachineID), run.SessionID}] = iv
			}
		}
	}
	folderID := func(id string) string {
		if _, ok := known[id]; ok {
			return id
		}
		return unfiledProject
	}
	for _, row := range c.routedSessions(ctx, snap) {
		pid := folderID(row.ProjectID)
		iv := sessionIssues[[2]string{c.host.Canonical(row.MachineID), row.SessionID}]
		out.Sessions[pid] = append(out.Sessions[pid], issueSession{routedSessionRow: row, IssueID: iv.ID, IssueTitle: iv.Title})
		out.Projects[known[pid]].SessionCount++
	}
	for _, row := range routines {
		pid := folderID(row.ProjectID)
		out.Routines[pid] = append(out.Routines[pid], row)
	}
	for i := range out.Projects {
		folder := &out.Projects[i]
		folder.RoutineCount = len(out.Routines[folder.ID])
	}
	for _, list := range out.Issues {
		slices.SortFunc(list, compareIssues)
	}
	return out, nil
}

func compareIssues(a, b projectIssue) int {
	rank := func(status string) int {
		return slices.Index([]string{needsYou, inReview, inProgress, backlog, done}, status)
	}
	return cmp.Or(cmp.Compare(rank(a.Status), rank(b.Status)), b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
}

func (s issueWorkspace) folder(id string) (projectFolder, bool) {
	for _, f := range s.Projects {
		if f.ID == id {
			return f, true
		}
	}
	return projectFolder{}, false
}

var errIssueNotFound = i18n.Err("project-issues.not_found")

func (c *Component) issueInProject(ctx context.Context, projectID, id string, records map[string]projectIssueRecord) (IssueTodo, projectIssueRecord, projectFolder, error) {
	todos, err := c.host.IssueTodos(ctx)
	if err != nil {
		return IssueTodo{}, projectIssueRecord{}, projectFolder{}, err
	}
	ws, err := c.projectIssueWorkspace(ctx, true, records, todos)
	if err != nil {
		return IssueTodo{}, projectIssueRecord{}, projectFolder{}, err
	}
	folder, _ := ws.folder(projectID)
	for _, issue := range ws.Issues[projectID] {
		if issue.ID != id {
			continue
		}
		for _, t := range todos {
			if t.id == id {
				rec := records[id]
				rec.TodoID, rec.ProjectID = id, projectID
				return t, rec, folder, nil
			}
		}
	}
	return IssueTodo{}, projectIssueRecord{}, projectFolder{}, errIssueNotFound
}

func (c *Component) findIssue(ctx context.Context, id string) (projectIssue, error) {
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		return projectIssue{}, err
	}
	for _, issues := range ws.Issues {
		for _, issue := range issues {
			if issue.ID == id {
				return issue, nil
			}
		}
	}
	return projectIssue{}, errIssueNotFound
}

func appendIssueComment(list []issueComment, body string, at time.Time) []issueComment {
	list = append(slices.Clone(list), issueComment{ID: "cmt_" + randomHex(6), Author: "owner", Body: body, CreatedAt: at})
	if len(list) > 50 {
		return list[len(list)-50:]
	}
	return list
}

func issueAttachmentID(projectID string) string {
	if projectID == unfiledProject {
		return ""
	}
	return projectID
}

func (c *Component) checkIssueMove(ctx context.Context, t IssueTodo, target string) error {
	effective, err := TodoProjects(ctx, c, []IssueTodo{t}, func(row IssueTodo) (string, string, string) {
		return row.id, issueAttachmentID(target), ""
	})
	if err != nil {
		return err
	}
	if string(effective[t.id]) != issueAttachmentID(target) {
		return errIssueConflict
	}
	return nil
}

func (c *Component) issueSessionRow(ctx context.Context, ws issueWorkspace, projectID, mid, sid string) (issueSession, error) {
	for _, s := range ws.Sessions[projectID] {
		if c.host.Canonical(s.MachineID) == c.host.Canonical(mid) && s.SessionID == sid {
			return s, nil
		}
	}
	return issueSession{}, fmt.Errorf("%w: %s", errIssueNotFound, strings.TrimSpace(sid))
}

var (
	errIssueConflict = i18n.Err("project-issues.conflict")
	errIssueInput    = i18n.Err("project-issues.invalid_input")
	errIssueTarget   = i18n.Err("project-issues.unavailable")
)

func issueErrorIsInput(err error) bool {
	return errors.Is(err, errIssueInput) || errors.Is(err, errIssueTarget)
}
