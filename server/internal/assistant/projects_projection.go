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
	keys := make([]sessiontree.NodeKey, 0, len(nodes)+len(live))
	for _, n := range nodes {
		keys = append(keys, sessiontree.NodeKey{MachineID: n.MachineID, SessionID: n.SessionID})
	}
	for _, ls := range live {
		keys = append(keys, sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID})
	}
	memberships, err := s.assignedSessionProjects(ctx, store, keys)
	if err != nil {
		s.logf("project session tree memberships: %v", err)
		return nil
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeProject, len(memberships))
	for key, id := range memberships {
		if name, ok := names[id]; ok {
			out[key] = proto.SessionTreeProject{ID: proto.SessionTreeProjectID(id), Name: name}
		}
	}
	return out
}

func (s *Service) assignedSessionProjects(ctx context.Context, store projectStore, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]assistantwire.ProjectID, error) {
	subjects := make(map[sessiontree.NodeKey]db.ProjectSubject, len(keys))
	allIDs := make(map[string]bool)
	for _, key := range keys {
		key.MachineID, key.SessionID = strings.TrimSpace(key.MachineID), strings.TrimSpace(key.SessionID)
		if _, seen := subjects[key]; seen {
			continue
		}
		subject, err := s.projectSubject("session", runtimeListID(key.MachineID, key.SessionID))
		if err != nil {
			continue
		}
		subjects[key] = subject
		for _, id := range subject.StorageIDs() {
			allIDs[id] = true
		}
	}
	assignments := make(map[string]assistantwire.ProjectAssignment)
	removals := make(map[string]time.Time)
	for ids := range slices.Chunk(slices.Collect(maps.Keys(allIDs)), 512) {
		rows, removed, err := store.SessionProjectAssignments(ctx, ids)
		if err != nil {
			return nil, err
		}
		maps.Copy(assignments, rows)
		maps.Copy(removals, removed)
	}
	out := make(map[sessiontree.NodeKey]assistantwire.ProjectID)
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
			out[key] = a.ProjectID
		}
	}
	return out, nil
}

func (s *Service) loadSessionProjectRoutes(ctx context.Context, snap *sessionRoutingSnapshot, machine string, sessions []proto.Session) {
	snap.sessionProjects = make(map[string]assistantwire.ProjectID)
	if len(snap.activeLeaders) == 0 || len(sessions) == 0 {
		return
	}
	store := s.projectStore()
	if snap.routingProjects == nil {
		projects, err := store.ListProjects(ctx)
		if err != nil {
			s.logf("session routing projects: %v", err)
			return
		}
		snap.routingProjects = make(map[assistantwire.ProjectID]assistantwire.ProjectRecord)
		for _, project := range projects {
			if snap.activeLeaders[string(project.MasterDirectionID)] {
				snap.routingProjects[project.ID] = project
			}
		}
	}
	if len(snap.routingProjects) == 0 {
		return
	}
	keys := make([]sessiontree.NodeKey, 0, len(sessions))
	for _, session := range sessions {
		if !session.Assistant && !session.IsDeleted() && session.SessionID != "" {
			keys = append(keys, sessiontree.NodeKey{MachineID: machine, SessionID: session.SessionID})
		}
	}
	memberships, err := s.assignedSessionProjects(ctx, store, keys)
	if err != nil {
		s.logf("session routing project memberships: %v", err)
		return
	}
	for key, id := range memberships {
		snap.sessionProjects[key.SessionID] = id
	}
}
