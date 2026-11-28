package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const actionAddProject = "add_project"

type app struct {
	store *Store
	now   func() time.Time
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	dir := in.Info().DataDir
	if dir == "" {
		dir = ext.Env().Data
	}
	if dir == "" {
		return nil, errors.New("the hub gave no data directory")
	}
	a.store = OpenStore(dir)
	return nil, nil
}

func isZhLocale(locale string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh")
}

// home draws a compact native extension page so standard Persona clients (iOS/Mac/Android/Web) can inspect the board.
func (a *app) home(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	zh := isZhLocale(r.Locale)
	snap, err := a.store.Snapshot()
	if err != nil {
		return nil, err
	}
	title := "Workboard"
	newProjSec := "New project"
	projNameLbl := "Project name"
	addBtn := "Add project"
	projListSec := "Projects"
	emptyProj := "No projects yet"
	if zh {
		title = "项目看板"
		newProjSec = "新建项目"
		projNameLbl = "项目名称"
		addBtn = "创建项目"
		projListSec = "项目列表"
		emptyProj = "暂无项目"
	}

	rows := make([]wire.Component, 0, len(snap.Projects))
	for _, p := range snap.Projects {
		issuesCount := 0
		sessionsCount := 0
		for _, iss := range snap.Issues {
			if iss.Project == p.ID {
				issuesCount++
			}
		}
		for _, s := range snap.Sessions {
			if s.Project == p.ID {
				sessionsCount++
			}
		}
		val := fmt.Sprintf("%d issues · %d sessions", issuesCount, sessionsCount)
		if zh {
			val = fmt.Sprintf("%d Issue · %d 会话", issuesCount, sessionsCount)
		}
		rows = append(rows, wire.Component{
			Type:  wire.ComponentRow,
			Title: p.Name,
			Icon:  "folder",
			Value: val,
		})
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{Type: wire.ComponentEmpty, Title: emptyProj, Icon: "folder"})
	}
	return &wire.View{
		Title: title,
		Sections: []wire.Section{
			{
				Title: newProjSec,
				Items: []wire.Component{
					{Type: wire.ComponentField, Name: "name", Label: projNameLbl, Kind: wire.FieldKindText, Placeholder: "Persona Core"},
					{Type: wire.ComponentButton, Title: addBtn, Action: &wire.Action{ID: actionAddProject, Submit: true}},
				},
			},
			{
				Title: projListSec,
				Items: rows,
			},
		},
	}, nil
}

func (a *app) act(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r.Action != actionAddProject {
		return nil, &ext.Error{Code: "invalid", Message: "unknown action"}
	}
	name := strings.TrimSpace(r.Values["name"])
	if name == "" {
		return nil, &ext.Error{Code: "invalid", Message: "project name required"}
	}
	id := slugID(name, "proj", a.now())
	if _, _, err := a.store.UpsertProject(Project{ID: id, Name: name}, a.now()); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return nil, nil
}
