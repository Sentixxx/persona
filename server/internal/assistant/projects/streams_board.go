package projects

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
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
	StreamID     assistantwire.ProjectStreamID  `json:"stream_id,omitempty"`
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

type boardGroup struct {
	// Stream is nil for the unfiled group: Issues under no stream, or under an archived one.
	Stream *assistantwire.ProjectStream `json:"stream"`
	Counts boardCounts                  `json:"counts"`
	Issues []boardIssue                 `json:"issues"`
	// DoneHidden is how many done Issues were left out past the done limit (the counts include them).
	DoneHidden int `json:"done_hidden,omitempty"`
}

type projectBoard struct {
	Project struct {
		ID                string `json:"id"`
		Name              string `json:"name"`
		MasterDirectionID string `json:"master_direction_id,omitempty"`
	} `json:"project"`
	Counts      boardCounts  `json:"counts"`
	Streams     []boardGroup `json:"streams"`
	Unfiled     boardGroup   `json:"unfiled"`
	GeneratedAt time.Time    `json:"generated_at"`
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

func newBoardIssue(iv projectIssue, stream assistantwire.ProjectStreamID) boardIssue {
	out := boardIssue{ID: iv.ID, Title: iv.Title, Lane: issueLane(iv), Status: iv.Status, StreamID: stream,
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

// projectBoard is the project → stream → Issue projection. Archived streams are left out (their Issues show as
// unfiled) unless includeArchived; each group keeps at most doneLimit done Issues, newest first.
func (c *Component) projectBoard(ctx context.Context, projectRef string, includeArchived bool, doneLimit int) (projectBoard, error) {
	p, streams, err := c.ListStreams(ctx, projectRef, includeArchived)
	if err != nil {
		return projectBoard{}, err
	}
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		return projectBoard{}, err
	}
	ws = filterIssueWorkspaceDormant(ws, false)
	members, err := c.streamStore().TodoProjectStreams(ctx)
	if err != nil {
		return projectBoard{}, err
	}
	var out projectBoard
	out.Project.ID, out.Project.Name, out.Project.MasterDirectionID = string(p.ID), p.Name, p.MasterDirectionID.String()
	out.GeneratedAt = time.Now().UTC()
	out.Unfiled.Issues = []boardIssue{}
	index := make(map[assistantwire.ProjectStreamID]int, len(streams))
	out.Streams = make([]boardGroup, 0, len(streams))
	for _, s := range streams {
		index[s.ID] = len(out.Streams)
		out.Streams = append(out.Streams, boardGroup{Stream: &s, Issues: []boardIssue{}})
	}
	for _, iv := range ws.Issues[string(p.ID)] {
		stream := members[iv.ID]
		group := &out.Unfiled
		if i, ok := index[stream]; ok {
			group = &out.Streams[i]
		}
		bi := newBoardIssue(iv, stream)
		group.Counts.add(bi.Lane)
		out.Counts.add(bi.Lane)
		group.Issues = append(group.Issues, bi)
	}
	trim := func(g *boardGroup) {
		var shown int
		g.Issues = slices.DeleteFunc(g.Issues, func(bi boardIssue) bool {
			if bi.Lane != assistantwire.ProjectIssueDone {
				return false
			}
			shown++
			return shown > doneLimit
		})
		g.DoneHidden = max(0, shown-doneLimit)
	}
	for i := range out.Streams {
		trim(&out.Streams[i])
	}
	trim(&out.Unfiled)
	return out, nil
}

func (c *Component) registerStreamRoutes(k seam.Kernel) {
	owner := func(pattern string, fn http.HandlerFunc) { k.Route(seam.NewRoute(pattern, c.projectOwner(k, fn))) }
	owner(assistantwire.RouteProjectStreamList, c.listStreamsRoute)
	owner(assistantwire.RouteProjectStreamCreate, c.createStreamRoute)
	owner(assistantwire.RouteProjectStreamUpdate, c.updateStreamRoute)
	owner(assistantwire.RouteProjectStreamArchive, c.archiveStreamRoute)
	owner(assistantwire.RouteProjectIssueStream, c.issueStreamRoute)
	owner(assistantwire.RouteProjectBoard, c.boardRoute)
	owner(assistantwire.RouteProjectIntakeSettingsGet, c.intakeSettingsGetRoute)
	owner(assistantwire.RouteProjectIntakeSettingsPut, c.intakeSettingsPutRoute)
}

func parseBoolParam(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	}
	return false, errStreamInput
}

func (c *Component) writeStreamError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errStreamNotFound), errors.Is(err, errIssueNotFound), errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, errStreamNotFound)
	case errors.Is(err, errStreamConflict), errors.Is(err, errStreamLimit), errors.Is(err, errStreamArchived),
		errors.Is(err, errStreamOtherProject):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, errStreamInput):
		apierr.Write(w, http.StatusBadRequest, errStreamInput)
	default:
		c.host.Logf("project streams: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, errIssueTarget)
	}
}

func (c *Component) listStreamsRoute(w http.ResponseWriter, r *http.Request) {
	archived, err := parseBoolParam(r.URL.Query().Get("include_archived"))
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	_, streams, err := c.ListStreams(r.Context(), r.PathValue("id"), archived)
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"streams": streams})
}

func (c *Component) createStreamRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		SortOrder   int    `json:"sort_order"`
	}
	if err := decodeOptionalBody(w, r, &in, 16<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	saved, err := c.CreateStream(r.Context(), r.PathValue("id"), in.Name, in.Description, in.SortOrder)
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"stream": saved})
}

func (c *Component) updateStreamRoute(w http.ResponseWriter, r *http.Request) {
	var in assistantwire.ProjectStreamPatch
	if err := decodeOptionalBody(w, r, &in, 16<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	c.writeStreamUpdate(w, r, in)
}

func (c *Component) archiveStreamRoute(w http.ResponseWriter, r *http.Request) {
	archived := assistantwire.ProjectStreamArchived
	c.writeStreamUpdate(w, r, assistantwire.ProjectStreamPatch{Status: &archived})
}

func (c *Component) writeStreamUpdate(w http.ResponseWriter, r *http.Request, patch assistantwire.ProjectStreamPatch) {
	saved, err := c.UpdateStream(r.Context(), r.PathValue("id"), assistantwire.ProjectStreamID(r.PathValue("stream_id")), patch)
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"stream": saved})
}

func (c *Component) issueStreamRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		StreamID assistantwire.ProjectStreamID `json:"stream_id"`
	}
	if err := decodeOptionalBody(w, r, &in, 4<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	ctx, pid, id := r.Context(), r.PathValue("id"), r.PathValue("issue_id")
	p, err := c.liveProject(ctx, pid)
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	project, err := c.issueProject(ctx, id)
	if err == nil && project != string(p.ID) {
		err = errIssueNotFound
	}
	if err == nil {
		err = c.SetIssueStream(ctx, id, in.StreamID)
	}
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"issue_id": id, "stream_id": strings.TrimSpace(string(in.StreamID))})
}

func (c *Component) boardRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	archived, err := parseBoolParam(q.Get("include_archived"))
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	limit := boardDoneLimit
	if raw := strings.TrimSpace(q.Get("done_limit")); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 0 || limit > boardDoneLimitUpper {
			c.writeStreamError(w, errStreamInput)
			return
		}
	}
	board, err := c.projectBoard(r.Context(), r.PathValue("id"), archived, limit)
	if err != nil {
		c.writeStreamError(w, err)
		return
	}
	apierr.WriteJSON(w, board)
}
