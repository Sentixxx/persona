package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type leaderResumeSession struct{}

func leaderPlacementStartID(id, machine string, revision int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", id, machine, revision))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func (s *Service) leaderStartParams(ctx context.Context, settings assistantwire.LeaderSettings, machine, cwd string) (StartParams, error) {
	p := StartParams{
		MachineID: machine, Cwd: cwd, Launcher: settings.Launcher, Model: settings.Model, Effort: settings.Effort,
		Purpose: purposeSupervise, Origin: OriginUser, RequireLauncher: settings.Launcher != "",
	}
	if settings.PoolID == "" {
		return p, nil
	}
	res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool: settings.PoolID.String(), StickyMachine: machine, AllowedMachines: []string{machine},
	}, s.lang(ctx))
	if err != nil {
		return p, err
	}
	if res.Kind != proto.ExecutionPoolNode || res.Saturated || res.Verdict.Level == proto.CombinationBlocked || res.Machine != machine {
		return p, sessiontree.ErrConcurrencyExceeded
	}
	p.Launcher = res.Launcher
	p.Model = cmp.Or(res.Verdict.WireModel, res.Spec.Model)
	p.Effort = cmp.Or(res.Verdict.WireEffort, res.Spec.Effort)
	p.ServiceTier, p.RequireLauncher = res.Speed, true
	return p, nil
}

// startLeaderConversation is the Assistant conversation start shared by every
// routing leader. An existing session uses the same model and placement logic.
func (s *Service) startLeaderConversation(ctx context.Context, settings assistantwire.LeaderSettings, machine, cwd, startID, resumeID, text string) (proto.Session, error) {
	if machine == "" {
		return proto.Session{}, s.missingAssistantMachine(ctx)
	}
	if !s.projectManagerReachable(ctx, machine) {
		return proto.Session{}, apierr.ErrOffline
	}
	p, err := s.leaderStartParams(ctx, settings, machine, cwd)
	if err != nil {
		return proto.Session{}, err
	}
	p.Text, p.NewSessionID, p.Untitled = text, startID, startID != "" || resumeID != ""
	ctx = context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleLeader())
	if resumeID != "" && s.leaderNeedsNewSession(ctx, p, resumeID) {
		resumeID = ""
	}
	if resumeID != "" {
		p.NewSessionID, p.Text = "", ""
		ctx = context.WithValue(ctx, leaderResumeSession{}, resumeID)
	}
	sess, err := s.Start(ctx, p)
	if err == nil && sess.SessionID == "" {
		err = sessiontree.ErrInvalidState
	}
	return sess, err
}

func (s *Service) leaderNeedsNewSession(ctx context.Context, p StartParams, id string) bool {
	previous, ok := s.session(ctx, p.MachineID, id)
	if !ok {
		return false
	}
	if p.Cwd != "" && previous.Cwd != "" && path.Clean(p.Cwd) != path.Clean(previous.Cwd) {
		return true
	}
	launcher := p.Launcher
	if launcher == "" {
		if model, err := s.resolveModel(ctx, p.Purpose); err == nil {
			launcher, _ = strings.CutPrefix(model.Provider, "launcher.")
		}
	}
	current, desired := assistantKind(previous.Agent), assistantKind(s.launcherAgent(ctx, p.MachineID, launcher))
	return current != "" && desired != "" && current != desired
}

func (s *Service) recordLeaderSession(ctx context.Context, id string, sess proto.Session) error {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return errDirectionUnavailable
	}
	d := b.m[id]
	if d == nil || d.MachineID == sess.MachineID && d.SessionID == sess.SessionID {
		return nil
	}
	next := *d
	next.MachineID, next.SessionID = sess.MachineID, sess.SessionID
	b.m[id] = &next
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		b.m[id] = d
		return err
	}
	if d.SessionID != "" && d.SessionID != id {
		b.runtimeLeaders.Delete(d.SessionID)
	}
	if sess.SessionID != id {
		b.runtimeLeaders.Store(sess.SessionID, id)
	}
	return nil
}

// leaderDirectionID resolves the native session of a leader to its stable direction ID.
func (s *Service) leaderDirectionID(_ context.Context, cfg Settings, id string) string {
	if id == "" || id == cfg.Main {
		return ""
	}
	if slices.Contains(cfg.Leaders, id) {
		return id
	}
	if alias, ok := s.directions.runtimeLeaders.Load(id); ok && slices.Contains(cfg.Leaders, alias.(string)) {
		return alias.(string)
	}
	return ""
}

// leaderSettings finds the same overrides for a leader regardless of the routing
// rule that designates it. A project keeps its overrides on the bound node.
func (s *Service) leaderSettings(ctx context.Context, id string) (*assistantwire.LeaderSettings, error) {
	d, _, loaded := s.directionSnapshot(ctx, id)
	if !loaded {
		return nil, errDirectionUnavailable
	}
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.MasterDirectionID.String() == id {
			if p.ManagerSettings == nil && d.SessionID != "" {
				return &assistantwire.LeaderSettings{}, nil
			}
			return p.ManagerSettings, nil
		}
	}
	return d.Settings, nil
}

func (s *Service) applyLeaderSettings(ctx context.Context, machine string, settings assistantwire.LeaderSettings, p map[string]any) error {
	launch, err := s.leaderStartParams(ctx, settings, machine, "")
	if err != nil {
		return err
	}
	if launch.Launcher != "" {
		p["launcher"] = launch.Launcher
	}
	if launch.Model != "" {
		p["model"] = launch.Model
	}
	if launch.Effort != "" {
		p["effort"] = launch.Effort
	}
	if launch.ServiceTier != "" {
		p["service_tier"] = launch.ServiceTier
	}
	return preservePermissionMode(p, func() error { return s.applyModel(ctx, purposeSupervise, p) })
}
