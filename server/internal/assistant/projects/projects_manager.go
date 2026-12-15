package projects

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/textfmt"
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
		(out.PoolID != "" && !execpoolhost.ValidPoolID(out.PoolID.String())) {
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

func (c *Component) projectManagerMachine(ctx context.Context, p assistantwire.ProjectRecord, node proto.SessionTreeNode) string {
	if node.ResumeHandle != "" {
		return c.host.Canonical(sessiontree.RuntimeMachine(node))
	}
	if p.ManagerSettings != nil && p.ManagerSettings.MachineID != "" {
		return c.host.Canonical(p.ManagerSettings.MachineID.String())
	}
	cfg := c.host.Settings(ctx)
	return c.host.Canonical(cmp.Or(cfg.machineID, cfg.mainRouteMachine, sessiontree.RuntimeMachine(node)))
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

func (c *Component) createProjectWithManager(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	if retiredProject(p) {
		return c.projectStore().CreateProject(ctx, p)
	}
	id := p.MasterDirectionID.String()
	cfg := c.host.Settings(ctx)
	machine := c.host.Canonical(cmp.Or(cfg.machineID, cfg.mainRouteMachine))
	if id != "" {
		if id == cfg.main || id == cfg.backgroundSupervisor || sessiontree.IsProjectSessionID(id) {
			return p, db.ErrProjectManagerBound
		}
		if general, err := c.projectStore().UnsortedProjectManager(ctx); err != nil || general == id {
			return p, cmp.Or(err, db.ErrProjectManagerBound)
		}
		d, _, err := c.host.DirectionSnapshot(ctx, id)
		if err != nil {
			return p, err
		}
		if d.outside {
			return p, db.ErrProjectManagerBound
		}
		machine = cmp.Or(d.machineID, machine)
		if slices.Contains(cfg.leaders, id) {
			return c.projectStore().CreateProject(ctx, p)
		}
	}
	keepRuntime := false
	if id != "" && machine != "" {
		if live, ok := c.sessionTreeLiveSession(ctx, machine, id); ok {
			keepRuntime = live.Assistant && !live.IsDeleted() && !live.Archived
		}
	}
	if !keepRuntime && p.ManagerSettings != nil {
		machine = c.host.Canonical(cmp.Or(p.ManagerSettings.MachineID.String(), machine))
	}
	return c.registerProjectManager(ctx, p, cmp.Or(id, newStartSessionID()), machine, keepRuntime)
}

func (c *Component) ensureProjectManager(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	if retiredProject(p) {
		return p, nil
	}
	id := p.MasterDirectionID.String()
	cfg, err := c.host.SettingsLastGood(ctx)
	if err != nil {
		return p, err
	}
	if id != "" && id != projectNodeKey(p.NodeKey).SessionID && slices.Contains(cfg.leaders, id) {
		d, _, err := c.host.DirectionSnapshot(ctx, id)
		if err != nil {
			return p, err
		}
		if !d.outside {
			if err := c.reconcileProjectManagerHandle(ctx, p, d); err != nil {
				return p, err
			}
			return p, nil
		}
	}
	machine := c.projectManagerMachine(ctx, p, proto.SessionTreeNode{})
	return c.registerProjectManager(ctx, p, newStartSessionID(), machine, false)
}

func (c *Component) reconcileProjectManagerHandle(ctx context.Context, p assistantwire.ProjectRecord, d DirectionView) error {
	if p.NodeKey == "" || retiredProject(p) {
		return nil
	}
	g := c.host.Graph()
	if g == nil {
		return nil
	}
	pn := projectNodeKey(p.NodeKey)
	node, err := getGraphTreeNode(ctx, g, pn.MachineID, pn.SessionID)
	if err != nil || node == nil || node.Kind != proto.SessionTreeKindProject {
		return err
	}
	id := strings.TrimSpace(p.MasterDirectionID.String())
	expectedMachine := c.host.Canonical(strings.TrimSpace(d.machineID))
	targetMachine := cmp.Or(expectedMachine, sessiontree.RuntimeMachine(*node))
	expectedHandle := strings.TrimSpace(d.sessionID)
	if expectedHandle == "" && id != "" && id != pn.SessionID && node.ResumeHandle != "" && node.ResumeHandle != id {
		live, found := c.sessionTreeLiveSession(ctx, targetMachine, id)
		if (found && live.Assistant && !live.IsDeleted() && !live.Archived) ||
			(targetMachine != "" && c.host.LeaderSessionBacked(ctx, targetMachine, id)) {
			expectedHandle = id
		}
	}
	if expectedHandle == "" || node.ResumeHandle == "" || node.ResumeHandle == expectedHandle {
		return nil
	}
	patch := proto.SessionTreeRuntimePatch{
		Machine:      node.MachineID,
		Session:      node.SessionID,
		ResumeHandle: &expectedHandle,
	}
	if expectedMachine != "" && expectedMachine != string(node.RuntimeMachine) {
		rm := wireids.MachineID(expectedMachine)
		patch.RuntimeMachine = &rm
	}
	patched, err := patchGraphRuntime(ctx, g, patch, node.UpdatedAt, db.ProjectManagerReboundEvent(*node))
	if err != nil {
		return err
	}
	c.syncProjectManagesEdge(ctx, p, cmp.Or(expectedMachine, sessiontree.RuntimeMachine(patched)), patched.ResumeHandle)
	return nil
}

func (c *Component) reconcileProjectManagers(ctx context.Context) error {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	projects, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return err
	}
	var repairs error
	for _, p := range projects {
		_, err := c.ensureProjectManager(ctx, p)
		repairs = errors.Join(repairs, err)
	}
	return repairs
}

// registerProjectManager uses the same direction book and leader setting as
// promoted conversations. A bound leader's identity exists before its first turn.
func (c *Component) registerProjectManager(ctx context.Context, p assistantwire.ProjectRecord, id, machine string, keepRuntime bool) (assistantwire.ProjectRecord, error) {
	var saved assistantwire.ProjectRecord
	dropOld := ""
	if old := p.MasterDirectionID.String(); p.NodeKey != "" && old == projectNodeKey(p.NodeKey).SessionID {
		dropOld = old
	}
	err := c.host.RegisterLeaderWithStore(ctx, id, dropOld, p.Name, machine,
		func(ctx context.Context, st platform.Store, values map[string]any) error {
			var perr error
			switch store := c.projectStore().(type) {
			case db.ProjectStore:
				saved, perr = store.RegisterProjectManager(ctx, p, wireids.ConversationID(id), keepRuntime, values)
			case *ProjectBook:
				saved, perr = store.registerManager(ctx, p, wireids.ConversationID(id), machine, keepRuntime, st, values)
			}
			return perr
		})
	if err != nil {
		return p, err
	}
	handle := ""
	if keepRuntime {
		handle = saved.MasterDirectionID.String()
	}
	c.syncProjectManagesEdge(ctx, saved, machine, handle)
	if c.host.HasHub() {
		c.host.SettingsChanged(ctx)
		c.host.DirectionsSoon()
	}
	return saved, nil
}

func (b *ProjectBook) registerManager(ctx context.Context, p assistantwire.ProjectRecord, leader wireids.ConversationID,
	machine string, keepRuntime bool, st platform.Store, values map[string]any,
) (assistantwire.ProjectRecord, error) {
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return p, err
	}
	var nodes map[sessiontree.NodeKey]proto.SessionTreeNode
	if p.NodeKey == "" {
		rootKey, nodes, err = b.ensureGraphRoot(ctx, g)
		if err != nil {
			return p, err
		}
	}
	create := p.NodeKey == ""

	b.mu.Lock()
	if !create {
		old := b.projects[p.ID]
		if old.Revision != p.Revision || old.MasterDirectionID != p.MasterDirectionID || retiredProject(old) {
			b.mu.Unlock()
			return p, db.ErrProjectConflict
		}
	}
	p.MasterDirectionID = leader
	var plannedNode proto.SessionTreeNode
	var parentKey sessiontree.NodeKey
	if create {
		var perr error
		p, plannedNode, parentKey, perr = b.planCreateLocked(p, rootKey, nodes)
		if perr != nil {
			b.mu.Unlock()
			return p, perr
		}
	}
	if st != nil {
		var serr error
		if atomic, ok := st.(interface {
			PutSettings(context.Context, map[string]any) error
		}); ok {
			serr = atomic.PutSettings(ctx, values)
		} else {
			serr = st.PutSetting(ctx, directionsKey, values[directionsKey])
			if serr == nil {
				serr = st.PutSetting(ctx, settingsKey, values[settingsKey])
			}
		}
		if serr != nil {
			if create {
				delete(b.projects, p.ID)
			}
			b.mu.Unlock()
			return p, serr
		}
	}
	if !create {
		p.Revision++
		b.projects[p.ID] = cloneProject(p)
	}
	b.mu.Unlock()

	key := projectNodeKey(p.NodeKey)
	if create {
		if keepRuntime {
			plannedNode.RuntimeMachine = wireids.MachineID(machine)
		} else {
			plannedNode.State, plannedNode.ResumeHandle, plannedNode.RuntimeMachine = proto.SessionTreeStateActive, "", ""
			plannedNode.Hibernated, plannedNode.Hibernating, plannedNode.HandoverPending = true, false, false
			plannedNode.HibernatedAt, plannedNode.RetryAfter = time.Time{}, time.Time{}
			plannedNode.RetryCount, plannedNode.RetryAnchor, plannedNode.LastError, plannedNode.LastErrorKind = 0, "", "", ""
			plannedNode.FinalFailureNotified, plannedNode.UpdatedAt = false, time.Now().UTC()
		}
		if err := commitProjectNode(ctx, g, plannedNode, parentKey); err != nil {
			b.mu.Lock()
			delete(b.projects, p.ID)
			b.mu.Unlock()
			return p, err
		}
		return p, nil
	}

	cur, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	if err != nil {
		return p, err
	}
	var node proto.SessionTreeNode
	if cur != nil {
		node = *cur
	} else {
		node = proto.SessionTreeNode{MachineID: key.MachineID, SessionID: key.SessionID, Kind: proto.SessionTreeKindProject}
	}
	var reboundEv *proto.SessionTreeEvent
	if keepRuntime {
		if node.ResumeHandle != "" && node.ResumeHandle != leader.String() {
			ev := db.ProjectManagerReboundEvent(node)
			reboundEv = &ev
		}
		node.ResumeHandle = leader.String()
		node.RuntimeMachine = wireids.MachineID(machine)
		node.UpdatedAt = time.Now().UTC()
	} else {
		if node.ResumeHandle != "" {
			ev := db.ProjectManagerReboundEvent(node)
			reboundEv = &ev
		}
		node.State, node.ResumeHandle, node.RuntimeMachine = proto.SessionTreeStateActive, "", ""
		node.Hibernated, node.Hibernating, node.HandoverPending = true, false, false
		node.HibernatedAt, node.RetryAfter = time.Time{}, time.Time{}
		node.RetryCount, node.RetryAnchor, node.LastError, node.LastErrorKind = 0, "", "", ""
		node.FinalFailureNotified, node.UpdatedAt = false, time.Now().UTC()
	}
	gn := nodegraph.GraphNodeFromSessionTreeNode(node, key == rootKey)
	if !keepRuntime {
		if gn.Labels == nil {
			gn.Labels = make(map[string]string)
		}
		gn.Labels["fail_launches"] = "true"
	}
	if _, err := g.UpsertNode(ctx, gn); err != nil {
		return p, err
	}
	if !keepRuntime {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:   nodegraphwire.LaunchesFailRequested,
			NodeID: nodegraphwire.SessionNodeID(key.MachineID, key.SessionID),
		})
	}
	if reboundEv != nil {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.TreeEventRecorded,
			NodeID:  nodegraphwire.SessionNodeID(key.MachineID, key.SessionID),
			Payload: nodegraph.MarshalSessionTreeEventPayload(*reboundEv),
		})
	}
	return p, nil
}

// resumeProjectManager maps a project tree position to its bound leader.
func (c *Component) resumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	p, err := c.activeProjectForNode(ctx, node)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	p, err = c.ensureProjectManager(ctx, p)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	g := c.host.Graph()
	if current, err := getGraphTreeNode(ctx, g, node.MachineID, node.SessionID); err != nil || current == nil {
		return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
	} else {
		node = *current
	}
	if node.Hibernated && node.Hibernating || node.HandoverPending || node.State.Terminal() {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	machineID := c.projectManagerMachine(ctx, p, node)
	replaced := ""
	if !node.Hibernated && !node.Hibernating {
		if !c.projectManagerReachable(ctx, machineID) {
			return proto.SessionTreeNode{}, apierr.ErrOffline
		}
		if !c.host.LeaderSessionGone(ctx, machineID, node.ResumeHandle) {
			c.syncProjectManagesEdge(ctx, p, machineID, node.ResumeHandle)
			return node, nil
		}
		// The handle names no conversation on its computer (it failed to start, or it is gone): cleared, with the
		// old handle kept in the project's history, and a new conversation starts on the current settings.
		c.host.Logf("project %s: manager conversation %s is not on %s; starting a new one", p.ID, textfmt.Short(node.ResumeHandle), machineID)
		replaced = node.ResumeHandle
		if node, err = c.clearProjectManagerHandle(ctx, node); err != nil {
			return proto.SessionTreeNode{}, err
		}
		machineID = c.projectManagerMachine(ctx, p, node)
	}
	if node.Hibernated && c.boundProjectManagerLive(ctx, node) {
		if !c.projectManagerReachable(ctx, machineID) {
			return proto.SessionTreeNode{}, apierr.ErrOffline
		}
		no := false
		resumed, err := patchGraphRuntime(ctx, g, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, Hibernated: &no,
		}, node.UpdatedAt)
		if err == nil {
			c.syncProjectManagesEdge(ctx, p, sessiontree.RuntimeMachine(resumed), resumed.ResumeHandle)
		}
		return resumed, err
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
		machineID = c.host.Canonical(settings.MachineID.String())
	} else if handle == "" {
		// No computer of its own and no conversation yet: the leader's pool picks where it starts. A conversation
		// stays on its computer (projectManagerMachine): a pool never splits it across computers.
		if picked := c.host.LeaderPoolMachine(ctx, settings); picked != "" {
			machineID = c.host.Canonical(picked)
		}
	}
	if handle != "" && !c.host.PhysicalSameMachine(machineID, sessiontree.RuntimeMachine(node)) {
		handle = ""
	}
	machine, ok := c.sessionTreeDevice(ctx, machineID)
	if !ok || !machine.Reachable {
		return proto.SessionTreeNode{}, apierr.ErrOffline
	}
	rules, err := c.projectStore().ProjectRules(ctx)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	cwd := projectManagerDirectory(p, machine.ID, machine.Home, rules.Rules, c.host.PhysicalSameMachine)
	if node.Hibernated {
		node.RuntimeMachine = wireids.MachineID(machine.ID)
		node, err = claimGraphResume(ctx, g, node, c.host.Settings(ctx).effectiveMaxLiveChildren())
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
	}

	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.StartTimeout())
	defer cancel()
	id := p.MasterDirectionID.String()
	startID := leaderPlacementStartID(id, machine.ID, 0)
	if old.ResumeHandle != "" {
		startID = leaderPlacementStartID(id, machine.ID, p.Revision)
	}
	if replaced != "" {
		startID = leaderReplacementStartID(leaderPlacementStartID(id, machine.ID, p.Revision), replaced)
	}
	sess, pin, startErr := c.host.StartLeaderConversation(startCtx, id, settings, machine.ID, cwd, startID, handle, p.Description)
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelSave()
	no := false
	patch := proto.SessionTreeRuntimePatch{Machine: node.MachineID, Session: node.SessionID, Hibernating: &no}
	if startErr != nil {
		// Leaving the claim on uncertain delivery makes the retry use the
		// same start identity. A refusal releases the concurrency slot.
		if !c.host.StartResultUnknown(startErr) && !c.host.SendUnknown(startErr) {
			yes := true
			patch.Hibernated = &yes
			_, _ = patchGraphRuntime(saveCtx, g, patch, node.UpdatedAt)
		}
		return proto.SessionTreeNode{}, startErr
	}
	if err := c.host.RecordLeaderSession(saveCtx, id, sess, pin); err != nil {
		return proto.SessionTreeNode{}, err
	}
	zero := time.Time{}
	runtimeMachine := wireids.MachineID(sess.MachineID)
	patch.ResumeHandle, patch.RuntimeMachine, patch.HibernatedAt = &sess.SessionID, &runtimeMachine, &zero
	var events []proto.SessionTreeEvent
	if old.ResumeHandle != "" && old.ResumeHandle != sess.SessionID {
		events = append(events, db.ProjectManagerReboundEvent(old))
	}
	node, err = patchGraphRuntime(saveCtx, g, patch, node.UpdatedAt, events...)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	c.syncProjectManagesEdge(saveCtx, p, sess.MachineID, sess.SessionID)
	if c.host.HasHub() {
		c.host.Publish(saveCtx)
	}
	c.broadcastTreeChanged(saveCtx)
	if err := c.host.ConfirmLeaderStart(startCtx, sess.MachineID, sess.SessionID); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return node, nil
}

// clearProjectManagerHandle takes a project manager whose conversation is not on its computer out of running: no
// handle, hibernated, with the old handle recorded in the project's history (as a rebinding does).
func (c *Component) clearProjectManagerHandle(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	empty, yes := "", true
	zero := time.Time{}
	return patchGraphRuntime(ctx, c.host.Graph(), proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, ResumeHandle: &empty, Hibernated: &yes, HibernatedAt: &zero,
	}, node.UpdatedAt, db.ProjectManagerReboundEvent(node))
}

func (c *Component) nameProjectManager(ctx context.Context, p assistantwire.ProjectRecord) {
	d, exists, err := c.host.DirectionSnapshot(ctx, p.MasterDirectionID.String())
	if err == nil && exists && d.name != p.Name {
		if err := c.host.SetDirectionName(ctx, p.MasterDirectionID.String(), p.Name); err != nil {
			c.host.Logf("name project leader %s: %v", p.ID, err)
		}
	}
}
