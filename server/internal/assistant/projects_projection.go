package assistant

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type hideSessionTreeProjects struct{}

func (s *Service) sessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	if ctx.Value(hideSessionTreeProjects{}) != nil {
		return nil
	}
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) == 0 {
		return nil
	}

	names := make(map[assistantwire.ProjectID]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	subjects := make(map[sessiontree.NodeKey]db.ProjectSubject)
	allIDs := make(map[string]bool)
	add := func(machine, session string) {
		k := sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)}
		if _, seen := subjects[k]; seen {
			return
		}
		subject, err := s.projectSubject("session", runtimeListID(k.MachineID, k.SessionID))
		if err != nil {
			return
		}
		subjects[k] = subject
		for _, id := range subject.StorageIDs() {
			allIDs[id] = true
		}
	}
	for _, n := range nodes {
		add(n.MachineID, n.SessionID)
	}
	for _, ls := range live {
		add(ls.MachineID, ls.SessionID)
	}
	assignments := make(map[string]assistantwire.ProjectAssignment)
	removals := make(map[string]time.Time)
	for ids := range slices.Chunk(slices.Collect(maps.Keys(allIDs)), 512) {
		rows, removed, err := store.SessionProjectAssignments(ctx, ids)
		if err != nil {
			s.logf("project session tree memberships: %v", err)
			return nil
		}
		maps.Copy(assignments, rows)
		maps.Copy(removals, removed)
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeProject)
	for key, subject := range subjects {
		var removal time.Time
		ids := subject.StorageIDs()
		for _, id := range ids {
			if at := removals[id]; at.After(removal) {
				removal = at
			}
		}
		var rows []assistantwire.ProjectAssignment
		for _, id := range ids {
			if a, ok := assignments[id]; ok && !db.SuppressedImport(a, removal) {
				rows = append(rows, a)
			}
		}
		a, _ := subject.Reconcile(rows)
		if a.State == "assigned" {
			if name, ok := names[a.ProjectID]; ok {
				out[key] = proto.SessionTreeProject{ID: proto.SessionTreeProjectID(a.ProjectID), Name: name}
			}
		}
	}
	return out
}
