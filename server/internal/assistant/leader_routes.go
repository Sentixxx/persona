package assistant

import (
	"cmp"
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) unsortedLeader(ctx context.Context) (*assistantwire.ProjectManager, *assistantwire.LeaderSettings, error) {
	id, err := s.projectStore().UnsortedProjectManager(ctx)
	if err != nil || id == "" {
		return nil, nil, err
	}
	d, _, loaded := s.directionSnapshot(ctx, id)
	if !loaded {
		return nil, nil, errDirectionUnavailable
	}
	cfg := s.settings(ctx)
	machine := cmp.Or(d.MachineID, cfg.MachineID, cfg.mainRouteMachine())
	session := cmp.Or(d.SessionID, id)
	live, exists := s.sessionTreeLiveSession(ctx, machine, session)
	state := assistantwire.ProjectManagerHibernated
	switch {
	case machine == "":
		state = assistantwire.ProjectManagerNeedsDevice
	case !s.projects().ProjectManagerReachable(ctx, machine):
		state = assistantwire.ProjectManagerOffline
	case exists && live.Assistant && !live.IsDeleted() && !live.Archived && live.Status != proto.StatusOffline && !stoppedAgent(live) &&
		s.leaderSessionBacked(ctx, machine, session):
		state = assistantwire.ProjectManagerRunning
	}
	settings := d.Settings
	if settings == nil {
		settings = &assistantwire.LeaderSettings{}
	}
	return &assistantwire.ProjectManager{
		DirectionID: wireids.ConversationID(id), Name: d.Name, MachineID: wireids.MachineID(machine),
		SessionID: wireids.SessionID(session), State: state,
	}, settings, nil
}

func (s *Service) updateUnsortedLeader(w http.ResponseWriter, r *http.Request, settings *assistantwire.LeaderSettings) {
	settings, err := projects.NormalizeLeaderSettings(settings)
	if err != nil || settings == nil {
		apierr.Write(w, http.StatusBadRequest, cmp.Or(err, i18n.Err("project.invalid_input")))
		return
	}
	ctx := r.Context()
	var manager *assistantwire.ProjectManager
	err = s.hierarchy().WithLifecycle(func() error {
		var previous *assistantwire.LeaderSettings
		manager, previous, err = s.unsortedLeader(ctx)
		if err == nil && manager == nil {
			err = db.ErrProjectNotFound
		}
		if err == nil {
			projects.CarryLegacyLeaderSettings(settings, previous)
			err = s.saveLeaderSettings(ctx, manager.DirectionID.String(), settings)
		}
		return err
	})
	if err != nil {
		s.projects().WriteProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"manager": manager, "manager_settings": settings})
}

func (s *Service) saveLeaderSettings(ctx context.Context, id string, settings *assistantwire.LeaderSettings) error {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return errDirectionUnavailable
	}
	old := b.m[id]
	if old == nil || old.Outside != nil {
		return db.ErrProjectNotFound
	}
	next := *old
	next.Settings = settings
	b.m[id] = &next
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		b.m[id] = old
		return err
	}
	return nil
}

func (s *Service) openUnsortedLeader(w http.ResponseWriter, r *http.Request) {
	manager, err := s.wakeUnsortedLeader(r.Context())
	if err != nil && s.projects().WriteLeaderOpenError(w, err) {
		return
	}
	if err != nil {
		s.projects().WriteProjectStoreError(w, err)
		return
	}
	apierr.WriteJSON(w, manager)
}

func (s *Service) wakeUnsortedLeader(ctx context.Context) (*assistantwire.ProjectManager, error) {
	var out *assistantwire.ProjectManager
	err := s.hierarchy().WithLifecycle(func() error {
		var err error
		out, err = s.wakeUnsortedLeaderLocked(ctx)
		return err
	})
	return out, err
}

func (s *Service) wakeUnsortedLeaderLocked(ctx context.Context) (*assistantwire.ProjectManager, error) {
	manager, settings, err := s.unsortedLeader(ctx)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, db.ErrProjectNotFound
	}
	if manager.State == assistantwire.ProjectManagerRunning {
		return manager, nil
	}
	overrides := *settings
	machineID := s.canonical(cmp.Or(overrides.MachineID.String(), manager.MachineID.String()))
	if overrides.MachineID == "" {
		// With no computer of its own and no conversation yet, the leader's pool picks where it starts; a
		// conversation stays where it runs (a pool never splits it across computers).
		if d, ok, _ := s.directionSnapshot(ctx, manager.DirectionID.String()); ok && d.MachineID == "" {
			if picked := s.leaderPoolMachine(ctx, overrides); picked != "" {
				machineID = s.canonical(picked)
			}
		}
	}
	machine, ok := s.sessionTreeDevice(ctx, machineID)
	if !ok || !machine.Reachable {
		return nil, apierr.ErrOffline
	}
	id, handle := manager.DirectionID.String(), manager.SessionID.String()
	if machine.ID != manager.MachineID.String() {
		handle = ""
	}
	cwd := proto.ExpandHome(cmp.Or(overrides.Cwd, machine.Home), machine.Home)
	sess, pin, err := s.startLeaderConversation(ctx, id, overrides, machine.ID, cwd, leaderPlacementStartID(id, machine.ID, 0), handle, "")
	if err == nil {
		err = s.recordLeaderSession(ctx, id, sess, pin)
	}
	if err == nil {
		err = s.confirmLeaderStart(ctx, sess.MachineID, sess.SessionID)
	}
	if err != nil {
		return nil, err
	}
	manager.MachineID, manager.SessionID, manager.State = wireids.MachineID(sess.MachineID), wireids.SessionID(sess.SessionID), assistantwire.ProjectManagerRunning
	return manager, nil
}

func (s *Service) directionMachines(ctx context.Context) map[string]string {
	out := make(map[string]string)
	s.directions.mu.Lock()
	if s.directionsLocked(ctx) {
		for id, direction := range s.directions.m {
			if direction != nil {
				out[id] = direction.MachineID
			}
		}
	}
	s.directions.mu.Unlock()
	return out
}
