package projectadapt_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func TestNormalizeProject(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*assistantwire.ProjectRecord)
		code   string
	}{
		{"valid", func(*assistantwire.ProjectRecord) {}, ""},
		{"80 runes", func(p *assistantwire.ProjectRecord) { p.Name = strings.Repeat("é", 80) }, ""},
		{"81 runes", func(p *assistantwire.ProjectRecord) { p.Name = strings.Repeat("é", 81) }, "project.invalid_name"},
		{"blank name", func(p *assistantwire.ProjectRecord) { p.Name = " " }, "project.invalid_name"},
		{"reserved ID", func(p *assistantwire.ProjectRecord) { p.ID = "general" }, "project.invalid_id"},
		{"bad glob", func(p *assistantwire.ProjectRecord) { p.Signals.Folders[0].Pattern = "/work/[" }, "project.invalid_folder_pattern"},
		{"wide glob", func(p *assistantwire.ProjectRecord) { p.Signals.Folders[0].Pattern = "/*" }, "project.invalid_folder_pattern"},
		{"merged", func(p *assistantwire.ProjectRecord) { p.Status, p.MergedInto = "merged", "other" }, ""},
		{"merge needs target", func(p *assistantwire.ProjectRecord) { p.Status = "merged" }, "project.invalid_merge_target"},
		{"self parent", func(p *assistantwire.ProjectRecord) { p.ParentID = p.ID }, "project.self_parent"},
		{"unknown status", func(p *assistantwire.ProjectRecord) { p.Status = "unknown" }, "project.invalid_status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := assistantwire.ProjectRecord{
				ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: " Planning ", Status: "active",
					Signals: assistantwire.ProjectSignals{Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: " ~/work/ "}}}},
				Revision: 1, CreatedAt: now, UpdatedAt: now,
			}
			tc.change(&p)
			got, err := projectadapt.NormalizeProject(p)
			if tc.code != "" {
				if err == nil || err.Error() != tc.code {
					t.Fatalf("got error %v, want %s", err, tc.code)
				}
				return
			}
			if err != nil || got.Name != strings.TrimSpace(p.Name) || got.Signals.Folders[0].Pattern != "~/work" ||
				got.MergedInto != p.MergedInto || got.CreatedAt != now {
				t.Fatalf("normalized record %+v, error %v", got, err)
			}
		})
	}
}

func TestApplyPreservesUnchangedTimestampAndRefusesDifferentSubject(t *testing.T) {
	old := assistantwire.ProjectAssignment{
		SubjectKind: "todo", SubjectID: "todo", ProjectID: "work", State: "assigned", Source: "user",
		Locked: true, Confidence: 1, UpdatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	}
	proposed := old
	proposed.Locked = false
	proposed.UpdatedAt = old.UpdatedAt.Add(time.Hour)
	got, err := projectadapt.Apply(&old, proposed)
	if err != nil || got.Changed || !reflect.DeepEqual(got.Assignment, old) {
		t.Fatalf("got %+v, %v", got, err)
	}
	proposed.SubjectID = "other"
	if _, err := projectadapt.Apply(&old, proposed); err == nil {
		t.Fatal("accepted a proposal for a different subject")
	}
}
