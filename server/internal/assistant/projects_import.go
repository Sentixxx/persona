package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectImportMarker = "assistant.projects_import.v1"

func (s *Service) importProjects(ctx context.Context) error {
	settings := s.store()
	if settings == nil {
		return nil
	}
	var done bool
	if _, err := settings.Setting(ctx, projectImportMarker, &done); err != nil || done {
		return err
	}
	var routing SessionRoutingConfig
	if _, err := settings.Setting(ctx, sessionRoutingKey, &routing); err != nil {
		return err
	}
	var legacy map[string]*directionFiling
	if _, err := settings.Setting(ctx, directionSessionsKey, &legacy); err != nil {
		return err
	}

	now := time.Now().UTC()
	projects := s.planProjectImport(routing.Projects, now)
	return s.projectStore().ImportProjects(ctx, projectImportMarker, projects, func(inserted []assistantwire.ProjectRecord) []assistantwire.ProjectAssignment {
		return projectImportFilings(inserted, legacy, now)
	})
}

func (s *Service) planProjectImport(routing []RoutingProject, now time.Time) []assistantwire.ProjectRecord {
	projects := make([]assistantwire.ProjectRecord, 0, len(routing))
	for _, p := range routing {
		record := assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{
				ID: assistantwire.ProjectID(p.ID), Name: p.Name, Description: p.Description,
				MasterDirectionID: wireids.ConversationID(p.MasterID), DefaultPool: p.DefaultPoolID, Status: "active",
			},
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if !p.Enabled {
			record.Status = "paused"
		}
		machine := cmp.Or(p.MachineID, sessionRouteMachineAll)
		for _, pattern := range p.Folders {
			record.Signals.Folders = append(record.Signals.Folders, assistantwire.ProjectFolder{MachineID: wireids.MachineID(machine), Pattern: pattern})
		}
		record, err := projectadapt.NormalizeProject(record)
		if err != nil {
			s.logf("assistant: skipping a legacy routing project during import: %v", err)
			continue
		}
		projects = append(projects, record)
	}
	return projects
}

func projectImportFilings(imported []assistantwire.ProjectRecord, legacy map[string]*directionFiling, now time.Time) []assistantwire.ProjectAssignment {
	masters := make(map[wireids.ConversationID][]assistantwire.ProjectID)
	for _, project := range imported {
		if project.MasterDirectionID != "" {
			masters[project.MasterDirectionID] = append(masters[project.MasterDirectionID], project.ID)
		}
	}

	filings := make([]assistantwire.ProjectAssignment, 0, len(legacy))
	for _, id := range slices.Sorted(maps.Keys(legacy)) {
		filing := legacy[id]
		if filing == nil || !filing.live() || !validProjectSubject("session", id) {
			continue
		}
		a := assistantwire.ProjectAssignment{
			SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(id), State: "held_out", Source: "import",
			Locked: true, Confidence: 1, UpdatedAt: cmp.Or(filing.At, now),
		}
		if filing.Direction != "" {
			targets := masters[wireids.ConversationID(filing.Direction)]
			if len(targets) != 1 {
				continue
			}
			a.ProjectID, a.State = targets[0], "assigned"
		}
		decision, err := projectadapt.Apply(nil, a)
		if err == nil {
			filings = append(filings, decision.Assignment)
		}
	}
	return filings
}
