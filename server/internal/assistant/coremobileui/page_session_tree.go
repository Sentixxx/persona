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
	"github.com/nwverse/persona/server/internal/extmgr"
)

const (
	actTreeFilter  = "tree.filter"
	actTreeRefresh = "tree.refresh"
	actTreeRoot    = "tree.root"
	actTreeCrumb   = "tree.crumb:"
	actTreeOpen    = "tree.open:"
	actTreeResume  = "tree.resume:"
	actTreeCancel  = "tree.cancel:"
)

type sessionTreeListCounts struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Running   int `json:"running"`
	Attention int `json:"attention"`
	NeedsYou  int `json:"needs_you"`
	Unread    int `json:"unread"`
	Trees     int `json:"trees"`
	History   int `json:"history"`
}

type sessionTreeListResponse struct {
	Trees  []sessionTreeView     `json:"trees"`
	Counts sessionTreeListCounts `json:"counts"`
}

type sessionTreeProjection struct {
	Status               string `json:"status"`
	Title                string `json:"title,omitempty"`
	ProjectName          string `json:"project_name,omitempty"`
	Branch               string `json:"branch,omitempty"`
	Model                string `json:"model,omitempty"`
	ContextPct           *int   `json:"context_pct,omitempty"`
	Host                 string `json:"host,omitempty"`
	Hibernated           bool   `json:"hibernated,omitempty"`
	EffectiveDefaultPool string `json:"effective_default_pool,omitempty"`
}

type sessionTreeNode struct {
	MachineID   string `json:"machine_id"`
	SessionID   string `json:"session_id"`
	Title       string `json:"title,omitempty"`
	Repo        string `json:"repo,omitempty"`
	DefaultPool string `json:"default_pool,omitempty"`
	TodoID      string `json:"todo_id,omitempty"`
	State       string `json:"state"`
	Hibernated  bool   `json:"hibernated,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

type sessionTreeView struct {
	Node       sessionTreeNode        `json:"node"`
	Projection *sessionTreeProjection `json:"projection,omitempty"`
	Children   []sessionTreeView      `json:"children,omitempty"`
}

type nodeRef struct {
	MachineID string `json:"m"`
	SessionID string `json:"s"`
}

func (n nodeRef) key() string { return n.MachineID + "/" + n.SessionID }

func parseNodeRef(raw string) (nodeRef, bool) {
	m, s, ok := strings.Cut(raw, "/")
	if !ok || strings.TrimSpace(m) == "" || strings.TrimSpace(s) == "" {
		return nodeRef{}, false
	}
	return nodeRef{MachineID: m, SessionID: s}, true
}

type treeState struct {
	View string    `json:"view,omitempty"`
	Path []nodeRef `json:"path,omitempty"`
}

func normalizeTreeView(v string) string {
	switch strings.TrimSpace(v) {
	case "attention", "running", "history":
		return strings.TrimSpace(v)
	default:
		return "all"
	}
}

func (p *Provider) listSessionTrees(ctx context.Context, view string) (sessionTreeListResponse, error) {
	q := url.Values{}
	if v := strings.TrimSpace(view); v != "" && v != "all" {
		q.Set("view", v)
	}
	var out sessionTreeListResponse
	err := p.doJSON(ctx, http.MethodGet, "/api/v1/sessions/tree", q, nil, &out)
	return out, err
}

func (p *Provider) renderSessionTree(ctx context.Context, l bool, rawState string) (*wire.View, error) {
	var st treeState
	decodeState(rawState, &st)
	st.View = normalizeTreeView(st.View)

	resp, err := p.listSessionTrees(ctx, st.View)
	if err != nil {
		return nil, err
	}
	if len(st.Path) > 0 {
		chain, ok := resolveTreePath(resp.Trees, st.Path)
		if !ok && st.View != "all" {
			if allResp, allErr := p.listSessionTrees(ctx, "all"); allErr == nil {
				if allChain, found := resolveTreePath(allResp.Trees, st.Path); found {
					st.View = "all"
					return buildNodeDetailView(st, allChain, l), nil
				}
			}
		}
		if ok {
			return buildNodeDetailView(st, chain, l), nil
		}
		st.Path = nil
	}
	return buildTreeRootView(st, resp, l), nil
}

func (p *Provider) actSessionTree(ctx context.Context, l bool, in wire.UIRequest) (extension.ActionResult, error) {
	var st treeState
	decodeState(in.State, &st)
	st.View = normalizeTreeView(st.View)

	switch {
	case in.Action == actTreeFilter:
		st.View = normalizeTreeView(in.Values["view"])
		st.Path = nil
	case in.Action == actTreeRefresh:
	case in.Action == actTreeRoot:
		st.Path = nil
	case strings.HasPrefix(in.Action, actTreeCrumb):
		idx, err := strconv.Atoi(strings.TrimPrefix(in.Action, actTreeCrumb))
		if err == nil && idx >= 0 && idx < len(st.Path) {
			st.Path = st.Path[:idx+1]
		}
	case strings.HasPrefix(in.Action, actTreeOpen):
		ref, ok := parseNodeRef(strings.TrimPrefix(in.Action, actTreeOpen))
		if !ok {
			return extension.ActionResult{}, badRequest(txtNodeMissing.in(l))
		}
		if len(st.Path) == 0 || st.Path[len(st.Path)-1] != ref {
			st.Path = append(st.Path, ref)
		}
	case strings.HasPrefix(in.Action, actTreeResume):
		ref, ok := parseNodeRef(strings.TrimPrefix(in.Action, actTreeResume))
		if !ok {
			return extension.ActionResult{}, badRequest(txtNodeMissing.in(l))
		}
		if err := p.doJSON(ctx, http.MethodPost, "/api/v1/sessions/tree/resume", nil, map[string]string{
			"machine_id": ref.MachineID, "session_id": ref.SessionID,
		}, nil); err != nil {
			return extension.ActionResult{}, err
		}
		v, err := p.renderSessionTree(ctx, l, encodeState(st))
		return extension.ActionResult{View: v, Toast: txtResumed.in(l)}, err
	case strings.HasPrefix(in.Action, actTreeCancel):
		ref, ok := parseNodeRef(strings.TrimPrefix(in.Action, actTreeCancel))
		if !ok {
			return extension.ActionResult{}, badRequest(txtNodeMissing.in(l))
		}
		if err := p.doJSON(ctx, http.MethodPost, "/api/v1/sessions/tree/cancel", nil, map[string]string{
			"machine_id": ref.MachineID, "session_id": ref.SessionID,
		}, nil); err != nil {
			return extension.ActionResult{}, err
		}
		v, err := p.renderSessionTree(ctx, l, encodeState(st))
		return extension.ActionResult{View: v, Toast: txtCanceled.in(l)}, err
	default:
		return extension.ActionResult{}, badRequest(txtUnknownAction.in(l))
	}

	v, err := p.renderSessionTree(ctx, l, encodeState(st))
	return extension.ActionResult{View: v}, err
}

func buildTreeRootView(st treeState, resp sessionTreeListResponse, l bool) *wire.View {
	stats := []wire.Stat{
		{Label: txtRunning.in(l), Value: strconv.Itoa(resp.Counts.Running), Tone: toneIfPositive(resp.Counts.Running, wire.TonePositive)},
		{Label: txtNeedsYou.in(l), Value: strconv.Itoa(resp.Counts.NeedsYou), Tone: toneIfPositive(resp.Counts.NeedsYou, wire.ToneCaution)},
		{Label: txtAttention.in(l), Value: strconv.Itoa(resp.Counts.Attention), Tone: toneIfPositive(resp.Counts.Attention, wire.ToneDanger)},
		{Label: txtTrees.in(l), Value: strconv.Itoa(resp.Counts.Trees), Tone: wire.ToneNeutral},
	}

	filter := wire.Component{
		Type:  wire.ComponentSegmented,
		Key:   "tree-view-filter",
		Name:  "view",
		Value: st.View,
		Choices: []wire.Choice{
			{Value: "all", Title: txtViewAll.in(l)},
			{Value: "attention", Title: txtViewAttention.in(l)},
			{Value: "running", Title: txtViewRunning.in(l)},
			{Value: "history", Title: txtViewHistory.in(l)},
		},
		Action: &wire.Action{ID: actTreeFilter, Submit: true},
	}

	rows := make([]wire.Component, 0, len(resp.Trees))
	for _, tree := range resp.Trees {
		if len(rows) >= 120 {
			break
		}
		rows = append(rows, sessionRow(tree, l))
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoSessions.in(l),
			Icon:  "branch",
			Button: &wire.EmptyButton{
				Title:  txtRefresh.in(l),
				Action: wire.Action{ID: actTreeRefresh},
			},
		})
	}

	return &wire.View{
		Title:        txtSessionTree.in(l),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "tree-stats", Stats: stats},
				filter,
			}},
			{Title: txtSessionsRoot.in(l), Items: rows},
		},
	}
}

func buildNodeDetailView(st treeState, chain []sessionTreeView, l bool) *wire.View {
	cur := chain[len(chain)-1]
	ref := nodeRef{MachineID: cur.Node.MachineID, SessionID: cur.Node.SessionID}

	crumbs := make([]wire.Crumb, 0, len(chain)+1)
	crumbs = append(crumbs, wire.Crumb{Title: txtSessionsRoot.in(l), Action: &wire.Action{ID: actTreeRoot}})
	for i, item := range chain {
		c := wire.Crumb{Title: truncateText(nodeTitle(item), 36)}
		if i < len(chain)-1 {
			c.Action = &wire.Action{ID: actTreeCrumb + strconv.Itoa(i)}
		}
		crumbs = append(crumbs, c)
	}

	var badges []wire.Badge
	if b := statusBadge(cur, l); b != nil {
		badges = append(badges, *b)
	}

	actions := []wire.Component{
		{
			Type:   wire.ComponentButton,
			Key:    "open-chat-" + ref.key(),
			Title:  txtOpenChat.in(l),
			Action: &wire.Action{ID: "open-chat", Open: sessionDeepLink(cur.Node.MachineID, cur.Node.SessionID)},
		},
	}
	if cur.Node.TodoID != "" {
		actions = append(actions, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "open-todo-" + cur.Node.TodoID,
			Title:  txtOpenTodo.in(l),
			Action: &wire.Action{ID: "open-todo", Open: taskDeepLink(cur.Node.TodoID)},
		})
	}
	if isNodeHibernated(cur) {
		actions = append(actions, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "resume-" + ref.key(),
			Title:  txtResumeSession.in(l),
			Action: &wire.Action{ID: actTreeResume + ref.key()},
		})
	}
	if canCancelNode(cur) {
		actions = append(actions, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "cancel-" + ref.key(),
			Title:  txtCancelSession.in(l),
			Role:   wire.ButtonRoleDestructive,
			Action: &wire.Action{ID: actTreeCancel + ref.key(), Confirm: txtCancelConfirm.in(l)},
		})
	}
	actions = append(actions, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "refresh-" + ref.key(),
		Title:  txtRefresh.in(l),
		Action: &wire.Action{ID: actTreeRefresh},
	})

	children := make([]wire.Component, 0, len(cur.Children))
	for _, ch := range cur.Children {
		if len(children) >= 120 {
			break
		}
		children = append(children, sessionRow(ch, l))
	}
	if len(children) == 0 {
		children = append(children, wire.Component{Type: wire.ComponentEmpty, Title: txtNoChildren.in(l), Icon: "branch"})
	}

	sections := []wire.Section{
		{Items: []wire.Component{
			{Type: wire.ComponentBreadcrumb, Key: "tree-crumbs", Crumbs: crumbs},
			{
				Type:     wire.ComponentHeader,
				Key:      "node-header-" + ref.key(),
				Title:    truncateText(nodeTitle(cur), 120),
				Subtitle: truncateText(nodeSubtitle(cur), 200),
				Badges:   badges,
				Facts:    nodeFacts(cur, l),
			},
		}},
		{Title: txtActions.in(l), Items: actions},
		{Title: fmt.Sprintf("%s (%d)", txtChildSessions.in(l), len(cur.Children)), Items: children},
	}
	if strings.TrimSpace(cur.Node.LastError) != "" {
		sections = append(sections, wire.Section{
			Title: txtStatusError.in(l),
			Items: []wire.Component{
				{Type: wire.ComponentText, Text: truncateText(cur.Node.LastError, 600), Style: wire.TextStyleCode},
			},
		})
	}

	return &wire.View{
		Title:        truncateText(nodeTitle(cur), 60),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections:     sections,
	}
}

func resolveTreePath(trees []sessionTreeView, path []nodeRef) ([]sessionTreeView, bool) {
	if len(path) == 0 {
		return nil, false
	}
	curList := trees
	chain := make([]sessionTreeView, 0, len(path))
	for _, target := range path {
		found := false
		for _, item := range curList {
			if item.Node.MachineID == target.MachineID && item.Node.SessionID == target.SessionID {
				chain = append(chain, item)
				curList = item.Children
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return chain, true
}

func sessionRow(item sessionTreeView, l bool) wire.Component {
	ref := nodeRef{MachineID: item.Node.MachineID, SessionID: item.Node.SessionID}
	val := ""
	if len(item.Children) > 0 {
		val = fmt.Sprintf("+%d", len(item.Children))
	}
	icon := "chat"
	if len(item.Children) > 0 {
		icon = "branch"
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "row-" + ref.key(),
		Title:    truncateText(nodeTitle(item), 120),
		Subtitle: truncateText(nodeSubtitle(item), 180),
		Value:    val,
		Icon:     icon,
		Badge:    statusBadge(item, l),
		Action:   &wire.Action{ID: actTreeOpen + ref.key()},
	}
}

func nodeTitle(item sessionTreeView) string {
	if item.Projection != nil && strings.TrimSpace(item.Projection.Title) != "" {
		return strings.TrimSpace(item.Projection.Title)
	}
	if strings.TrimSpace(item.Node.Title) != "" {
		return strings.TrimSpace(item.Node.Title)
	}
	return item.Node.SessionID
}

func nodeSubtitle(item sessionTreeView) string {
	var parts []string
	if item.Projection != nil {
		for _, s := range []string{item.Projection.ProjectName, item.Projection.Branch, item.Projection.Model, item.Projection.Host} {
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 {
		for _, s := range []string{item.Node.Repo, item.Node.MachineID} {
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, " · ")
}

func nodeFacts(item sessionTreeView, l bool) []wire.Fact {
	var facts []wire.Fact
	add := func(label, val, icon string) {
		if strings.TrimSpace(val) == "" {
			return
		}
		facts = append(facts, wire.Fact{Label: label, Value: truncateText(val, 64), Icon: icon})
	}
	if item.Projection != nil {
		add(txtProject.in(l), item.Projection.ProjectName, "folder")
		add(txtBranch.in(l), item.Projection.Branch, "branch")
		add(txtModel.in(l), item.Projection.Model, "robot")
		add(txtPool.in(l), item.Projection.EffectiveDefaultPool, "gauge")
		if item.Projection.ContextPct != nil {
			add(txtContext.in(l), fmt.Sprintf("%d%%", *item.Projection.ContextPct), "chart")
		}
		add(txtMachine.in(l), item.Projection.Host, "link")
	} else {
		add(txtMachine.in(l), item.Node.MachineID, "link")
		add(txtPool.in(l), item.Node.DefaultPool, "gauge")
	}
	return facts
}

func statusBadge(item sessionTreeView, l bool) *wire.Badge {
	if isNodeHibernated(item) {
		return &wire.Badge{Text: txtHibernated.in(l), Tone: wire.ToneNeutral}
	}
	status := ""
	if item.Projection != nil {
		status = item.Projection.Status
	}
	switch status {
	case "needs_you":
		return &wire.Badge{Text: txtStatusNeedsYou.in(l), Tone: wire.ToneCaution}
	case "error":
		return &wire.Badge{Text: txtStatusError.in(l), Tone: wire.ToneDanger}
	case "working":
		return &wire.Badge{Text: txtStatusWorking.in(l), Tone: wire.TonePositive}
	case "unread":
		return &wire.Badge{Text: txtStatusUnread.in(l), Tone: wire.ToneCaution}
	case "offline":
		return &wire.Badge{Text: txtStatusOffline.in(l), Tone: wire.ToneNeutral}
	case "idle":
		return &wire.Badge{Text: txtStatusIdle.in(l), Tone: wire.ToneNeutral}
	}
	switch item.Node.State {
	case "active", "running":
		return &wire.Badge{Text: txtStatusWorking.in(l), Tone: wire.TonePositive}
	case "failed", "error":
		return &wire.Badge{Text: txtStatusError.in(l), Tone: wire.ToneDanger}
	default:
		return nil
	}
}

func isNodeHibernated(item sessionTreeView) bool {
	return item.Node.Hibernated || (item.Projection != nil && item.Projection.Hibernated)
}

func canCancelNode(item sessionTreeView) bool {
	switch item.Node.State {
	case "completed", "failed", "error", "canceled":
		return false
	default:
		return true
	}
}

func sessionDeepLink(machineID, sessionID string) string {
	return "persona://session/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
}

func taskDeepLink(todoID string) string {
	return "persona://task/" + url.PathEscape(todoID)
}

func toneIfPositive(n int, tone string) string {
	if n > 0 {
		return tone
	}
	return wire.ToneNeutral
}

func truncateText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func badRequest(msg string) error {
	return &extmgr.PagesError{
		Status: http.StatusBadRequest,
		Code:   "invalid",
		Err:    fmt.Errorf("%s", msg),
	}
}
