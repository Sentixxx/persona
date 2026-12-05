package projects

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectImportMarker = "assistant.projects_import.v1"

func (c *Component) importProjects(ctx context.Context) error {
	settings := c.host.Store()
	if settings == nil {
		return c.initializeProjectTree(ctx)
	}
	// Both legacy writers must finish before the snapshot or start after its commit.
	c.routing.writeMu.Lock()
	defer c.routing.writeMu.Unlock()
	return c.host.WithLegacyDirectionFilingsLock(func() error {
		var done bool
		if _, err := settings.Setting(ctx, projectImportMarker+".removals", &done); err != nil {
			return err
		}
		if done {
			return c.initializeProjectTree(ctx)
		}
		var routing SessionRoutingConfig
		if _, err := settings.Setting(ctx, sessionRoutingKey, &routing); err != nil {
			return err
		}
		records, err := c.host.ReadLegacyDirectionFilings(ctx)
		if err != nil {
			return err
		}

		if err := c.initializeProjectTree(ctx); err != nil {
			return err
		}

		entries := c.projectImportEntries(records)
		removals := make([]db.ProjectRemoval, 0)
		for key, record := range records {
			if _, err := db.ResolveProjectSubject("session", key, nil); err == nil && !record.live {
				removals = append(removals, db.ProjectRemoval{SessionKey: key, At: record.changedAt})
			}
		}
		now := time.Now().UTC()
		return c.projectStore().ImportProjects(ctx, projectImportMarker,
			func(existing []assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
				return planProjectImport(routing.Projects, existing, now)
			},
			func(inserted []assistantwire.ProjectRecord) []db.ProjectFiling {
				return projectImportFilings(inserted, entries, now)
			}, removals)
	})
}

func planProjectImport(routing []RoutingProject, existing []assistantwire.ProjectID, now time.Time) ([]assistantwire.ProjectRecord, map[string]string) {
	projects := make([]assistantwire.ProjectRecord, 0, len(routing))
	failures := make(map[string]string)
	reserved := make(map[string]bool, len(existing)+len(routing))
	for _, id := range existing {
		reserved[string(id)] = true
	}
	// Keep existing slugs and exact legacy slugs available ahead of normalized aliases.
	for _, p := range routing {
		if projectadapt.ValidateProjectID(p.ID) == nil {
			reserved[p.ID] = true
		}
	}
	seen := make(map[string]bool, len(routing))
	for _, p := range routing {
		if seen[p.ID] || slices.Contains(existing, assistantwire.ProjectID(p.ID)) {
			failures[p.ID] = "project.id_conflict"
			continue
		}
		seen[p.ID] = true
		if p.ID == "" || p.ID == generalMasterTargetKey || strings.ContainsAny(p.ID, " \t\r\n") {
			failures[p.ID] = "project.invalid_id"
			continue
		}
		if len(existing)+len(projects) >= assistantwire.ProjectLimit {
			failures[p.ID] = "project.limit"
			continue
		}
		record := assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{
				ID: assistantwire.ProjectID(p.ID), Name: p.Name, Description: p.Description,
				MasterDirectionID: wireids.ConversationID(p.MasterID), DefaultPool: p.DefaultPoolID, Status: "active",
			},
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if projectadapt.ValidateProjectID(p.ID) != nil {
			record.ID = assistantwire.ProjectID(normalizeLegacyProjectID(p.ID, reserved))
			record.Aliases = []string{p.ID}
		}
		if !p.Enabled {
			record.Status = "paused"
		}
		record.Signals.Priority = p.Priority
		machine := cmp.Or(p.MachineID, sessionRouteMachineAll)
		for _, pattern := range p.Folders {
			record.Signals.Folders = append(record.Signals.Folders, assistantwire.ProjectFolder{MachineID: wireids.MachineID(machine), Pattern: pattern})
		}
		record, err := projectadapt.NormalizeProject(record)
		if err != nil {
			failures[p.ID] = err.Error()
			continue
		}
		reserved[string(record.ID)] = true
		projects = append(projects, record)
	}
	return projects, failures
}

func normalizeLegacyProjectID(original string, reserved map[string]bool) string {
	id := strings.ToLower(original)
	if !reserved[id] && projectadapt.ValidateProjectID(id) == nil {
		return id
	}
	base := fmt.Sprintf("legacy-%x", sha256.Sum256([]byte(original)))
	id = base
	for i := 2; reserved[id]; i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	return id
}

type projectImportEntry struct {
	subject db.ProjectSubject
	filing  LegacyDirectionFiling
}

func legacyDirectionFilingNewer(a, b LegacyDirectionFiling, canonicalID string) bool {
	if c := a.changedAt.Compare(b.changedAt); c != 0 {
		return c > 0
	}
	if (a.key == canonicalID) != (b.key == canonicalID) {
		return a.key == canonicalID
	}
	return a.key < b.key
}

func (c *Component) projectImportEntries(records map[string]LegacyDirectionFiling) map[assistantwire.ProjectSubjectID]projectImportEntry {
	entries := make(map[assistantwire.ProjectSubjectID]projectImportEntry, len(records))
	// Resolve aliases before the transaction and compare removals along with filings.
	for key, record := range records {
		subject, err := c.projectSubject("session", key)
		if err != nil {
			continue
		}
		_, id := subject.Canonical()
		record.key = key
		if old, ok := entries[id]; !ok || legacyDirectionFilingNewer(record, old.filing, string(id)) {
			entries[id] = projectImportEntry{subject: subject, filing: record}
		}
	}
	return entries
}

func projectImportFilings(imported []assistantwire.ProjectRecord, entries map[assistantwire.ProjectSubjectID]projectImportEntry, now time.Time) []db.ProjectFiling {
	masters := make(map[wireids.ConversationID][]assistantwire.ProjectID)
	for _, project := range imported {
		if project.MasterDirectionID != "" {
			masters[project.MasterDirectionID] = append(masters[project.MasterDirectionID], project.ID)
		}
	}

	filings := make([]db.ProjectFiling, 0, len(entries))
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[id]
		if !entry.filing.live {
			continue
		}
		a := assistantwire.ProjectAssignment{
			State: "held_out", Source: "import",
			Locked: true, Confidence: 1, UpdatedAt: cmp.Or(entry.filing.at, now),
		}
		if entry.filing.direction != "" {
			targets := masters[wireids.ConversationID(entry.filing.direction)]
			if len(targets) != 1 {
				continue
			}
			a.ProjectID, a.State = targets[0], "assigned"
		}
		filings = append(filings, entry.subject.Filing(a))
	}
	return filings
}
