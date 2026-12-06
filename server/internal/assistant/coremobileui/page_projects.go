package coremobileui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

const (
	actProjTab     = "proj.tab"
	actProjRefresh = "proj.refresh"
	actProjBack    = "proj.back"
	actProjOpen    = "proj.open:"
)

type projectManagerView struct {
	Name      string `json:"name"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
}

type projectSignalsView struct {
	Repos []string `json:"repos,omitempty"`
}

type projectRecordView struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Status      string              `json:"status"`
	DefaultPool string              `json:"default_pool,omitempty"`
	Signals     projectSignalsView  `json:"signals"`
	Manager     *projectManagerView `json:"manager,omitempty"`
}

type projectListResponse struct {
	Projects []projectRecordView `json:"projects"`
}

type projectAssignmentView struct {
	SubjectKind string `json:"subject_kind"`
	SubjectID   string `json:"subject_id"`
	ProjectID   string `json:"project_id"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
}

type projectAssignmentPage struct {
	Assignments []projectAssignmentView `json:"assignments"`
}

type projectsState struct {
	Tab       string `json:"tab,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

func normalizeProjectsTab(t string) string {
	if strings.TrimSpace(t) == "unsorted" {
		return "unsorted"
	}
	return "projects"
}

func (p *Provider) renderProjects(ctx context.Context, l bool, rawState string) (*wire.View, error) {
	var st projectsState
	decodeState(rawState, &st)
	st.Tab = normalizeProjectsTab(st.Tab)

	var listResp projectListResponse
	if err := p.doJSON(ctx, http.MethodGet, "/api/v1/projects", nil, nil, &listResp); err != nil {
		return nil, err
	}

	if st.ProjectID != "" {
		for _, proj := range listResp.Projects {
			if proj.ID == st.ProjectID {
				var members projectAssignmentPage
				_ = p.doJSON(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(proj.ID)+"/members", nil, nil, &members)
				return buildProjectDetailView(st, proj, members.Assignments, l), nil
			}
		}
		st.ProjectID = ""
	}

	if st.Tab == "unsorted" {
		var unsorted projectAssignmentPage
		if err := p.doJSON(ctx, http.MethodGet, "/api/v1/projects/unsorted", nil, nil, &unsorted); err != nil {
			return nil, err
		}
		return buildUnsortedProjectsView(st, listResp.Projects, unsorted.Assignments, l), nil
	}
	return buildProjectsListView(st, listResp.Projects, l), nil
}

func (p *Provider) actProjects(ctx context.Context, l bool, in wire.UIRequest) (extension.ActionResult, error) {
	var st projectsState
	decodeState(in.State, &st)
	st.Tab = normalizeProjectsTab(st.Tab)

	switch {
	case in.Action == actProjTab:
		st.Tab = normalizeProjectsTab(in.Values["tab"])
		st.ProjectID = ""
	case in.Action == actProjRefresh:
	case in.Action == actProjBack:
		st.ProjectID = ""
	case strings.HasPrefix(in.Action, actProjOpen):
		id := strings.TrimSpace(strings.TrimPrefix(in.Action, actProjOpen))
		if id == "" {
			return extension.ActionResult{}, badRequest(txtProjectNotFound.in(l))
		}
		st.ProjectID = id
	default:
		return extension.ActionResult{}, badRequest(txtUnknownAction.in(l))
	}

	v, err := p.renderProjects(ctx, l, encodeState(st))
	return extension.ActionResult{View: v}, err
}

func buildProjectsListView(st projectsState, projects []projectRecordView, l bool) *wire.View {
	active := 0
	for _, proj := range projects {
		if proj.Status != "archived" {
			active++
		}
	}
	rows := make([]wire.Component, 0, len(projects))
	for _, proj := range projects {
		if len(rows) >= 120 {
			break
		}
		title := strings.TrimSpace(proj.Name)
		if title == "" {
			title = proj.ID
		}
		sub := strings.TrimSpace(proj.Description)
		if sub == "" && len(proj.Signals.Repos) > 0 {
			sub = strings.Join(proj.Signals.Repos, ", ")
		}
		b := projectStatusBadge(proj, l)
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "proj-" + proj.ID,
			Title:    truncateText(title, 100),
			Subtitle: truncateText(sub, 160),
			Icon:     "folder",
			Badge:    &b,
			Action:   &wire.Action{ID: actProjOpen + proj.ID},
		})
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoProjects.in(l),
			Icon:  "folder",
			Button: &wire.EmptyButton{
				Title:  txtRefresh.in(l),
				Action: wire.Action{ID: actProjRefresh},
			},
		})
	}

	return &wire.View{
		Title:        txtProjects.in(l),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "proj-stats", Stats: []wire.Stat{
					{Label: txtProjects.in(l), Value: strconv.Itoa(len(projects)), Tone: wire.ToneNeutral},
					{Label: txtActive.in(l), Value: strconv.Itoa(active), Tone: toneIfPositive(active, wire.TonePositive)},
				}},
				projectsTabControl(st.Tab, l),
			}},
			{Title: txtTabProjects.in(l), Items: rows},
		},
	}
}

func buildUnsortedProjectsView(st projectsState, projects []projectRecordView, unsorted []projectAssignmentView, l bool) *wire.View {
	rows := make([]wire.Component, 0, len(unsorted))
	for _, item := range unsorted {
		if len(rows) >= 120 {
			break
		}
		rows = append(rows, assignmentRow(item))
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoUnsorted.in(l),
			Icon:  "check",
		})
	}

	return &wire.View{
		Title:        txtProjects.in(l),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "unsorted-stats", Stats: []wire.Stat{
					{Label: txtTabUnsorted.in(l), Value: strconv.Itoa(len(unsorted)), Tone: toneIfPositive(len(unsorted), wire.ToneCaution)},
					{Label: txtProjects.in(l), Value: strconv.Itoa(len(projects)), Tone: wire.ToneNeutral},
				}},
				projectsTabControl(st.Tab, l),
			}},
			{Title: txtTabUnsorted.in(l), Items: rows},
		},
	}
}

func buildProjectDetailView(st projectsState, proj projectRecordView, members []projectAssignmentView, l bool) *wire.View {
	title := strings.TrimSpace(proj.Name)
	if title == "" {
		title = proj.ID
	}
	var facts []wire.Fact
	if proj.DefaultPool != "" {
		facts = append(facts, wire.Fact{Label: txtPool.in(l), Value: truncateText(proj.DefaultPool, 64), Icon: "gauge"})
	}
	if len(proj.Signals.Repos) > 0 {
		facts = append(facts, wire.Fact{Label: txtRepos.in(l), Value: truncateText(strings.Join(proj.Signals.Repos, ", "), 64), Icon: "code"})
	}
	facts = append(facts, wire.Fact{Label: txtMembers.in(l), Value: strconv.Itoa(len(members)), Icon: "list"})

	var actions []wire.Component
	if proj.Manager != nil && proj.Manager.MachineID != "" && proj.Manager.SessionID != "" {
		actions = append(actions, wire.Component{
			Type:  wire.ComponentButton,
			Key:   "open-proj-mgr-" + proj.ID,
			Title: txtOpenProjectManager.in(l),
			Action: &wire.Action{
				ID:   "open-proj-mgr",
				Open: sessionDeepLink(proj.Manager.MachineID, proj.Manager.SessionID),
			},
		})
	}
	actions = append(actions, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "back-proj-" + proj.ID,
		Title:  txtBackToProjects.in(l),
		Action: &wire.Action{ID: actProjBack},
	})

	memberRows := make([]wire.Component, 0, len(members))
	for _, m := range members {
		if len(memberRows) >= 120 {
			break
		}
		memberRows = append(memberRows, assignmentRow(m))
	}
	if len(memberRows) == 0 {
		memberRows = append(memberRows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoMembers.in(l),
			Icon:  "folder",
		})
	}

	return &wire.View{
		Title:        truncateText(title, 60),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentBreadcrumb, Key: "proj-crumbs", Crumbs: []wire.Crumb{
					{Title: txtProjects.in(l), Action: &wire.Action{ID: actProjBack}},
					{Title: truncateText(title, 36)},
				}},
				{
					Type:     wire.ComponentHeader,
					Key:      "proj-header-" + proj.ID,
					Title:    truncateText(title, 100),
					Subtitle: truncateText(proj.Description, 200),
					Badges:   []wire.Badge{projectStatusBadge(proj, l)},
					Facts:    facts,
				},
			}},
			{Title: txtActions.in(l), Items: actions},
			{Title: fmt.Sprintf("%s (%d)", txtMembers.in(l), len(members)), Items: memberRows},
		},
	}
}

func projectsTabControl(current string, l bool) wire.Component {
	return wire.Component{
		Type:  wire.ComponentSegmented,
		Key:   "proj-tab",
		Name:  "tab",
		Value: current,
		Choices: []wire.Choice{
			{Value: "projects", Title: txtTabProjects.in(l)},
			{Value: "unsorted", Title: txtTabUnsorted.in(l)},
		},
		Action: &wire.Action{ID: actProjTab, Submit: true},
	}
}

func projectStatusBadge(proj projectRecordView, l bool) wire.Badge {
	if proj.Status == "archived" {
		return wire.Badge{Text: txtArchived.in(l), Tone: wire.ToneNeutral}
	}
	return wire.Badge{Text: txtActive.in(l), Tone: wire.TonePositive}
}

func assignmentRow(a projectAssignmentView) wire.Component {
	icon := "doc"
	var act *wire.Action
	switch a.SubjectKind {
	case "session":
		icon = "chat"
		if m, s, ok := strings.Cut(a.SubjectID, "/"); ok && m != "" && s != "" {
			act = &wire.Action{ID: "open-member-session", Open: sessionDeepLink(m, s)}
		}
	case "todo":
		icon = "check"
		if strings.TrimSpace(a.SubjectID) != "" {
			act = &wire.Action{ID: "open-member-todo", Open: taskDeepLink(a.SubjectID)}
		}
	}
	sub := a.SubjectKind
	if strings.TrimSpace(a.Reason) != "" {
		sub = a.SubjectKind + " · " + strings.TrimSpace(a.Reason)
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "assign-" + a.SubjectKind + "-" + a.SubjectID,
		Title:    truncateText(a.SubjectID, 120),
		Subtitle: truncateText(sub, 160),
		Icon:     icon,
		Action:   act,
	}
}
