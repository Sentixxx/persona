package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type deliveryKind struct{ value uint8 }

var (
	deliveryInbox         = deliveryKind{1}
	deliveryCard          = deliveryKind{2}
	deliveryReport        = deliveryKind{3}
	deliverySupervision   = deliveryKind{4}
	deliveryReplyReminder = deliveryKind{5}
)

type deliverySubject struct {
	Kind        deliveryKind
	Source      SessionRef
	InboxID     string
	TodoID      string
	Signal      *superviseSignal
	Settings    *Settings
	Tree        *proto.SessionTreeNode
	Review      bool
	Internal    bool
	Scheduled   bool
	Queued      bool
	Screen      bool
	Ladder      bool
	ContextText string
	Reachable   func(string) bool
}

func interactionRoutingContext(ix proto.Interaction) string {
	var parts []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	add(ix.SessionTitle)
	add(ix.Summary)
	for _, q := range ix.Questions {
		add(q.Question)
	}
	if len(parts) == 0 {
		add(ix.Plan)
	}
	return strings.Join(parts, "\n")
}

type targetSession struct {
	SessionRef
	Direction string
	Project   assistantwire.ProjectEffective
	ReportTo  []string
	Routed    bool
	// General: the route is the general (unsorted) manager, not a project or direction master assigned to the source.
	General bool
}

// errProjectManagerStarting: project routing names a Project Master whose activation returned no conversation handle
// yet. Callers that may retry (the internal reviewer lookup) treat it as transient; callers with their own fallback for
// "no receiver" treat it like an empty target.
var errProjectManagerStarting = errors.New("project manager is starting: no conversation handle yet")

// resolveTargetSession chooses the receiving conversation for an outgoing
// delivery. Reading or previewing a route passes wake=false.
func (s *Service) resolveTargetSession(ctx context.Context, subject deliverySubject, wake bool) (targetSession, error) {
	var cfg Settings
	if subject.Settings != nil {
		cfg = *subject.Settings
	} else {
		cfg = s.settings(ctx)
	}
	main := targetSession{SessionRef: SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: cfg.Main}}
	if subject.Internal && cfg.Main != "" && subject.Source.SessionID == cfg.Main {
		return s.resolveMainCardReviewer(ctx, cfg, wake)
	}
	if subject.Kind == deliverySupervision && subject.Signal != nil {
		g := *subject.Signal
		// These signals have an existing reply recipient or explicitly escalate to the owner.
		if g.hasReferenceRecipient() || g.Kind == sigEscalated || g.Kind == sigAsk ||
			(g.Kind == sigAgentSendReplies || g.TaskResultID != "") && g.To != "" {
			return s.supervisionTarget(ctx, cfg, subject), nil
		}
	}
	if subject.Review && subject.Source.SessionID != "" && (s.isLeader(ctx, subject.Source.SessionID) ||
		subject.Source.SessionID == cfg.BackgroundSupervisor) {
		return main, nil
	}

	store := s.projectStore()
	effective, err := s.deliveryProject(ctx, store, subject)
	if err != nil {
		return targetSession{}, err
	}
	var legacy projects.SessionRouteResolution
	if effective.ProjectID == "" && effective.Path != "held_out" && subject.Source.SessionID != "" && s.sessionRoutingConfig(ctx).Enabled {
		machine, sid := s.canonical(subject.Source.MachineID), subject.Source.SessionID
		row, ok := s.decoratedSession(machine, sid)
		if !ok {
			row, ok = s.session(ctx, machine, sid)
		}
		if !ok {
			row = proto.Session{MachineID: machine, SessionID: sid}
			if subject.Tree != nil {
				row.Cwd = cmp.Or(subject.Tree.Workspace.Path, subject.Tree.Workspace.BaseCWD)
			}
		}
		legacy = s.ResolveSessionRoute(ctx, machine, row)
		if legacy.ProjectNodeKey != "" {
			effective.ProjectID, effective.NodeKey = assistantwire.ProjectID(legacy.ProjectID), legacy.ProjectNodeKey
		}
	}
	if wake && effective.ProjectID == "" && effective.Path != "held_out" &&
		(legacy.DirectionID == "" || legacy.IsGeneralMaster) &&
		subject.Source.SessionID != "" &&
		(subject.Kind == deliveryCard || subject.Kind == deliverySupervision ||
			subject.Kind == deliveryReport || subject.Kind == deliveryReplyReminder) {
		machine := s.canonical(subject.Source.MachineID)
		if s.projects().SortSessionForRouting(ctx, machine, subject.Source.SessionID, subject.ContextText) {
			if refreshed, err := s.deliveryProject(ctx, store, subject); err == nil && refreshed.ProjectID != "" {
				effective = refreshed
			}
		}
	}

	if effective.ProjectID != "" {
		p, err := store.GetProject(ctx, effective.ProjectID)
		if err != nil && !errors.Is(err, db.ErrProjectNotFound) {
			return targetSession{}, err
		}
		if p.Status == "active" {
			lead := p.MasterDirectionID.String()
			target := s.targetConversation(ctx, cfg, lead)
			target.Project, target.ReportTo, target.Routed = effective, slices.Clone(p.ReportTo), true
			if !wake {
				return target, nil
			}
			if legacy.MatchedRuleID != "" && lead == legacy.DirectionID {
				// A migrated folder rule can name a legacy leader whose conversation is not listed.
				d, _, _ := s.directionSnapshot(ctx, lead)
				if p.ManagerSettings == nil && d.SessionID == "" && !sessiontree.IsProjectSessionID(lead) &&
					slices.Contains(cfg.Leaders, lead) {
					return target, nil
				}
			}
			node, err := s.projects().ActivateProject(ctx, p)
			if err != nil {
				return target, err
			}
			if node.ResumeHandle == "" {
				// An activated master without a conversation handle is still starting (or stuck hibernated):
				// it is no receiver yet, and a reviewer lookup must count it as transient, not as success.
				return target, errProjectManagerStarting
			}
			target.SessionRef = SessionRef{MachineID: sessiontree.RuntimeMachine(node), SessionID: node.ResumeHandle}
			if current, err := store.GetProject(ctx, p.ID); err == nil {
				target.Direction = current.MasterDirectionID.String()
			}
			return target, nil
		}
	}
	if legacy.DirectionID != "" && !legacy.IsGeneralMaster && legacy.DirectionID != subject.Source.SessionID {
		target := s.targetConversation(ctx, cfg, legacy.DirectionID)
		target.ReportTo, target.Routed = legacy.ReportTo, true
		return target, nil
	}
	general, err := store.UnsortedProjectManager(ctx)
	if err != nil {
		return targetSession{}, err
	}
	if general == "" && legacy.IsGeneralMaster {
		general = legacy.DirectionID
	}
	if slices.Contains(cfg.Leaders, general) {
		target := s.targetConversation(ctx, cfg, general)
		if target.SessionID != subject.Source.SessionID {
			target.Routed, target.General = true, true
			if _, exists, _ := s.directionSnapshot(ctx, general); wake && exists {
				manager, err := s.wakeUnsortedLeader(ctx)
				if err != nil {
					return target, err
				}
				target.SessionRef = SessionRef{MachineID: manager.MachineID.String(), SessionID: manager.SessionID.String()}
			}
			return target, nil
		}
	}
	if effective.Path == "held_out" {
		return main, nil
	}
	// Existing task assignments remain addressable when there is no project or
	// general route. Direct review and receipt paths keep their own authority.
	if subject.Kind == deliverySupervision && subject.Signal != nil {
		return s.supervisionTarget(ctx, cfg, subject), nil
	}
	if (subject.Kind == deliveryCard || subject.Kind == deliveryReplyReminder) && subject.TodoID != "" {
		if todo, found := s.todoNow(subject.TodoID); found && todo.Supervision != nil {
			switch todo.Supervision.state(todo) {
			case reviewAccepted, reviewCancelled:
			default:
				id := s.cardSupervisor(ctx, cfg, todo)
				if subject.Screen && s.agentSupervised(todo) {
					id, _ = s.supervisorAboveTask(ctx, todo)
				}
				if subject.Ladder && (id == "" || id == cfg.Main || !subject.Screen && !s.isLeader(ctx, id)) {
					id = s.ownSupervisor(cfg)
				}
				if id != "" && (subject.Scheduled || id != subject.Source.SessionID) {
					return s.targetConversation(ctx, cfg, id), nil
				}
			}
		}
	}
	if subject.Scheduled && s.leaderDirectionID(ctx, cfg, subject.Source.SessionID) != "" {
		return s.targetConversation(ctx, cfg, subject.Source.SessionID), nil
	}
	if subject.Review && subject.Source.SessionID == cfg.Main && cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main &&
		s.backgroundReviewerAvailable(ctx, cfg, cfg.BackgroundSupervisor) {
		return s.targetConversation(ctx, cfg, cfg.BackgroundSupervisor), nil
	}
	return main, nil
}

func (s *Service) resolveMainCardReviewer(ctx context.Context, cfg Settings, wake bool) (targetSession, error) {
	if wake {
		s.background.mu.Lock()
		defer s.background.mu.Unlock()
		cfg = s.settings(ctx)
	}
	if cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main &&
		s.backgroundReviewerAvailable(ctx, cfg, cfg.BackgroundSupervisor) {
		return s.targetConversation(ctx, cfg, cfg.BackgroundSupervisor), nil
	}
	if !wake {
		return targetSession{}, nil
	}
	id, err := s.startBackground(ctx)
	if err != nil || id == "" || id == cfg.Main {
		if err != nil && cfg.BackgroundSupervisor != "" {
			s.logf("internal reviewer: background supervisor %s is unavailable and starting a replacement failed: %v", short(cfg.BackgroundSupervisor), err)
		}
		return targetSession{}, err
	}
	reviewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return s.targetConversation(reviewCtx, s.settings(reviewCtx), id), nil
}

func (s *Service) supervisionTarget(ctx context.Context, cfg Settings, subject deliverySubject) targetSession {
	g := *subject.Signal
	var id string
	if subject.Queued {
		id = s.recheckDigestTo(ctx, cfg, g)
	} else {
		id = s.digestTo(ctx, cfg, g)
	}
	target := s.targetConversation(ctx, cfg, s.digestConversation(ctx, cfg, g, id))
	// A reference recipient keeps its queue independently of the to-do's route.
	explicitReceipt := g.hasReferenceRecipient() || g.To != "" && (g.Kind == sigAgentSendReplies || g.TaskResultID != "")
	if subject.Reachable == nil || explicitReceipt {
		return target
	}
	to := target.SessionID
	if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil {
		sup := s.shadowSupervisor(ctx, t.ID, t.Supervision)
		if t.Supervision.assigned() && (to == sup || to == "") || to == "" && s.sideDigestWaits(ctx, cfg, sup) {
			return target
		}
	}
	if to != cfg.Main && !subject.Reachable(to) {
		to = cfg.Main
	}
	if to == "" {
		to = s.dispatcherOf(g.Todo, subject.Reachable)
	}
	return s.targetConversation(ctx, cfg, to)
}

func (s *Service) deliveryProject(ctx context.Context, store projects.ProjectStore, subject deliverySubject) (assistantwire.ProjectEffective, error) {
	if subject.Tree != nil {
		return s.projects().ProjectReportDestination(ctx, *subject.Tree)
	}
	for _, key := range [][2]string{
		{"inbox_item", subject.InboxID}, {"todo", subject.TodoID},
		{"session", deliverySessionSubjectID(subject.Source)},
	} {
		if key[1] == "" {
			continue
		}
		id, err := s.projects().ProjectSubject(key[0], key[1])
		if err != nil {
			return assistantwire.ProjectEffective{}, err
		}
		none := assistantwire.ProjectEffective{}
		filing, err := projects.ProjectAssignmentOrEmpty(ctx, store, id)
		if err != nil {
			return none, err
		}
		p, err := s.effectiveProject(ctx, store, id, filing)
		if err != nil {
			return none, err
		}
		if p != nil && (p.ProjectID != "" || p.Path == "held_out") {
			return *p, nil
		}
	}
	return assistantwire.ProjectEffective{}, nil
}

func deliverySessionSubjectID(ref SessionRef) string {
	if ref.MachineID == "" || ref.SessionID == "" {
		return ""
	}
	return runtimeListID(ref.MachineID, ref.SessionID)
}

func (s *Service) targetConversation(ctx context.Context, cfg Settings, id string) targetSession {
	if id == "" {
		return targetSession{}
	}
	switch id {
	case cfg.Main:
		return targetSession{SessionRef: SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: id}}
	case cfg.BackgroundSupervisor:
		return targetSession{SessionRef: SessionRef{MachineID: cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID), SessionID: id}}
	}
	lead := s.leaderDirectionID(ctx, cfg, id)
	if d, ok, _ := s.directionSnapshot(ctx, lead); ok {
		return targetSession{Direction: lead, SessionRef: SessionRef{
			MachineID: cmp.Or(d.MachineID, cfg.MachineID), SessionID: cmp.Or(d.SessionID, id),
		}}
	}
	return targetSession{Direction: lead, SessionRef: SessionRef{MachineID: s.conversationMachine(ctx, id, ""), SessionID: id}}
}
