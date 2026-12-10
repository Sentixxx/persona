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

// leaderPurpose is the model purpose a leader with no pool or launcher of its own runs on: the main chat's, so a
// project manager or the General Master runs as the main Assistant does (its pool, then its model record).
const leaderPurpose = purposeMain

func leaderPlacementStartID(id, machine string, revision int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", id, machine, revision))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// leaderLaunchPin is the pool option a leader conversation was given: the same launcher, model and effort for as long
// as the conversation lasts, whatever a later resolve of the pool would pick, so a message can never move it to another
// agent kind. A change of the leader's pool (Pool differs) resolves again; so does a new conversation.
type leaderLaunchPin struct {
	Session   string `json:"session,omitempty"`
	Pool      string `json:"pool"`
	Machine   string `json:"machine,omitempty"`
	Candidate int    `json:"candidate"`
	Launcher  string `json:"launcher"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Speed     string `json:"speed,omitempty"`
}

// leaderPool is the node pool a leader runs on: its own, else the main chat's purpose pool (purposeLaunchPool of
// assistant.main): a leader with nothing of its own runs as the main Assistant does. own says it is the leader's own. A
// leader still holding a launcher of its own from before pools (legacy settings, no pool) keeps running it and follows
// no purpose pool.
func (s *Service) leaderPool(ctx context.Context, settings assistantwire.LeaderSettings) (pool string, own bool) {
	if settings.PoolID != "" {
		return settings.PoolID.String(), true
	}
	if settings.Launcher != "" {
		return "", false
	}
	return s.purposeLaunchPool(ctx, leaderPurpose), false
}

// leaderPoolMachine is the computer the leader's pool picks for a leader with no computer of its own and no
// conversation yet, "" when no pool runs it (the caller keeps its default).
func (s *Service) leaderPoolMachine(ctx context.Context, settings assistantwire.LeaderSettings) string {
	poolID, _ := s.leaderPool(ctx, settings)
	if poolID == "" {
		return ""
	}
	res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool: poolID, SpecOverride: proto.ExecutionSpec{Model: settings.Model, Effort: settings.Effort},
	}, s.lang(ctx))
	if err != nil || res.Kind != proto.ExecutionPoolNode || res.Verdict.Level == proto.CombinationBlocked {
		return ""
	}
	return res.Machine
}

// leaderStartParams is what a leader conversation on machine runs: its own pool, else the main chat's pool, else the
// main chat's model record (leaderPurpose). Legacy launcher, model and effort a leader saved before pools are honored:
// the launcher alone with no pool, the model and effort as the pool resolve's override, as a plan task's are
// (applyTaskPool). pin, when it is the current conversation's on the same pool and computer, is reused as it is;
// otherwise the pool is resolved and the option it picked is returned for the caller to pin.
func (s *Service) leaderStartParams(ctx context.Context, settings assistantwire.LeaderSettings, machine, cwd string, pin *leaderLaunchPin) (StartParams, *leaderLaunchPin, error) {
	p := StartParams{
		MachineID: machine, Cwd: cwd, Launcher: settings.Launcher, Model: settings.Model, Effort: settings.Effort,
		Purpose: leaderPurpose, Origin: OriginUser, RequireLauncher: settings.Launcher != "",
	}
	poolID, own := s.leaderPool(ctx, settings)
	if poolID == "" {
		return p, nil, nil
	}
	if pin == nil || pin.Pool != poolID || pin.Launcher == "" || !s.physicalSameMachine(pin.Machine, machine) {
		res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
			Pool: poolID, StickyMachine: machine, AllowedMachines: []string{machine},
			SpecOverride: proto.ExecutionSpec{Model: settings.Model, Effort: settings.Effort},
		}, s.lang(ctx))
		ready := err == nil && res.Kind == proto.ExecutionPoolNode && res.Verdict.Level != proto.CombinationBlocked &&
			res.Machine == machine && res.Launcher != ""
		if own && (!ready || res.Saturated) {
			if err != nil {
				return p, nil, err
			}
			return p, nil, sessiontree.ErrConcurrencyExceeded
		}
		if !ready {
			// An inherited pool that runs nothing here leaves the main chat's model configuration, as the purpose does.
			s.logf("leader on %s: pool %s runs nothing there (%v); using the main chat's model configuration", machine, poolID, err)
			return p, nil, nil
		}
		pin = &leaderLaunchPin{
			Pool: poolID, Machine: res.Machine, Candidate: res.Candidate, Launcher: res.Launcher,
			Model: cmp.Or(res.Verdict.WireModel, res.Spec.Model), Effort: poolEffort(res), Speed: res.Speed,
		}
	}
	p.Launcher, p.Model, p.Effort, p.ServiceTier, p.RequireLauncher = pin.Launcher, pin.Model, pin.Effort, pin.Speed, true
	return p, pin, nil
}

// leaderPin is direction lead's pin when it is conversation session's.
func (s *Service) leaderPin(ctx context.Context, lead, session string) *leaderLaunchPin {
	if lead == "" || session == "" {
		return nil
	}
	d, ok, _ := s.directionSnapshot(ctx, lead)
	if !ok || d.LaunchPin == nil || d.LaunchPin.Session != session {
		return nil
	}
	pin := *d.LaunchPin
	return &pin
}

// startLeaderConversation is the Assistant conversation start shared by every
// routing leader. An existing session uses the same model and placement logic.
// lead is the leader's direction ("" for one not made yet); the returned pin is
// for recordLeaderSession.
func (s *Service) startLeaderConversation(ctx context.Context, lead string, settings assistantwire.LeaderSettings, machine, cwd, startID, resumeID, text string) (proto.Session, *leaderLaunchPin, error) {
	if machine == "" {
		return proto.Session{}, nil, s.missingAssistantMachine(ctx)
	}
	if !s.projects().ProjectManagerReachable(ctx, machine) {
		return proto.Session{}, nil, apierr.ErrOffline
	}
	p, pin, err := s.leaderStartParams(ctx, settings, machine, cwd, s.leaderPin(ctx, lead, resumeID))
	if err != nil {
		return proto.Session{}, nil, err
	}
	own := settings.PoolID != "" || settings.Launcher != ""
	if p, pin, err = s.leaderRunnable(ctx, machine, p, pin, own); err != nil {
		return proto.Session{}, nil, err
	}
	if resumeID != "" && s.leaderSessionGone(ctx, machine, resumeID) {
		// The conversation is not on its computer (it never started, or it is gone): a new one starts, under an
		// identity of its own so the dead one is never answered back as "existed".
		s.logf("leader %s: conversation %s is not on %s; starting a new one", short(lead), short(resumeID), machine)
		startID, resumeID = leaderReplacementStartID(cmp.Or(startID, lead), resumeID), ""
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
	if err != nil {
		return sess, nil, err
	}
	s.noteLeaderStart(cmp.Or(sess.MachineID, machine), sess.SessionID)
	if pin != nil {
		next := *pin
		next.Session, next.Machine = sess.SessionID, cmp.Or(sess.MachineID, pin.Machine)
		pin = &next
	}
	return sess, pin, nil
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

func (s *Service) recordLeaderSession(ctx context.Context, id string, sess proto.Session, pin *leaderLaunchPin) error {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return errDirectionUnavailable
	}
	d := b.m[id]
	if d == nil || d.MachineID == sess.MachineID && d.SessionID == sess.SessionID && samePin(d.LaunchPin, pin) {
		return nil
	}
	next := *d
	next.MachineID, next.SessionID, next.LaunchPin = sess.MachineID, sess.SessionID, pin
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
	if normalized := s.supervisorID(id); slices.Contains(cfg.Leaders, normalized) {
		return normalized
	}
	return ""
}

// supervisorID uses the stable direction key for a leader's native runtime session.
// The runtime index is populated from recorded leader sessions, never caller input.
func (s *Service) supervisorID(id string) string {
	if alias, ok := s.directions.runtimeLeaders.Load(id); ok {
		return alias.(string)
	}
	return id
}

func (s *Service) sameSupervisor(a, b string) bool {
	return s.supervisorID(a) == s.supervisorID(b)
}

// supervisorTask gives legacy pure ownership predicates the same normalized IDs
// without changing the stored task or its supervision ledger.
func (s *Service) supervisorTask(t Todo) Todo {
	t.Origin = s.supervisorID(t.Origin)
	if t.Supervision != nil {
		v := *t.Supervision
		v.Supervisor = s.supervisorID(v.Supervisor)
		t.Supervision = &v
	}
	return t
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

func samePin(a, b *leaderLaunchPin) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// saveLeaderPin pins conversation pin.Session of direction lead to pin, a conversation started before pins were kept
// (or before the leader's pool changed) at its first message.
func (s *Service) saveLeaderPin(ctx context.Context, lead string, pin *leaderLaunchPin) {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return
	}
	d := b.m[lead]
	if d == nil || samePin(d.LaunchPin, pin) {
		return
	}
	next := *d
	next.LaunchPin = pin
	b.m[lead] = &next
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		b.m[lead] = d
		s.logf("leader %s: pin not saved: %v", lead, err)
	}
}

// applyLeaderSettings fills a message's params to leader lead's conversation sid on machine: the conversation's pinned
// pool option, or the leader's settings resolved now (and pinned for the messages after).
func (s *Service) applyLeaderSettings(ctx context.Context, lead, machine, sid string, settings assistantwire.LeaderSettings, p map[string]any) error {
	pin := s.leaderPin(ctx, lead, sid)
	launch, next, err := s.leaderStartParams(ctx, settings, machine, "", pin)
	if err != nil {
		return err
	}
	if next != nil && !samePin(pin, next) {
		pinned := *next
		pinned.Session = sid
		s.saveLeaderPin(ctx, lead, &pinned)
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
	return preservePermissionMode(p, func() error { return s.applyModel(withPoolMachine(ctx, machine), leaderPurpose, p) })
}
