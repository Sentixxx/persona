package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/wireids"
)

func normalizeLeaderSettings(in *assistantwire.LeaderSettings) (*assistantwire.LeaderSettings, error) {
	if in == nil {
		return nil, nil
	}
	out := *in
	out.MachineID = wireids.MachineID(strings.TrimSpace(out.MachineID.String()))
	out.Cwd = strings.TrimSpace(out.Cwd)
	out.Launcher = strings.TrimSpace(out.Launcher)
	out.Model = strings.TrimSpace(out.Model)
	out.Effort = strings.TrimSpace(out.Effort)
	out.PoolID = proto.ExecutionPoolID(strings.TrimSpace(out.PoolID.String()))
	if (out.Cwd != "" && out.Cwd != "~" && !path.IsAbs(out.Cwd) && !strings.HasPrefix(out.Cwd, "~/")) ||
		strings.ContainsAny(out.Cwd, "\x00\r\n") ||
		(out.Launcher != "" && (!shellcmd.NameRe.MatchString(out.Launcher) || proto.IsExternalLauncher(out.Launcher))) ||
		(out.Effort != "" && !slices.Contains(pickEfforts, out.Effort)) ||
		(out.PoolID != "" && !validPoolID(out.PoolID.String())) {
		return nil, i18n.Err("project.invalid_input")
	}
	if err := checkModelID(out.Model); err != nil {
		return nil, err
	}
	return &out, nil
}

// carryLegacyLeaderSettings keeps what a leader saved before pools (launcher, model, effort) across a save of next over
// prev that leaves the pool as it was, and drops it otherwise: a save never sets them (LeaderSettings).
func carryLegacyLeaderSettings(next, prev *assistantwire.LeaderSettings) {
	if next == nil {
		return
	}
	next.Launcher, next.Model, next.Effort = "", "", ""
	if prev != nil && prev.PoolID == next.PoolID {
		next.Launcher, next.Model, next.Effort = prev.Launcher, prev.Model, prev.Effort
	}
}

func (s *Service) projectManagerMachine(ctx context.Context, p assistantwire.ProjectRecord, node proto.SessionTreeNode) string {
	if node.ResumeHandle != "" {
		return s.canonical(sessiontree.RuntimeMachine(node))
	}
	if p.ManagerSettings != nil && p.ManagerSettings.MachineID != "" {
		return s.canonical(p.ManagerSettings.MachineID.String())
	}
	cfg := s.settings(ctx)
	return s.canonical(cmp.Or(cfg.MachineID, cfg.mainRouteMachine(), sessiontree.RuntimeMachine(node)))
}

func projectManagerDirectory(p assistantwire.ProjectRecord, machine, home string, rules []assistantwire.ProjectRule, sameMachine func(string, string) bool) string {
	if p.ManagerSettings != nil && p.ManagerSettings.Cwd != "" {
		return proto.ExpandHome(p.ManagerSettings.Cwd, home)
	}
	dir := func(folders []assistantwire.ProjectFolder) string {
		for _, folder := range folders {
			p := folder.Pattern
			if (folder.MachineID == "" || folder.MachineID == "*" || sameMachine(folder.MachineID.String(), machine)) &&
				!strings.ContainsAny(p, "*?[\\") && (path.IsAbs(p) || strings.HasPrefix(p, "~/")) {
				return proto.ExpandHome(p, home)
			}
		}
		return ""
	}
	for _, rule := range rules {
		if rule.Enabled && (rule.ProjectID == p.ID || (rule.NodeKey != "" && rule.NodeKey == p.NodeKey)) {
			if cwd := dir(rule.Conditions.Folders); cwd != "" {
				return cwd
			}
		}
	}
	return cmp.Or(dir(p.Signals.Folders), home)
}

func (s *Service) createProjectWithManager(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	if retiredProject(p) {
		return s.projectStore().CreateProject(ctx, p)
	}
	id := p.MasterDirectionID.String()
	cfg := s.settings(ctx)
	machine := s.canonical(cmp.Or(cfg.MachineID, cfg.mainRouteMachine()))
	if id != "" {
		if id == cfg.Main || id == cfg.BackgroundSupervisor || sessiontree.IsProjectSessionID(id) {
			return p, db.ErrProjectManagerBound
		}
		if general, err := s.projectStore().UnsortedProjectManager(ctx); err != nil || general == id {
			return p, cmp.Or(err, db.ErrProjectManagerBound)
		}
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return p, errDirectionUnavailable
		}
		if d.Outside != nil {
			return p, db.ErrProjectManagerBound
		}
		machine = cmp.Or(d.MachineID, machine)
		if slices.Contains(cfg.Leaders, id) {
			return s.projectStore().CreateProject(ctx, p)
		}
	}
	keepRuntime := false
	if id != "" && machine != "" {
		if live, ok := s.sessionTreeLiveSession(ctx, machine, id); ok {
			keepRuntime = live.Assistant && !live.IsDeleted() && !live.Archived
		}
	}
	if !keepRuntime && p.ManagerSettings != nil {
		machine = s.canonical(cmp.Or(p.ManagerSettings.MachineID.String(), machine))
	}
	return s.registerProjectManager(ctx, p, cmp.Or(id, newStartSessionID()), machine, keepRuntime)
}

func (s *Service) ensureProjectManager(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	if retiredProject(p) {
		return p, nil
	}
	id := p.MasterDirectionID.String()
	cfg, loaded := s.settingsLastGood(ctx)
	if !loaded {
		return p, errAssistantSettingsUnread
	}
	if id != "" && id != projectNodeKey(p.NodeKey).SessionID && slices.Contains(cfg.Leaders, id) {
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return p, errDirectionUnavailable
		}
		if d.Outside == nil {
			return p, nil
		}
	}
	machine := s.projectManagerMachine(ctx, p, proto.SessionTreeNode{})
	return s.registerProjectManager(ctx, p, newStartSessionID(), machine, false)
}

func (s *Service) reconcileProjectManagers(ctx context.Context) error {
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return err
	}
	var repairs error
	for _, p := range projects {
		_, err := s.ensureProjectManager(ctx, p)
		repairs = errors.Join(repairs, err)
	}
	return repairs
}

// registerProjectManager uses the same direction book and leader setting as
// promoted conversations. A bound leader's identity exists before its first turn.
func (s *Service) registerProjectManager(ctx context.Context, p assistantwire.ProjectRecord, id, machine string, keepRuntime bool) (assistantwire.ProjectRecord, error) {
	var saved assistantwire.ProjectRecord
	save := func(ctx context.Context, st Store, cfg Settings) error {
		b := &s.directions
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.directionsLocked(ctx) {
			return errDirectionUnavailable
		}
		next := maps.Clone(b.m)
		if next[id] == nil {
			next[id] = newRoutingDirection(p.Name, machine, time.Now().UTC())
		}
		values := map[string]any{settingsKey: cfg, directionsKey: next}
		var err error
		switch store := s.projectStore().(type) {
		case db.ProjectStore:
			saved, err = store.RegisterProjectManager(ctx, p, wireids.ConversationID(id), keepRuntime, values)
		case *projectBook:
			saved, err = store.registerManager(ctx, p, wireids.ConversationID(id), machine, keepRuntime, st, values)
		}
		if err == nil {
			b.m = next
		}
		return err
	}
	withoutStore := s.store() == nil
	mutate := func(cfg *Settings) error {
		if old := p.MasterDirectionID.String(); p.NodeKey != "" && old == projectNodeKey(p.NodeKey).SessionID {
			cfg.Leaders = slices.DeleteFunc(slices.Clone(cfg.Leaders), func(id string) bool { return id == old })
		}
		if !slices.Contains(cfg.Leaders, id) {
			cfg.Leaders = append(slices.Clone(cfg.Leaders), id)
		}
		if withoutStore {
			return save(ctx, nil, *cfg)
		}
		return nil
	}
	writer := save
	if withoutStore {
		writer = nil
	}
	_, err := s.updateSettingsSave(ctx, mutate, writer)
	if err != nil {
		return p, err
	}
	if s.hub != nil {
		s.settingsChanged(ctx)
		s.directionsSoon()
	}
	return saved, nil
}

func (b *projectBook) registerManager(ctx context.Context, p assistantwire.ProjectRecord, leader wireids.ConversationID,
	machine string, keepRuntime bool, st Store, values map[string]any,
) (assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	create := p.NodeKey == ""
	if !create {
		old := b.projects[p.ID]
		if old.Revision != p.Revision || old.MasterDirectionID != p.MasterDirectionID || retiredProject(old) {
			return p, db.ErrProjectConflict
		}
	}
	p.MasterDirectionID = leader
	if create {
		saved, err := b.createLocked(p)
		if err != nil {
			return p, err
		}
		p = saved
	}
	tree := b.tree
	key := projectNodeKey(p.NodeKey)
	if st != nil {
		var err error
		if atomic, ok := st.(interface {
			PutSettings(context.Context, map[string]any) error
		}); ok {
			err = atomic.PutSettings(ctx, values)
		} else {
			err = st.PutSetting(ctx, directionsKey, values[directionsKey])
			if err == nil {
				err = st.PutSetting(ctx, settingsKey, values[settingsKey])
			}
		}
		if err != nil {
			if create {
				delete(b.projects, p.ID)
				tree.mu.Lock()
				delete(tree.nodes, key)
				tree.mu.Unlock()
			}
			return p, err
		}
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	node := tree.nodes[key]
	if keepRuntime {
		node.RuntimeMachine = wireids.MachineID(machine)
	} else {
		if !create && node.ResumeHandle != "" {
			tree.events = append(tree.events, db.ProjectManagerReboundEvent(node))
		}
		for id, op := range tree.launches {
			if op.MachineID.String() == key.MachineID && op.SessionID.String() == key.SessionID &&
				(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
				op.Phase = assistantwire.SessionTreeLaunchFailed
				tree.launches[id] = op
			}
		}
		node.State, node.ResumeHandle, node.RuntimeMachine = proto.SessionTreeStateActive, "", ""
		node.Hibernated, node.Hibernating, node.HandoverPending = true, false, false
		node.HibernatedAt, node.RetryAfter = time.Time{}, time.Time{}
		node.RetryCount, node.RetryAnchor, node.LastError, node.LastErrorKind = 0, "", "", ""
		node.FinalFailureNotified, node.UpdatedAt = false, time.Now().UTC()
	}
	tree.nodes[key] = node
	if !create {
		p.Revision++
	}
	b.projects[p.ID] = cloneProject(p)
	return p, nil
}

// resumeProjectManager maps a project tree position to its bound leader.
func (s *Service) resumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	p, err := s.activeProjectForNode(ctx, node)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	oldID := p.MasterDirectionID
	p, err = s.ensureProjectManager(ctx, p)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	st := s.sessionTreeStore()
	if p.MasterDirectionID != oldID {
		current, err := st.SessionTreeGet(ctx, node.MachineID, node.SessionID)
		if err != nil || current == nil {
			return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
		}
		node = *current
	}
	if node.Hibernated && node.Hibernating || node.HandoverPending || node.State.Terminal() {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	machineID := s.projectManagerMachine(ctx, p, node)
	replaced := ""
	if !node.Hibernated && !node.Hibernating {
		if !s.projectManagerReachable(ctx, machineID) {
			return proto.SessionTreeNode{}, apierr.ErrOffline
		}
		if !s.leaderSessionGone(ctx, machineID, node.ResumeHandle) {
			return node, nil
		}
		// The handle names no conversation on its computer (it failed to start, or it is gone): cleared, with the
		// old handle kept in the project's history, and a new conversation starts on the current settings.
		s.logf("project %s: manager conversation %s is not on %s; starting a new one", p.ID, short(node.ResumeHandle), machineID)
		replaced = node.ResumeHandle
		if node, err = s.clearProjectManagerHandle(ctx, node); err != nil {
			return proto.SessionTreeNode{}, err
		}
		machineID = s.projectManagerMachine(ctx, p, node)
	}
	if node.Hibernated && s.boundProjectManagerLive(ctx, node) {
		if !s.projectManagerReachable(ctx, machineID) {
			return proto.SessionTreeNode{}, apierr.ErrOffline
		}
		no := false
		return st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, Hibernated: &no,
		}, node.UpdatedAt)
	}

	// A saved computer change applies when the leader next starts. The
	// previous conversation remains available on its original computer.
	old := node
	handle := node.ResumeHandle
	settings := assistantwire.LeaderSettings{}
	if p.ManagerSettings != nil {
		settings = *p.ManagerSettings
	}
	if settings.MachineID != "" {
		machineID = s.canonical(settings.MachineID.String())
	} else if handle == "" {
		// No computer of its own and no conversation yet: the leader's pool picks where it starts. A conversation
		// stays on its computer (projectManagerMachine): a pool never splits it across computers.
		if picked := s.leaderPoolMachine(ctx, settings); picked != "" {
			machineID = s.canonical(picked)
		}
	}
	if handle != "" && !s.physicalSameMachine(machineID, sessiontree.RuntimeMachine(node)) {
		handle = ""
	}
	machine, ok := s.sessionTreeDevice(ctx, machineID)
	if !ok || !machine.Reachable {
		return proto.SessionTreeNode{}, apierr.ErrOffline
	}
	rules, err := s.projectStore().ProjectRules(ctx)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	cwd := projectManagerDirectory(p, machine.ID, machine.Home, rules.Rules, s.physicalSameMachine)
	if node.Hibernated {
		node.RuntimeMachine = wireids.MachineID(machine.ID)
		node, err = st.SessionTreeClaimResume(ctx, node, s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
	}

	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	id := p.MasterDirectionID.String()
	startID := leaderPlacementStartID(id, machine.ID, 0)
	if old.ResumeHandle != "" {
		startID = leaderPlacementStartID(id, machine.ID, p.Revision)
	}
	if replaced != "" {
		startID = leaderReplacementStartID(leaderPlacementStartID(id, machine.ID, p.Revision), replaced)
	}
	sess, pin, startErr := s.startLeaderConversation(startCtx, id, settings, machine.ID, cwd, startID, handle, p.Description)
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelSave()
	no := false
	patch := proto.SessionTreeRuntimePatch{Machine: node.MachineID, Session: node.SessionID, Hibernating: &no}
	if startErr != nil {
		// Leaving the claim on uncertain delivery makes the retry use the
		// same start identity. A refusal releases the concurrency slot.
		if !startResultUnknown(startErr) && !sendUnknown(startErr) {
			yes := true
			patch.Hibernated = &yes
			_, _ = st.SessionTreePatchRuntime(saveCtx, patch, node.UpdatedAt)
		}
		return proto.SessionTreeNode{}, startErr
	}
	if err := s.recordLeaderSession(saveCtx, id, sess, pin); err != nil {
		return proto.SessionTreeNode{}, err
	}
	zero := time.Time{}
	runtimeMachine := wireids.MachineID(sess.MachineID)
	patch.ResumeHandle, patch.RuntimeMachine, patch.HibernatedAt = &sess.SessionID, &runtimeMachine, &zero
	var events []proto.SessionTreeEvent
	if old.ResumeHandle != "" && old.ResumeHandle != sess.SessionID {
		events = append(events, db.ProjectManagerReboundEvent(old))
	}
	node, err = st.SessionTreePatchRuntime(saveCtx, patch, node.UpdatedAt, events...)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if s.hub != nil {
		s.publish(saveCtx)
	}
	s.broadcastSessionTreeChanged(saveCtx)
	if err := s.confirmLeaderStart(startCtx, sess.MachineID, sess.SessionID); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return node, nil
}

// clearProjectManagerHandle takes a project manager whose conversation is not on its computer out of running: no
// handle, hibernated, with the old handle recorded in the project's history (as a rebinding does).
func (s *Service) clearProjectManagerHandle(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	empty, yes := "", true
	zero := time.Time{}
	return s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, ResumeHandle: &empty, Hibernated: &yes, HibernatedAt: &zero,
	}, node.UpdatedAt, db.ProjectManagerReboundEvent(node))
}

func (s *Service) nameProjectManager(ctx context.Context, p assistantwire.ProjectRecord) {
	d, exists, _ := s.directionSnapshot(ctx, p.MasterDirectionID.String())
	if exists && d.Name != p.Name {
		if err := s.setDirectionName(ctx, p.MasterDirectionID.String(), p.Name, directionByUser); err != nil {
			s.logf("name project leader %s: %v", p.ID, err)
		}
	}
}
