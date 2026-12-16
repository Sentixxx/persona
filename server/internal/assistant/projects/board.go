package projects

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	boardSummaryLimit   = 120
	boardAgentLabels    = 3
	boardDoneLimit      = 20
	boardDoneLimitUpper = 200
)

// issueLane folds the workspace's Issue states into the board's four; a question that can wait is still the owner's.
func issueLane(iv projectIssue) assistantwire.ProjectIssueLane {
	if iv.section == assistantwire.TodoBoardSectionKeyCanWait {
		return assistantwire.ProjectIssueNeedsUser
	}
	switch iv.Status {
	case done:
		return assistantwire.ProjectIssueDone
	case needsYou:
		return assistantwire.ProjectIssueNeedsUser
	case inProgress, inReview:
		return assistantwire.ProjectIssueInProgress
	default:
		return assistantwire.ProjectIssueIntake
	}
}

type boardCounts struct {
	Intake     int `json:"intake"`
	InProgress int `json:"in_progress"`
	NeedsUser  int `json:"needs_user"`
	Done       int `json:"done"`
	Open       int `json:"open"`
}

func (c *boardCounts) add(lane assistantwire.ProjectIssueLane) {
	switch lane {
	case assistantwire.ProjectIssueDone:
		c.Done++
		return
	case assistantwire.ProjectIssueNeedsUser:
		c.NeedsUser++
	case assistantwire.ProjectIssueInProgress:
		c.InProgress++
	default:
		c.Intake++
	}
	c.Open++
}

// boardAgents is an Issue's active Agents: dormant (released, offline or finished) runs are only counted apart.
type boardAgents struct {
	Count        int      `json:"count"`
	Labels       []string `json:"labels"`
	DormantCount int      `json:"dormant_count,omitempty"`
}

type boardIssue struct {
	ID           string                         `json:"id"`
	Title        string                         `json:"title"`
	Lane         assistantwire.ProjectIssueLane `json:"lane"`
	Status       string                         `json:"status"`
	Summary      string                         `json:"summary,omitempty"`
	Agents       boardAgents                    `json:"agents"`
	NeedsYou     bool                           `json:"needs_you"`
	AssigneeKind string                         `json:"assignee_kind"`
	Stage        string                         `json:"stage,omitempty"`
	PRURL        string                         `json:"pr_url,omitempty"`
	CreatedAt    time.Time                      `json:"created_at"`
	UpdatedAt    time.Time                      `json:"updated_at"`
	DoneAt       *time.Time                     `json:"done_at,omitempty"`
}

// projectBoard is a project's Issues in their unified states, straight under the project. Each Issue's Agent
// sessions are only counted and labelled here; the apps show them folded and fetch them on demand.
type projectBoard struct {
	Project struct {
		ID                string `json:"id"`
		Name              string `json:"name"`
		MasterDirectionID string `json:"master_direction_id,omitempty"`
	} `json:"project"`
	Counts boardCounts  `json:"counts"`
	Issues []boardIssue `json:"issues"`
	// DoneHidden is how many done Issues were left out past the done limit (the counts include them).
	DoneHidden  int       `json:"done_hidden,omitempty"`
	GeneratedAt time.Time `json:"generated_at"`
}

// oneLine is text's first non-blank line, at most limit runes.
func oneLine(text string, limit int) string {
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			if utf8.RuneCountInString(line) > limit {
				r := []rune(line)
				return string(r[:limit-1]) + "…"
			}
			return line
		}
	}
	return ""
}

// issueSummary is an Issue's latest progress in one line: the work's own report, then the owner's latest comment,
// then its stage, then its description.
func issueSummary(iv projectIssue) string {
	if s := oneLine(iv.Progress, boardSummaryLimit); s != "" {
		return s
	}
	if n := len(iv.Comments); n > 0 {
		if s := oneLine(iv.Comments[n-1].Body, boardSummaryLimit); s != "" {
			return s
		}
	}
	if iv.Stage != "" {
		return iv.Stage
	}
	return oneLine(iv.Notes, boardSummaryLimit)
}

func newBoardIssue(iv projectIssue) boardIssue {
	out := boardIssue{ID: iv.ID, Title: iv.Title, Lane: issueLane(iv), Status: iv.Status,
		Summary: issueSummary(iv), NeedsYou: iv.NeedsYou, AssigneeKind: iv.AssigneeKind, Stage: iv.Stage, PRURL: iv.PRURL,
		CreatedAt: iv.CreatedAt, UpdatedAt: iv.UpdatedAt, DoneAt: iv.DoneAt, Agents: boardAgents{Labels: []string{}}}
	for _, run := range iv.Runs {
		if isDormantIssueRun(run) {
			out.Agents.DormantCount++
			continue
		}
		out.Agents.Count++
		if len(out.Agents.Labels) < boardAgentLabels {
			out.Agents.Labels = append(out.Agents.Labels, cmp.Or(oneLine(run.Title, 40), run.Agent, run.SessionID))
		}
	}
	out.Agents.DormantCount += iv.DormantRunCount
	return out
}

// projectBoard is the project → Issue projection; it keeps at most doneLimit done Issues, newest first.
func (c *Component) projectBoard(ctx context.Context, projectRef string, doneLimit int) (projectBoard, error) {
	p, err := c.liveProject(ctx, projectRef)
	if err != nil {
		return projectBoard{}, err
	}
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		return projectBoard{}, err
	}
	ws = filterIssueWorkspaceDormant(ws, false)
	var out projectBoard
	out.Project.ID, out.Project.Name, out.Project.MasterDirectionID = string(p.ID), p.Name, p.MasterDirectionID.String()
	out.GeneratedAt = time.Now().UTC()
	out.Issues = []boardIssue{}
	var shown int
	for _, iv := range ws.Issues[string(p.ID)] {
		bi := newBoardIssue(iv)
		out.Counts.add(bi.Lane)
		if bi.Lane == assistantwire.ProjectIssueDone {
			if shown++; shown > doneLimit {
				continue
			}
		}
		out.Issues = append(out.Issues, bi)
	}
	out.DoneHidden = max(0, shown-doneLimit)
	return out, nil
}

// liveProject resolves a live project by its ID, name or manager direction ID.
func (c *Component) liveProject(ctx context.Context, ref string) (assistantwire.ProjectRecord, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return assistantwire.ProjectRecord{}, errIssueInput
	}
	if p, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(ref)); err == nil {
		if retiredProject(p) {
			return p, errIssueNotFound
		}
		return p, nil
	} else if !errors.Is(err, db.ErrProjectNotFound) {
		return p, err
	}
	list, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	for _, p := range list {
		if !retiredProject(p) && (p.MasterDirectionID.String() == ref || strings.EqualFold(strings.TrimSpace(p.Name), ref)) {
			return p, nil
		}
	}
	return assistantwire.ProjectRecord{}, errIssueNotFound
}

func (c *Component) registerBoardRoutes(k seam.Kernel) {
	owner := func(pattern string, fn http.HandlerFunc) { k.Route(seam.NewRoute(pattern, c.projectOwner(k, fn))) }
	owner(assistantwire.RouteProjectBoard, c.boardRoute)
	owner(assistantwire.RouteProjectIntakeSettingsGet, c.intakeSettingsGetRoute)
	owner(assistantwire.RouteProjectIntakeSettingsPut, c.intakeSettingsPutRoute)
}

func (c *Component) writeBoardError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errIssueNotFound), errors.Is(err, db.ErrProjectNotFound):
		apierr.Write(w, http.StatusNotFound, errIssueNotFound)
	case errors.Is(err, errIssueInput):
		apierr.Write(w, http.StatusBadRequest, errIssueInput)
	default:
		c.host.Logf("project board: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, errIssueTarget)
	}
}

func (c *Component) boardRoute(w http.ResponseWriter, r *http.Request) {
	limit := boardDoneLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("done_limit")); raw != "" {
		var err error
		if limit, err = strconv.Atoi(raw); err != nil || limit < 0 || limit > boardDoneLimitUpper {
			c.writeBoardError(w, errIssueInput)
			return
		}
	}
	board, err := c.projectBoard(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		c.writeBoardError(w, err)
		return
	}
	apierr.WriteJSON(w, board)
}
