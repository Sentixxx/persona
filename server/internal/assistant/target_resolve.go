package assistant

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Which conversation a chat message resolves to (moved out of feishu_route.go, #13404).

// botAllowed says, in l, why the chat may not send to t now (nil: it may).
func botAllowed(l i18n.Lang, f FeishuFeatures, t botTarget) error {
	switch {
	case t.Kind == assistantwire.ChatLeader:
		return nil
	case t.Agent() && !f.Agents:
		return errors.New(i18n.T(l, "assistant-feishu.agents_off"))
	case !t.Agent() && !f.Main:
		if f.Agents {
			return errors.New(i18n.T(l, "assistant-feishu.main_off_agents_on"))
		}
		return errors.New(i18n.T(l, "assistant-feishu.chat_off"))
	}
	return nil
}

// resolvedTarget is a target as it is now: the machine and conversation, and what to call it.
type resolvedTarget struct {
	machine     string
	machineName string
	session     proto.Session
	label       string
	secondary   string
	main        bool
	isNew       bool // no conversation yet: the message starts one
}

func (s *Service) channelStartMachine(ctx context.Context, message channel.Message, fallback string) (Device, error) {
	online := make(map[string]Device)
	for _, device := range s.devices(ctx) {
		if device.Reachable && device.ID != "" {
			online[device.ID] = device
		}
	}
	if preferred, ok := online[strings.TrimSpace(message.MachineID)]; ok {
		return preferred, nil
	}
	candidates := make(map[string]bool)
	var unmeasured Device
	for _, raw := range message.CandidateMachines {
		device, ok := online[strings.TrimSpace(raw)]
		if !ok {
			continue
		}
		candidates[device.ID] = true
		if _, managed, _ := s.machineFacts(device.ID); !managed && unmeasured.ID == "" {
			unmeasured = device
		}
	}
	if len(candidates) > 0 {
		if device, ok := s.recommendMachine(ctx, "", func(device Device) bool { return candidates[device.ID] }); ok {
			return device, nil
		}
		if unmeasured.ID != "" {
			return unmeasured, nil
		}
		return Device{}, errChannelPlacement
	}
	if device, ok := online[fallback]; ok {
		return device, nil
	}
	return Device{}, errors.New(i18n.T(s.botLang(ctx), "assistant-channels_plugin.machine_gone"))
}

var errChannelPlacement = errors.New("the channel cannot start on this computer under the current execution policy")

func (s *Service) channelStartPool(ctx context.Context, device Device) (string, string, error) {
	record, err := s.modelRecord(ctx, purposeMain)
	if err != nil {
		return "", "", err
	}
	pool := record.Pool.String()
	var directory string
	for _, machine := range distinctStrings([]string{s.settings(ctx).MachineID, device.ID}) {
		target, ok := s.device(ctx, machine)
		if !ok {
			return "", "", errChannelPlacement
		}
		directory = path.Join(target.Home, s.assistantRel())
		if target.DataDir != "" {
			directory = path.Join(target.DataDir, identity.AssistantDirName(s.id))
		}
		route, allowed := s.resolveProjectPlacement(ctx, directory)
		if route != nil && (route.Zone != "" || len(route.Machines) > 0) && !slices.Contains(allowed, device.ID) {
			return "", "", errChannelPlacement
		}
		routed := s.routedPoolForWork(ctx, machine, directory, "")
		if route != nil && route.DefaultPool != "" && routed != route.DefaultPool.String() {
			return "", "", errChannelPlacement
		}
		if routed != "" {
			if pool != "" && pool != routed {
				return "", "", errChannelPlacement
			}
			pool = routed
		}
		if pool == "" {
			if options, managed := s.nodePoolLaunchersOn(ctx, machine); managed {
				binding, err := s.resolveModel(ctx, "assistant")
				if err != nil {
					return "", "", err
				}
				for _, option := range options {
					if launcherProvider(option.name) == binding.Provider {
						pool = option.poolID
						break
					}
				}
				if pool == "" {
					return "", "", errChannelPlacement
				}
			}
		}
	}
	return pool, directory, nil
}

func (s *Service) channelStartDefaults(ctx context.Context, target *resolvedTarget, start *channelFirstTurn, message channel.Message) error {
	device, err := s.channelStartMachine(ctx, message, target.machine)
	if err != nil {
		return err
	}
	pool, directory, err := s.channelStartPool(ctx, device)
	if err != nil {
		return err
	}
	start.Placement = true
	if pool == "" {
		start.Pick, err = s.channelStartModel(ctx, device.ID, message.Tier)
		if err != nil {
			return err
		}
	}
	if err := s.checkChannelPlacement(ctx, device, pool, directory, start, false); err != nil {
		return err
	}
	target.machine, target.machineName = device.ID, device.Name
	return nil
}

func (s *Service) checkChannelPlacement(ctx context.Context, device Device, pool, directory string, start *channelFirstTurn, replay bool) error {
	if !device.Reachable || device.ID == "" {
		return errChannelPlacement
	}
	if err := s.enforcePlacementMachineVerdict(ctx, &PlanTask{Machine: device.ID}, device.ID, false); err != nil {
		return err
	}
	if replay && start.Pool != pool {
		return errChannelPlacement
	}
	var poolMode string
	if pool != "" {
		result, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
			Pool: pool, Project: directory, StickyMachine: device.ID, AllowedMachines: []string{device.ID},
		}, s.lang(ctx))
		if err != nil {
			return err
		}
		if result.Kind != proto.ExecutionPoolNode || result.Saturated || result.Machine != device.ID || result.Launcher == "" ||
			result.Verdict.Level == proto.CombinationBlocked {
			return errChannelPlacement
		}
		poolMode = result.PermissionMode
		pick := TierCandidate{Launcher: result.Launcher, Model: cmp.Or(result.Verdict.WireModel, result.Spec.Model), Effort: poolEffort(result)}
		if replay && (start.Pick == nil || *start.Pick != pick) {
			return errChannelPlacement
		}
		start.Pool, start.Pick = pool, &pick
	}
	if pick := start.Pick; pick != nil {
		binding, err := s.resolveModel(ctx, "assistant")
		if err != nil {
			return err
		}
		mode := cmp.Or(binding.PermissionMode, s.settings(ctx).DefaultPermissionMode, proto.ModeBypass)
		if poolMode != "" && poolMode != mode && poolMode != proto.ModeBypass {
			if mode != proto.ModeBypass {
				return errChannelPlacement
			}
			mode = poolMode
		}
		if mode != proto.ModeBypass && !s.startPermissionModeSupported(ctx, device.ID, pick.Launcher, mode) {
			return errChannelPlacement
		}
		start.permissionMode = mode
	}
	return nil
}

func (s *Service) resolveBotTarget(ctx context.Context, t botTarget) (resolvedTarget, error) {
	l := s.botLang(ctx)
	switch t.Kind {
	case assistantwire.ChatLeader:
		return s.resolveBotLeader(ctx, t.Project)
	case targetAgent:
		d, sess, err := s.findAgent(ctx, t.MachineID, t.SessionID)
		if err != nil {
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_not_found", i18n.Args{"id": short(t.SessionID)}))
		}
		if sess.SourceKind != "" && (sess.Capabilities == nil || !sess.Capabilities.Send) {
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_read_only", i18n.Args{"reason": sess.ReadOnlyReason}))
		}
		if stoppedAgent(sess) { // read-only (#4754)
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.agent_stopped"))
		}
		label, secondary := feishuSessionNames(sess, s.useHerdrTabName(ctx))
		return resolvedTarget{machine: d.ID, machineName: d.Name, session: sess, label: label + " · " + d.Name, secondary: secondary}, nil
	default:
		cfg := s.settings(ctx)
		d, ok := s.device(ctx, cfg.MachineID)
		if !ok {
			return resolvedTarget{}, errors.New(i18n.T(l, "assistant-feishu.no_assistant_machine"))
		}
		sid := t.SessionID
		if t.Kind == targetMain {
			sid = cfg.Main
		}
		r := resolvedTarget{machine: d.ID, machineName: d.Name, main: sid != "" && sid == cfg.Main}
		if sid == "" {
			if t.Kind == targetPersona && t.Space != "" && !s.taskSpaceAllowed(ctx, t.Space) {
				return resolvedTarget{}, errors.New(i18n.T(l, "assistant-schedule.unknown_space"))
			}
			r.isNew, r.main, r.label = true, t.Kind == targetMain, i18n.T(l, "assistant-feishu.new_chat")
			if r.main {
				r.label = i18n.T(l, "assistant-feishu.main_chat")
			} else if t.Space != "" {
				r.label = t.Space
			}
			return r, nil
		}
		sess, _ := s.session(ctx, d.ID, sid)
		sess.SessionID, sess.MachineID = sid, d.ID
		r.session = sess
		r.label = conversationName(sess, cfg.Main)
		return r, nil
	}
}

func (s *Service) resolveBotLeader(ctx context.Context, project string) (resolvedTarget, error) {
	lang := s.botLang(ctx)
	var machine, session, label string
	if project == "unsorted" {
		leader, err := s.wakeUnsortedLeader(ctx)
		if err != nil {
			return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.general_unavailable"))
		}
		machine, session, label = leader.MachineID.String(), leader.SessionID.String(), leader.Name
	} else {
		record, err := s.projectStore().GetProject(ctx, assistantwire.ProjectID(project))
		if errors.Is(err, db.ErrProjectNotFound) || project == "" {
			return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.project_missing"))
		}
		if err != nil {
			return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.leader_unavailable"))
		}
		if record.Status != "active" || record.MergedInto != "" {
			return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.project_inactive"))
		}
		node, err := s.projects().ActivateProject(ctx, record)
		if err != nil {
			return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.leader_unavailable"))
		}
		machine, session, label = sessiontree.RuntimeMachine(node), node.ResumeHandle, record.Name
	}
	if machine == "" || session == "" {
		return resolvedTarget{}, errors.New(i18n.T(lang, "assistant-feishu.leader_unavailable"))
	}
	device, _ := s.device(ctx, machine)
	return resolvedTarget{machine: machine, machineName: device.Name, label: label,
		session: proto.Session{MachineID: machine, SessionID: session, Assistant: true}}, nil
}

func (s *Service) targetLabel(ctx context.Context, t botTarget) string {
	r, err := s.resolveBotTarget(ctx, t)
	if err != nil {
		return i18n.T(s.botLang(ctx), "assistant-feishu.not_found")
	}
	if t.Kind == targetPersona && r.isNew {
		return i18n.T(s.botLang(ctx), "assistant-feishu.new_chat_next")
	}
	return r.label
}
