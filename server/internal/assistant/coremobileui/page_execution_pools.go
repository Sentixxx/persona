package coremobileui

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

const (
	actPoolTab     = "pool.tab"
	actPoolRefresh = "pool.refresh"
	actPoolBack    = "pool.back"
	actPoolOpen    = "pool.open:"
	actPoolResolve = "pool.resolve:"
)

type executionPoolView struct {
	ID             string   `json:"id"`
	Name           string   `json:"name,omitempty"`
	Kind           string   `json:"kind"`
	Strategy       string   `json:"strategy,omitempty"`
	Description    string   `json:"description,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
	ReadyMachines  []string `json:"ready_machines"`
	ActiveTasks    int      `json:"active_tasks"`
	AvailableSlots int      `json:"available_slots"`
}

type executionPoolCatalogView struct {
	Pools []executionPoolView `json:"pools"`
}

type executionTopologyZone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Machines    []string `json:"machines,omitempty"`
}

type executionTopologyView struct {
	Zones []executionTopologyZone `json:"zones,omitempty"`
}

type executionSpec struct {
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
}

type executionPoolResolveResult struct {
	PoolID   string        `json:"pool_id"`
	Machine  string        `json:"machine,omitempty"`
	Launcher string        `json:"launcher,omitempty"`
	Spec     executionSpec `json:"spec"`
	Reason   string        `json:"reason"`
	Verdict  string        `json:"verdict"`
}

type poolState struct {
	Tab         string                      `json:"tab,omitempty"`
	PoolID      string                      `json:"pool_id,omitempty"`
	LastResolve *executionPoolResolveResult `json:"last_resolve,omitempty"`
}

func normalizePoolTab(t string) string {
	if strings.TrimSpace(t) == "topology" {
		return "topology"
	}
	return "pools"
}

func (p *Provider) renderExecutionPools(ctx context.Context, l bool, rawState string) (*wire.View, error) {
	var st poolState
	decodeState(rawState, &st)
	st.Tab = normalizePoolTab(st.Tab)

	var catalog executionPoolCatalogView
	if err := p.doJSON(ctx, http.MethodGet, "/api/v1/execution/pools", nil, nil, &catalog); err != nil {
		return nil, err
	}
	if st.PoolID != "" {
		for _, pool := range catalog.Pools {
			if pool.ID == st.PoolID {
				return buildPoolDetailView(st, pool, l), nil
			}
		}
		st.PoolID = ""
		st.LastResolve = nil
	}

	if st.Tab == "topology" {
		var topo executionTopologyView
		if err := p.doJSON(ctx, http.MethodGet, "/api/v1/execution/topology", nil, nil, &topo); err != nil {
			return nil, err
		}
		return buildTopologyListView(st, catalog, topo, l), nil
	}
	return buildPoolsListView(st, catalog, l), nil
}

func (p *Provider) actExecutionPools(ctx context.Context, l bool, in wire.UIRequest) (extension.ActionResult, error) {
	var st poolState
	decodeState(in.State, &st)
	st.Tab = normalizePoolTab(st.Tab)

	switch {
	case in.Action == actPoolTab:
		st.Tab = normalizePoolTab(in.Values["tab"])
		st.PoolID = ""
		st.LastResolve = nil
	case in.Action == actPoolRefresh:
	case in.Action == actPoolBack:
		st.PoolID = ""
		st.LastResolve = nil
	case strings.HasPrefix(in.Action, actPoolOpen):
		id := strings.TrimSpace(strings.TrimPrefix(in.Action, actPoolOpen))
		if id == "" {
			return extension.ActionResult{}, badRequest(txtPoolNotFound.in(l))
		}
		st.PoolID = id
		st.LastResolve = nil
	case strings.HasPrefix(in.Action, actPoolResolve):
		id := strings.TrimSpace(strings.TrimPrefix(in.Action, actPoolResolve))
		if id == "" {
			return extension.ActionResult{}, badRequest(txtPoolNotFound.in(l))
		}
		var res executionPoolResolveResult
		if err := p.doJSON(ctx, http.MethodPost, "/api/v1/execution/pools/resolve", nil, map[string]string{"pool": id}, &res); err != nil {
			return extension.ActionResult{}, err
		}
		st.PoolID = id
		st.LastResolve = &res
		v, err := p.renderExecutionPools(ctx, l, encodeState(st))
		toast := txtResolvedOK.in(l)
		if res.Machine != "" {
			toast = fmt.Sprintf("%s: %s", txtResolvedOK.in(l), res.Machine)
		}
		return extension.ActionResult{View: v, Toast: truncateText(toast, 120)}, err
	default:
		return extension.ActionResult{}, badRequest(txtUnknownAction.in(l))
	}

	v, err := p.renderExecutionPools(ctx, l, encodeState(st))
	return extension.ActionResult{View: v}, err
}

func buildPoolsListView(st poolState, catalog executionPoolCatalogView, l bool) *wire.View {
	readyCount := 0
	activeTasks := 0
	for _, p := range catalog.Pools {
		if !p.Disabled && len(p.ReadyMachines) > 0 {
			readyCount++
		}
		activeTasks += p.ActiveTasks
	}
	rows := make([]wire.Component, 0, len(catalog.Pools))
	for _, p := range catalog.Pools {
		if len(rows) >= 120 {
			break
		}
		b := poolBadge(p, l)
		sub := fmt.Sprintf("%s · %d %s", p.Kind, len(p.ReadyMachines), txtReadyMachines.in(l))
		val := ""
		if p.ActiveTasks > 0 {
			val = strconv.Itoa(p.ActiveTasks)
		}
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "pool-" + p.ID,
			Title:    truncateText(poolTitle(p), 100),
			Subtitle: truncateText(sub, 160),
			Value:    val,
			Icon:     "gauge",
			Badge:    &b,
			Action:   &wire.Action{ID: actPoolOpen + p.ID},
		})
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoPools.in(l),
			Icon:  "gauge",
			Button: &wire.EmptyButton{
				Title:  txtRefresh.in(l),
				Action: wire.Action{ID: actPoolRefresh},
			},
		})
	}

	return &wire.View{
		Title:        txtExecutionPools.in(l),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "pool-stats", Stats: []wire.Stat{
					{Label: txtTotalPools.in(l), Value: strconv.Itoa(len(catalog.Pools)), Tone: wire.ToneNeutral},
					{Label: txtReadyPools.in(l), Value: strconv.Itoa(readyCount), Tone: toneIfPositive(readyCount, wire.TonePositive)},
					{Label: txtActiveTasks.in(l), Value: strconv.Itoa(activeTasks), Tone: toneIfPositive(activeTasks, wire.ToneCaution)},
				}},
				poolTabControl(st.Tab, l),
			}},
			{Title: txtTabPools.in(l), Items: rows},
		},
	}
}

func buildTopologyListView(st poolState, catalog executionPoolCatalogView, topo executionTopologyView, l bool) *wire.View {
	rows := make([]wire.Component, 0, len(topo.Zones))
	for _, z := range topo.Zones {
		title := strings.TrimSpace(z.Name)
		if title == "" {
			title = z.ID
		}
		sub := strings.Join(z.Machines, ", ")
		if sub == "" {
			sub = z.Description
		}
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "zone-" + z.ID,
			Title:    truncateText(title, 100),
			Subtitle: truncateText(sub, 180),
			Value:    strconv.Itoa(len(z.Machines)),
			Icon:     "wifi",
		})
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{Type: wire.ComponentEmpty, Title: txtNoZones.in(l), Icon: "wifi"})
	}
	return &wire.View{
		Title:        txtExecutionPools.in(l),
		State:        encodeState(st),
		RefreshAfter: 60,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "topo-stats", Stats: []wire.Stat{
					{Label: txtZones.in(l), Value: strconv.Itoa(len(topo.Zones)), Tone: wire.ToneNeutral},
					{Label: txtTotalPools.in(l), Value: strconv.Itoa(len(catalog.Pools)), Tone: wire.ToneNeutral},
				}},
				poolTabControl(st.Tab, l),
			}},
			{Title: txtZones.in(l), Items: rows},
		},
	}
}

func buildPoolDetailView(st poolState, p executionPoolView, l bool) *wire.View {
	title := poolTitle(p)
	slots := txtUnlimited.in(l)
	if p.AvailableSlots >= 0 {
		slots = strconv.Itoa(p.AvailableSlots)
	}
	facts := []wire.Fact{
		{Label: txtKind.in(l), Value: p.Kind, Icon: "tag"},
		{Label: txtReadyMachines.in(l), Value: strconv.Itoa(len(p.ReadyMachines)), Icon: "link"},
		{Label: txtActiveTasks.in(l), Value: strconv.Itoa(p.ActiveTasks), Icon: "play"},
		{Label: txtAvailableSlots.in(l), Value: slots, Icon: "gauge"},
	}
	if strings.TrimSpace(p.Strategy) != "" {
		facts = append(facts, wire.Fact{Label: txtStrategy.in(l), Value: p.Strategy, Icon: "settings"})
	}

	sections := []wire.Section{
		{Items: []wire.Component{
			{Type: wire.ComponentBreadcrumb, Key: "pool-crumbs", Crumbs: []wire.Crumb{
				{Title: txtExecutionPools.in(l), Action: &wire.Action{ID: actPoolBack}},
				{Title: truncateText(title, 36)},
			}},
			{
				Type:     wire.ComponentHeader,
				Key:      "pool-header-" + p.ID,
				Title:    truncateText(title, 100),
				Subtitle: truncateText(p.Description, 200),
				Badges:   []wire.Badge{poolBadge(p, l)},
				Facts:    facts,
			},
		}},
		{Title: txtActions.in(l), Items: []wire.Component{
			{Type: wire.ComponentButton, Key: "resolve-" + p.ID, Title: txtTestResolve.in(l), Action: &wire.Action{ID: actPoolResolve + p.ID}},
			{Type: wire.ComponentButton, Key: "back-" + p.ID, Title: txtBackToPools.in(l), Action: &wire.Action{ID: actPoolBack}},
		}},
	}
	if len(p.ReadyMachines) > 0 {
		mRows := make([]wire.Component, 0, len(p.ReadyMachines))
		for _, m := range p.ReadyMachines {
			mRows = append(mRows, wire.Component{
				Type:  wire.ComponentRow,
				Key:   "machine-" + m,
				Title: m,
				Icon:  "link",
				Badge: &wire.Badge{Text: txtReady.in(l), Tone: wire.TonePositive},
			})
		}
		sections = append(sections, wire.Section{Title: txtReadyMachines.in(l), Items: mRows})
	}
	if st.LastResolve != nil && st.LastResolve.PoolID == p.ID {
		res := st.LastResolve
		resItems := []wire.Component{
			{Type: wire.ComponentRow, Title: txtMachine.in(l), Value: fallbackDash(res.Machine), Icon: "link"},
			{Type: wire.ComponentRow, Title: txtModel.in(l), Value: fallbackDash(res.Spec.Model), Icon: "robot"},
		}
		if strings.TrimSpace(res.Reason) != "" {
			resItems = append(resItems, wire.Component{Type: wire.ComponentText, Text: truncateText(res.Reason, 400), Style: wire.TextStyleSecondary})
		}
		sections = append(sections, wire.Section{Title: txtResolveResult.in(l), Items: resItems})
	}

	return &wire.View{
		Title:        truncateText(title, 60),
		State:        encodeState(st),
		RefreshAfter: 30,
		Sections:     sections,
	}
}

func poolTabControl(current string, l bool) wire.Component {
	return wire.Component{
		Type:  wire.ComponentSegmented,
		Key:   "pool-tab",
		Name:  "tab",
		Value: current,
		Choices: []wire.Choice{
			{Value: "pools", Title: txtTabPools.in(l)},
			{Value: "topology", Title: txtTabTopology.in(l)},
		},
		Action: &wire.Action{ID: actPoolTab, Submit: true},
	}
}

func poolTitle(p executionPoolView) string {
	if strings.TrimSpace(p.Name) != "" {
		return strings.TrimSpace(p.Name)
	}
	return p.ID
}

func poolBadge(p executionPoolView, l bool) wire.Badge {
	if p.Disabled {
		return wire.Badge{Text: txtDisabled.in(l), Tone: wire.ToneNeutral}
	}
	if len(p.ReadyMachines) == 0 {
		return wire.Badge{Text: txtUnavailable.in(l), Tone: wire.ToneCaution}
	}
	return wire.Badge{Text: txtReady.in(l), Tone: wire.TonePositive}
}

func fallbackDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
