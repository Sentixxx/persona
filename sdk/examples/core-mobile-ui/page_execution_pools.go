package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	actPoolTab     = "pool.tab"
	actPoolRefresh = "pool.refresh"
	actPoolBack    = "pool.back"
	actPoolOpen    = "pool.open:"
	actPoolResolve = "pool.resolve:"
)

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

func (a *app) renderExecutionPools(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	l := langOf(r.Locale)
	api := a.client()
	if api == nil {
		return nil, &ext.Error{Code: "unavailable", Message: txtHubUnavailable.in(l)}
	}
	var st poolState
	_ = r.DecodeState(&st)
	st.Tab = normalizePoolTab(st.Tab)

	catalog, err := api.ListExecutionPools(ctx)
	if err != nil {
		return nil, err
	}
	if st.PoolID != "" {
		for _, p := range catalog.Pools {
			if p.ID == st.PoolID {
				return buildPoolDetailView(st, p, l), nil
			}
		}
		st.PoolID = ""
		st.LastResolve = nil
	}

	if st.Tab == "topology" {
		topo, topoErr := api.GetExecutionTopology(ctx)
		if topoErr != nil {
			return nil, topoErr
		}
		return buildTopologyListView(st, catalog, topo, l), nil
	}
	return buildPoolsListView(st, catalog, l), nil
}

func (a *app) actExecutionPools(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	l := langOf(r.Locale)
	api := a.client()
	if api == nil {
		return nil, &ext.Error{Code: "unavailable", Message: txtHubUnavailable.in(l)}
	}
	var st poolState
	_ = r.DecodeState(&st)
	st.Tab = normalizePoolTab(st.Tab)

	switch {
	case r.Action == actPoolTab:
		st.Tab = normalizePoolTab(r.Values["tab"])
		st.PoolID = ""
		st.LastResolve = nil
	case r.Action == actPoolRefresh:
		// Keep state and redraw.
	case r.Action == actPoolBack:
		st.PoolID = ""
		st.LastResolve = nil
	case strings.HasPrefix(r.Action, actPoolOpen):
		id := strings.TrimSpace(strings.TrimPrefix(r.Action, actPoolOpen))
		if id == "" {
			return nil, &ext.Error{Code: "invalid", Message: txtPoolNotFound.in(l)}
		}
		st.PoolID = id
		st.LastResolve = nil
	case strings.HasPrefix(r.Action, actPoolResolve):
		id := strings.TrimSpace(strings.TrimPrefix(r.Action, actPoolResolve))
		if id == "" {
			return nil, &ext.Error{Code: "invalid", Message: txtPoolNotFound.in(l)}
		}
		res, err := api.ResolveExecutionPool(ctx, id)
		if err != nil {
			return nil, err
		}
		st.PoolID = id
		st.LastResolve = &res
		r.State = ext.EncodeState(st)
		v, err := a.renderExecutionPools(ctx, r)
		if err != nil {
			return nil, err
		}
		toast := txtResolvedOK.in(l)
		if res.Machine != "" {
			toast = fmt.Sprintf("%s: %s", txtResolvedOK.in(l), res.Machine)
		}
		return &wire.ActionResult{View: v, Toast: truncateText(toast, 120)}, nil
	default:
		return nil, &ext.Error{Code: "invalid", Message: txtUnknownAction.in(l)}
	}

	r.State = ext.EncodeState(st)
	v, err := a.renderExecutionPools(ctx, r)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func buildPoolsListView(st poolState, catalog executionPoolCatalogView, l lang) *wire.View {
	readyCount := 0
	activeTasks := 0
	for _, p := range catalog.Pools {
		if !p.Disabled && len(p.ReadyMachines) > 0 {
			readyCount++
		}
		activeTasks += p.ActiveTasks
	}

	stats := []wire.Stat{
		{Label: txtTotalPools.in(l), Value: strconv.Itoa(len(catalog.Pools)), Tone: wire.ToneNeutral},
		{Label: txtReadyPools.in(l), Value: strconv.Itoa(readyCount), Tone: toneIfPositive(readyCount, wire.TonePositive)},
		{Label: txtActiveTasks.in(l), Value: strconv.Itoa(activeTasks), Tone: toneIfPositive(activeTasks, wire.ToneCaution)},
	}

	rows := make([]wire.Component, 0, len(catalog.Pools))
	for _, p := range catalog.Pools {
		if len(rows) >= 120 {
			break
		}
		rows = append(rows, poolRow(p, l))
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
		State:        ext.EncodeState(st),
		RefreshAfter: 30,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{Type: wire.ComponentStatGrid, Key: "pool-stats", Stats: stats},
				poolTabControl(st.Tab, l),
			}},
			{Title: txtTabPools.in(l), Items: rows},
		},
	}
}

func buildTopologyListView(st poolState, catalog executionPoolCatalogView, topo executionTopologyView, l lang) *wire.View {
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
		rows = append(rows, wire.Component{
			Type:  wire.ComponentEmpty,
			Title: txtNoZones.in(l),
			Icon:  "wifi",
		})
	}

	return &wire.View{
		Title:        txtExecutionPools.in(l),
		State:        ext.EncodeState(st),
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

func buildPoolDetailView(st poolState, p executionPoolView, l lang) *wire.View {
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
			{
				Type:   wire.ComponentButton,
				Key:    "resolve-" + p.ID,
				Title:  txtTestResolve.in(l),
				Action: &wire.Action{ID: actPoolResolve + p.ID},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "back-" + p.ID,
				Title:  txtBackToPools.in(l),
				Action: &wire.Action{ID: actPoolBack},
			},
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
			resItems = append(resItems, wire.Component{
				Type:  wire.ComponentText,
				Text:  truncateText(res.Reason, 400),
				Style: wire.TextStyleSecondary,
			})
		}
		sections = append(sections, wire.Section{Title: txtResolveResult.in(l), Items: resItems})
	}

	return &wire.View{
		Title:        truncateText(title, 60),
		State:        ext.EncodeState(st),
		RefreshAfter: 30,
		Sections:     sections,
	}
}

func poolTabControl(current string, l lang) wire.Component {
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

func poolRow(p executionPoolView, l lang) wire.Component {
	b := poolBadge(p, l)
	sub := fmt.Sprintf("%s · %d %s", p.Kind, len(p.ReadyMachines), txtReadyMachines.in(l))
	val := ""
	if p.ActiveTasks > 0 {
		val = strconv.Itoa(p.ActiveTasks)
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "pool-" + p.ID,
		Title:    truncateText(poolTitle(p), 100),
		Subtitle: truncateText(sub, 160),
		Value:    val,
		Icon:     "gauge",
		Badge:    &b,
		Action:   &wire.Action{ID: actPoolOpen + p.ID},
	}
}

func poolTitle(p executionPoolView) string {
	if strings.TrimSpace(p.Name) != "" {
		return strings.TrimSpace(p.Name)
	}
	return p.ID
}

func poolBadge(p executionPoolView, l lang) wire.Badge {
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
