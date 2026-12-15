package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/shellread"
)

// Asks go to the supervisor first (docs/assistant/unified-entry.md "Asks go to the supervisor first"). A card a
// supervised task's agent raises — a question, a tool approval, a parsed terminal dialog, or (with assistant.leaders
// configured) a plan or owner-only approval — goes to the conversation supervising the task, not to the user: the apps
// show it marked delegating, nothing rings, and the supervisor gets it as a supervision entry. The supervisor owns its
// agents' cards (the decision rights of 2026-11-23: the user decides only the goal, what only they know, what goes out
// in their name, spending, what cannot be undone, and what only they can do). It answers a question itself
// (interaction_answer; the answer becomes the task's decision), and allows or denies a tool permission or a plan itself
// too (interaction_answer with allow; answeredApproval): the agent gets it marked as the assistant's answer
// (AnsweredBy), never as the user's. Allowing what stays the user's — a card with a form or a secret, or an approval
// that would send, reply or comment in the user's name, spend money or delete (userApproval) — needs ask_escalate:
// every card of the task still waiting then rings the user once, with the supervisor's reason and recommendation, and a
// leader's escalation is an escalated entry in the main conversation, so the layers above know. Denying any permission
// or plan remains the supervisor's: denial executes nothing and returns its reason to the agent. Without leaders
// configured (assistant.leaders empty), six-class owner cards and plans stay with the user directly while non-six-class
// agent permissions and questions and parsed terminal dialogs still take the active supervision route on the task's
// supervisor (#16291).
//
// Nothing reaches the user on a timeout. A card nobody handles within askHoldFor moves one rung up (leader, then the
// main conversation; one rung, the background supervisor or the main conversation, for a task no leader supervises),
// and a permission or plan moves up at once when the conversation holding it itself waits for the user. Past its last
// rung a card goes back to its task's supervisor and stays there (parked): the supervisor is reminded of it each
// askHoldFor, at most askRemindMax times, the card stays on the apps marked as the supervisor's, and only ask_escalate
// hands it to the user. A parsed terminal dialog (supervisedScreen: an ordinary choice, or a command approval Claude
// Code asks on its own screen) stays with its supervising conversation, which picks its option itself
// (interaction_answer; answeredScreen) unless it is the user's (userScreen), or escalates it explicitly.
//
// The route lives on the pending card, not in the store: after a manager restart the card is back on the apps without
// a push (as every card is), and its route is made again from the task's supervisor (restoreRoute) so that the
// supervisor can still answer or escalate it.

// askHoldFor is how long a card stays with one rung of its ladder before it moves up. The time does not count while
// that rung's conversation is on a turn (askTick): a supervisor working through a long round has not neglected the
// card, and a longer fixed hold would run out under a longer turn all the same.
var askHoldFor = 5 * time.Minute

// askBusyMax bounds that: a rung whose conversation is still on a turn this long after the card came is stuck rather
// than working through it, and the card's hold runs again (askTick), so a conversation that never comes back cannot
// keep a card for ever.
var askBusyMax = time.Hour

// askRemindMax bounds how often a card parked with its task's supervisor (past its last rung) reminds that supervisor,
// once each askHoldFor: after that it only waits there, on the apps as the supervisor's and in its supervision
// entries, so an agent is not left stuck unseen and a supervisor is not reminded for ever.
var askRemindMax = 3

// askRoute is where a pending card is on its way to the user: the conversations it goes through, nearest first (its
// task's leader, then the main conversation), the one it is with (step; past the last: the user's), and since when.
type askRoute struct {
	todo     string
	worker   string
	machine  string // where its rungs are: the assistant's conversations, on the assistant's machine
	ladder   []string
	step     int
	routedAt time.Time // when this route began
	since    time.Time
	held     time.Time // when it reached this rung: askBusyMax counts from here
	// maybeTold: a question card restored after a restart. Whether the user was told of it is not kept, so should it
	// reach the user (an escalation) without a supervisor's context, it only goes back on the apps (ringAsks).
	maybeTold       bool
	delivered       bool      // this rung has actually received the card, rather than merely queued its signal
	standaloneUntil time.Time // when a permission with no open to-do becomes answerable in the app
	// A card that runs past its last rung goes back to its task's supervisor (reminded) and stays there (parked) until
	// someone answers or escalates it, reminding the supervisor each askHoldFor, reminders times so far, at most
	// askRemindMax. None of it is kept over a restart: a restored route starts again from the supervisor.
	reminded, parked bool
	reminders        int
}

func (r *askRoute) at() string {
	if r == nil || r.step >= len(r.ladder) {
		return ""
	}
	return r.ladder[r.step]
}

func (r *askRoute) nextStep(start int, eligible []bool) int {
	for i := start; i < len(r.ladder); i++ {
		if eligible == nil || eligible[i] {
			return i
		}
	}
	return len(r.ladder)
}

// escalationBook keeps which cards the user got through an escalation, so their answers become the task's decisions.
type escalationBook struct {
	escalated map[string]escalatedCard // by interaction id
	outcomes  []escalatedOutcome       // recent terminal outcomes for passive snapshot context
}

type escalatedCard struct {
	todo         string
	conversation string
	machineID    string
	sessionID    string
	sessionTitle string
	at           time.Time
}

// maxDialogChoices is how many of a terminal dialog's choices its text names (the bot's card shows as many buttons).
const maxDialogChoices = 8

// escalatedKeep bounds how long an escalated card is remembered unanswered (it expired, was cancelled or its node went).
const escalatedKeep = 48 * time.Hour

// terminalQuestion is a parsed ordinary choice: a question with plain options and nothing about a command, a warning
// or a countdown (the bot's and the main conversation's wording of it). Never forward the raw screen, typed values or
// secrets to the model.
func terminalQuestion(ix proto.Interaction) bool {
	d := ix.Dialog
	if !supervisedScreen(ix) || d.Command != "" || d.Warning != "" || d.Risk != "" || d.Deadline != "" || d.DeadlineAction != "" {
		return false
	}
	return userScreen(ix) == ""
}

// supervisedScreen is a terminal dialog of an agent its task's supervisor decides on, as it decides on the agent's
// tool permissions (#13752): a parsed dialog with a question and options to pick, a command approval Claude Code asks
// on its own screen (a safety check its hooks never see, "Dangerous rmdir operation…") among them. Unparsed screens,
// typed values, secrets and forms are not: the supervisor could not read them, so they stay with the user.
func supervisedScreen(ix proto.Interaction) bool {
	if !safeScreenDialog(ix) {
		return false
	}
	return slices.ContainsFunc(ix.Dialog.Options, func(o screen.Option) bool { return o.Kind == "" && o.Label != "" })
}

func safeScreenDialog(ix proto.Interaction) bool {
	return ix.Kind == proto.IxScreen && !ix.Private && !ix.Secret && len(ix.Fields) == 0 &&
		ix.Dialog != nil && strings.TrimSpace(ix.Dialog.Question) != ""
}

// userScreen says why supervised terminal dialog ix is the user's to decide, not its supervisor's ("" when the
// supervisor may pick its option): Claude's startup trust, external imports and Bypass Permissions confirmations,
// and a command that would send, reply or comment in the user's name, spend money or delete (userApprovalWords).
// The supervisor hands those to the user with ask_escalate.
func userScreen(ix proto.Interaction) string {
	d := ix.Dialog
	if d == nil {
		return "is not a dialog a supervisor can read"
	}
	if d.Question == "Approaching rate limits" {
		return "changes the model or future reminders, which only the user chooses"
	}
	for _, o := range d.Options {
		label := strings.ToLower(strings.TrimSpace(o.Label))
		trust := label == "yes, i trust this folder" || label == "yes, allow external imports"
		bypass := label == "yes, i accept" && strings.Contains(d.Detail+" "+d.Question, "Bypass Permissions mode")
		if trust || bypass {
			return "authorizes the agent's access, which only the user grants"
		}
	}
	if d.Risk == screen.RiskDelete {
		return "may delete files (" + clip(oneLine(d.Warning), 80) + ")"
	}
	text := strings.ToLower(strings.Join([]string{d.Question, d.Command, d.Description}, "\n"))
	var hit []string
	for _, w := range userApprovalWords {
		if strings.Contains(text, w) {
			hit = append(hit, w)
		}
	}
	if len(hit) > 0 {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (%s)", strings.Join(hit, ", "))
	}
	return ""
}

// screenDecisionClass classifies a hub-produced terminal screen card (createScreenInteraction) that
// stays with the owner — either because a supervisor cannot read or answer it (!supervisedScreen: unparsed
// raw terminal screens, free-text-only prompts, or private screens) or because userScreen reserves the parsed
// dialog for the owner — into its trusted DecisionClass. Ordinary parsed dialogs supervisors decide on
// return "" so they keep their supervisor route; secrets and forms return "" so they keep agent_secret_form.
func screenDecisionClass(ix proto.Interaction) proto.DecisionClass {
	if ix.Kind != proto.IxScreen || secretOrForm(ix) {
		return ""
	}
	d := ix.Dialog
	if d == nil || d.Question == "Approaching rate limits" {
		return proto.DecisionInPerson
	}
	for _, o := range d.Options {
		label := strings.ToLower(strings.TrimSpace(o.Label))
		trust := label == "yes, i trust this folder" || label == "yes, allow external imports"
		bypass := label == "yes, i accept" && strings.Contains(d.Detail+" "+d.Question, "Bypass Permissions mode")
		if trust || bypass {
			return proto.DecisionInPerson
		}
	}
	if d.Risk == screen.RiskDelete {
		return proto.DecisionIrreversible
	}
	text := strings.ToLower(strings.Join([]string{d.Question, d.Command, d.Description}, "\n"))
	if class := approvalWordsDecisionClass(text); class.Valid() {
		return class
	}
	if !supervisedScreen(ix) {
		return proto.DecisionInPerson
	}
	return ""
}

// ownerTurnQuestion is an Agent question the owner answers on the spot. They started this turn, and no open Persona
// task supervises the session (#18627 keeps #17771 for a turn the owner is in). A task-supervised Agent's question
// stays with its supervisor. Missing turn evidence is not the owner. ask_user keeps its own decision-rights path.
// A command approval, a folder-trust prompt and a delete warning keep theirs.
func (s *Service) ownerTurnQuestion(ctx context.Context, ix proto.Interaction) bool {
	if !agentQuestionForOwner(ix) {
		return false
	}
	if s.openTaskSupervises(ctx, ix.MachineID, ix.SessionID) {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// claimOwnerTurnQuestion stamps the ledger source and reports whether announce should hand ix to the owner.
func (s *Service) claimOwnerTurnQuestion(ix proto.Interaction) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !s.ownerTurnQuestion(ctx, ix) {
		return false
	}
	s.cardAsks.Store(ix.ID, cardOwnerTurnQuestion)
	return true
}

// agentQuestionForOwner is a question the owner can answer in the conversation: a hook AskUserQuestion, or the same
// dialog read off the terminal. Not a secret, a private turn, a command approval, or a structured owner grant.
func agentQuestionForOwner(ix proto.Interaction) bool {
	if secretOrForm(ix) || ix.Private || ix.OutwardWrite || ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return false
	}
	switch ix.Kind {
	case proto.IxQuestion:
		return ix.ToolName != "ask_user" && len(ix.Questions) > 0
	case proto.IxScreen:
		return ownerQuestionScreen(ix)
	default:
		return false
	}
}

// ownerQuestionScreen is a parsed terminal question with nothing about a command. Folder trust, bypass permissions
// and a delete warning stay on their own decision classes.
func ownerQuestionScreen(ix proto.Interaction) bool {
	d := ix.Dialog
	if d == nil || strings.TrimSpace(d.Command) != "" || d.Risk == screen.RiskDelete {
		return false
	}
	for _, o := range d.Options {
		label := strings.ToLower(strings.TrimSpace(o.Label))
		if label == "yes, i trust this folder" || label == "yes, allow external imports" {
			return false
		}
		if label == "yes, i accept" && strings.Contains(d.Detail+" "+d.Question, "Bypass Permissions mode") {
			return false
		}
	}
	return supervisedScreen(ix)
}

// openTaskSupervises reports whether an open Persona task supervises machine/session. A failure to load the tasks
// counts as supervised, so a question is not taken for the owner when its task cannot be read.
func (s *Service) openTaskSupervises(ctx context.Context, machine, sessionID string) bool {
	if machine == "" || sessionID == "" {
		return false
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return true
	}
	t, found := s.todoOfSession(ctx, s.canonical(machine), sessionID)
	if !found || t.Supervision == nil {
		return false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return false
	default:
		return true
	}
}

// approvalWordsDecisionClass maps the owner-decision risk words shared by userScreen and userApproval
// to their trusted DecisionClass (money, irreversible, or outward), or "" when none match.
func approvalWordsDecisionClass(text string) proto.DecisionClass {
	for _, w := range []string{"购买", "付费", "续费", "充值"} { // i18n-ignore: matched against the card
		if strings.Contains(text, w) {
			return proto.DecisionMoney
		}
	}
	for _, w := range []string{"删除", "delete"} { // i18n-ignore: matched against the card
		if strings.Contains(text, w) {
			return proto.DecisionIrreversible
		}
	}
	for _, w := range []string{"发消息", "回复", "评论", "comment", "send", "发送"} { // i18n-ignore: matched against the card
		if strings.Contains(text, w) {
			return proto.DecisionOutward
		}
	}
	return ""
}

// terminalQuestionText is the question and its choice labels, as plain text in the
// supervisor's conversation and the bot's text fallback, with the command it asks about and the agent's warning when
// it has them. A free-text row may contain what the user is typing, so only selectable labels are quoted.
func terminalQuestionText(ix proto.Interaction) string {
	d := ix.Dialog
	choices := make([]string, 0, len(d.Options))
	for _, o := range d.Options {
		if o.Kind == "" && o.Label != "" {
			choices = append(choices, clip(oneLine(o.Label), 60))
			if len(choices) == maxDialogChoices {
				break
			}
		}
	}
	question := clip(oneLine(d.Question), 300)
	if d.Command != "" {
		question += " · $ " + clip(oneLine(d.Command), 300)
	}
	if d.Warning != "" {
		question += " · ⚠ " + clip(oneLine(d.Warning), 160)
	}
	if len(choices) == 0 {
		return question
	}
	return question + " · " + strings.Join(choices, " / ")
}

// routable: ix is a card a supervisor can decide on or pass up. Unparsed
// terminal screens, forms, secrets and the assistant's own questions stay with the user.
func routable(ix proto.Interaction) bool {
	if orcaOwnerItemCard(ix) || len(ix.Fields) > 0 {
		return false
	}
	switch ix.Kind {
	case proto.IxQuestion:
		return len(ix.Questions) > 0 && (ix.ToolName != "ask_user" || questionOwnerSource(ix) == "") && asksForInput(ix)
	case proto.IxPermission, proto.IxPlan:
		return true
	case proto.IxScreen:
		return supervisedScreen(ix)
	}
	return false
}

// supervisorConversation identifies supervising sessions. Their ordinary internal
// cards go to an independent reviewer through handNonOwnerCard, never back to
// themselves. Owner-only cards retain their explicit owner path.
func (v Settings) supervisorConversation(session string) bool {
	return session != "" && (session == v.Main || session == v.BackgroundSupervisor || slices.Contains(v.Leaders, session))
}

// noLeaderAskRoutable reports whether ix should route through askLadder when assistant.leaders is empty (#16291).
// Parsed terminal dialogs keep their existing route, and non-six-class agent permissions and questions on open
// supervised tasks take the active supervision route (sigAsk + askTick) instead of falling through to
// handNonOwnerCard's passive keepRelayLater queue. Six-class owner cards (secrets/forms, outward writes,
// userApproval matches, manager/confirm_outbound cards) and plans stay out of askLadder when no leader is configured.
func (s *Service) noLeaderAskRoutable(ix proto.Interaction) bool {
	switch ix.Kind {
	case proto.IxScreen:
		return true
	case proto.IxPermission:
		return s.inputCardSource(ix, false) == cardAgentPermission && !secretOrForm(ix) && userApproval(ix) == ""
	case proto.IxQuestion:
		return s.inputCardSource(ix, false) == cardAgentQuestion && !secretOrForm(ix)
	default:
		return false
	}
}

type nativeCodexCardKey struct{}

type nativeCodexCard struct {
	parent     string
	supervised atomic.Bool
}

func nativeLocalApproval(ix proto.Interaction) bool {
	return ix.Agent == "codex" && ix.Kind == proto.IxPermission && (ix.ToolName == "Bash" || ix.ToolName == "Edit")
}

func (s *Service) sharedCodexOwnerCard(ix proto.Interaction) bool {
	if ix.Agent != "codex" || (ix.Kind != proto.IxQuestion && ix.Kind != proto.IxPlan) {
		return false
	}
	if !strings.HasPrefix(ix.ID, "codex-") && !(ix.Kind == proto.IxPlan && ix.ToolName == "ExitPlanMode" && strings.HasPrefix(ix.ID, "ix_")) {
		return false
	}
	row, listed := s.nodeSession(s.canonical(ix.MachineID), ix.SessionID)
	return !listed || row.IsSubagent || row.IsCodexSubagent() || row.ParentThreadID != "" || row.SourceKind == "identity_conflict"
}

func (s *Service) nativeCodexParent(ctx context.Context, ix proto.Interaction) string {
	if card, _ := ctx.Value(nativeCodexCardKey{}).(*nativeCodexCard); card != nil {
		return card.parent
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if pending := s.fleet.interactions[ix.ID]; pending != nil && pending.nativeCodex != nil && sameApprovalOccurrence(ix, pending.ix) {
		return pending.nativeCodex.parent
	}
	return ""
}

func (s *Service) nativeDispatchAncestor(ctx context.Context, ix proto.Interaction) string {
	machine := s.canonical(ix.MachineID)
	parent := s.nativeCodexParent(ctx, ix)
	if parent == "" && ix.Kind == proto.IxPermission && strings.HasPrefix(ix.ID, "codex-") {
		return ""
	}
	return cardpolicy.CodexDispatchAncestor(ix.SessionID, parent, 8, func(id string) (proto.Session, bool) {
		return s.nodeSession(machine, id)
	}, func(id string) bool {
		task, linked := s.taskOf(ctx, machine, id)
		return linked && !task.AgentAborted(machine, id)
	})
}

func (s *Service) cardDispatch(ctx context.Context, ix proto.Interaction) string {
	if !nativeLocalApproval(ix) || ix.CreatedAt.IsZero() || ix.SessionID == "" || ix.MachineID == "" ||
		!s.internalCard(ix) || s.inputCardSource(ix, false) != cardAgentPermission || s.ixInAssistant(ctx, ix) ||
		s.settings(ctx).supervisorConversation(ix.SessionID) || s.ixPolicy(ctx, ix).ConfirmOutbound {
		return ""
	}
	machine := s.canonical(ix.MachineID)
	if _, linked := s.todoOfSession(ctx, machine, ix.SessionID); linked {
		return ""
	}
	parent := s.nativeDispatchAncestor(ctx, ix)
	if parent == "" {
		return ""
	}
	for _, id := range []string{ix.SessionID, parent} {
		if _, guest, err := s.guestOf(ctx, machine, id); guest || err != nil || s.isInboxOrigin(ctx, machine, id, true) ||
			s.directoryHiddenSession(machine, id) || s.conversationAvailable(ctx, machine, id) != nil {
			return ""
		}
	}
	if restricted, err := s.isReadonlyTaskSession(ctx, machine, parent); err != nil || restricted {
		return ""
	}
	return parent
}

type askDispatch struct {
	todo, worker string
}

// askLadder is where a card of machine/sid's goes first: the conversations supervising its task, nearest first, the
// task and dispatch worker, and the machine those conversations are on. None when
// the agent is no supervised task's, the task already waits for the user, or the agent is a supervising conversation
// (supervisorConversation). Without configured leaders, parsed terminal dialogs and non-six-class agent permissions and
// questions still route to the task's supervisor (noLeaderAskRoutable), while six-class owner cards and plans stay with
// the user.
//
// A task no leader supervises has one rung: the task's own supervisor (ownSupervisor, supervise_background.go — the
// main conversation).
func (s *Service) askLadder(ctx context.Context, ix proto.Interaction) (ladder []string, dispatch askDispatch, home string, ok bool) {
	worker := s.cardDispatch(ctx, ix)
	ladder, todo, home, ok := s.askLadderFor(ctx, ix, worker)
	return ladder, askDispatch{todo: todo, worker: worker}, home, ok
}

func (s *Service) askLadderFor(ctx context.Context, ix proto.Interaction, worker string) (ladder []string, todo, home string, ok bool) {
	machine, sid := ix.MachineID, ix.SessionID
	cfg := s.settings(ctx)
	if cfg.Main == "" || sid == "" || s.sharedCodexOwnerCard(ix) {
		return nil, "", "", false
	}
	// The asker is never a rung of its own card: a card that would wait on its own conversation (it supervises its
	// own task, or its chain comes back to it) is the user's (#18719).
	defer func() {
		if ok {
			ladder = slices.DeleteFunc(ladder, func(rung string) bool { return rung == "" || rung == sid || rung == worker })
			if eligible := s.questionRungAccess(ctx, ix, home, ladder); eligible != nil {
				var allowed []string
				for i, rung := range ladder {
					if eligible[i] {
						allowed = append(allowed, rung)
					}
				}
				ladder = allowed
			}
			ok = len(ladder) > 0
		}
	}()
	if cfg.supervisorConversation(sid) || s.isLeader(ctx, sid) {
		if !routable(ix) || !s.internalCard(ix) || s.ownerStartedSupervisorPermission(ctx, ix) {
			return nil, "", "", false
		}
		to, home, err := s.internalReviewer(ctx, ix)
		if err != nil && !errors.Is(err, errNoInternalReviewer) {
			s.logf("ask %s: %v", ix.ID, err)
		}
		if to == "" || home == "" || to == sid {
			return nil, "", "", false
		}
		return []string{to}, "", home, true
	}
	if len(cfg.Leaders) == 0 && !s.noLeaderAskRoutable(ix) {
		return nil, "", "", false
	}
	home = cfg.MachineID
	if s.devs != nil {
		machine = s.devs.Canonical(machine) // as the task's agents are kept
		home = s.devs.Canonical(home)       // and as the session lists the apps see are (busyLocked reads stateSince)
	}
	source := cmp.Or(worker, sid)
	t, found := s.taskOf(ctx, machine, source)
	if !found || t.Supervision == nil {
		if master, at := s.assignedProjectMaster(ctx, cfg, ix, machine, sid); master != "" {
			return []string{master}, "", cmp.Or(at, home), true
		}
		return nil, "", "", false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return nil, "", "", false
	}
	if t.Supervision.state(t) == reviewNeedsUser && !t.Supervision.assigned() {
		return nil, "", "", false
	}
	if s.agentSupervised(t) && ix.Kind != proto.IxScreen {
		return nil, "", "", false
	}
	if ix.Kind == proto.IxScreen && (s.ixPolicy(ctx, ix).ConfirmOutbound || s.todoPolicy(ctx, t).ConfirmOutbound) {
		return nil, "", "", false
	}
	target, err := s.resolveTargetSession(ctx, deliverySubject{Kind: deliveryCard, Source: SessionRef{MachineID: machine, SessionID: source},
		TodoID: t.ID, Review: true, Ladder: true, Screen: ix.Kind == proto.IxScreen, ContextText: interactionRoutingContext(ix)}, true)
	if err != nil || target.SessionID == "" {
		return nil, "", "", false
	}
	lead := target.SessionID
	home = cmp.Or(target.MachineID, home)
	if ix.Kind == proto.IxScreen {
		// Side conversations supervise their own work too. Resolve the same
		// destination as a supervision message when a runtime cannot receive it.
		to := s.digestTarget(ctx, cfg, superviseSignal{Todo: t.ID, Kind: sigAsk, To: lead})
		return []string{to}, t.ID, home, to != ""
	}
	if lead != cfg.Main && (target.Routed || s.isLeader(ctx, lead)) {
		if t.Supervision.assigned() {
			return []string{lead}, t.ID, home, true // only owner-decision escalations go to main
		}
		return []string{lead, cfg.Main}, t.ID, home, true
	}
	return []string{lead}, t.ID, home, true
}

// assignedProjectMaster is the Project Master (or direction master) project routing already assigned to machine/sid,
// a session no supervised task owns, with the machine it is on: the one session triage's notify_master names. ""
// when routing assigned none, assigned only the general manager, or the master is the asker or main. A read-only
// look comes first, so a session without an assigned master never starts sorting or wakes a project.
func (s *Service) assignedProjectMaster(ctx context.Context, cfg Settings, ix proto.Interaction, machine, sid string) (string, string) {
	subject := deliverySubject{Kind: deliveryCard, Source: SessionRef{MachineID: machine, SessionID: sid}, Review: true,
		Ladder: true, Screen: ix.Kind == proto.IxScreen, ContextText: interactionRoutingContext(ix)}
	assigned := func(t targetSession) bool {
		return t.Routed && !t.General && t.SessionID != "" && t.SessionID != sid && t.SessionID != cfg.Main
	}
	if peek, err := s.resolveTargetSession(ctx, subject, false); err != nil || !peek.Routed || peek.General {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), internalReviewerTimeout)
	defer cancel()
	target, err := s.resolveTargetSession(ctx, subject, true)
	if err != nil {
		s.logf("ask %s: project master: %v", ix.ID, err)
		return "", ""
	}
	if !assigned(target) {
		return "", ""
	}
	return target.SessionID, s.canonical(target.MachineID)
}

// routeAsk sends new card ix to its supervisor instead of the user (announce); false when it is not one to route.
func (s *Service) routeAsk(ix proto.Interaction) bool {
	if s.activeInternalCard(ix) {
		return s.handNonOwnerCard(ix)
	}
	if !routable(ix) {
		return false
	}
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ladder, dispatch, home, ok := s.askLadder(ctx, ix)
	if !ok {
		return false
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return false
	}
	now := time.Now()
	p.route = &askRoute{todo: dispatch.todo, worker: dispatch.worker, machine: home, ladder: ladder, routedAt: now, since: now, held: now}
	p.ix.Delegating = true
	s.fleet.mu.Unlock()
	shown := ix
	shown.Delegating = true
	s.show(shown)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed", map[string]any{"to": ladder[0], "kind": ix.Kind, "todo": dispatch.todo, "id": ix.ID})
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "supervisor_route")
	} else {
		s.signalAsk(dispatch.todo, ladder[0], ix, 0)
	}
	return true
}

// signalAsk tells conversation to that task todo's card ix (step: the rung it reached) waits for it.
func (s *Service) signalAsk(todo, to string, ix proto.Interaction, step int) {
	if s.askAlreadyQueued(todo, to) {
		return
	}
	s.signal(superviseSignal{Todo: todo, Kind: sigAsk, To: to, Machine: ix.MachineID, Session: ix.SessionID,
		Key: fmt.Sprintf("%s@%d", ix.ID, step)})
}

// quietRemind is the timeout of card ix of task todo past its last rung: instead of ringing the user, supervisor to
// gets the card once more (the nth time). Only the work event and supervisor signal
// are emitted: an internal reminder never constructs an owner notification.
func (s *Service) quietRemind(todo, to string, ix proto.Interaction, nth int) {
	s.logf("ask %s of task %s: not handled in time; not pushed to the user, %s reminded (%d/%d)", ix.ID, todo, to, nth, askRemindMax)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_quiet_reminded", map[string]any{"to": to, "kind": ix.Kind, "todo": todo, "id": ix.ID, "nth": nth})
	key := ix.ID + "@remind"
	if nth > 1 {
		key += strconv.Itoa(nth)
	}
	s.signal(superviseSignal{Todo: todo, Kind: sigAsk, To: to, Machine: ix.MachineID, Session: ix.SessionID, Key: key})
}

// heldAsks are the cards of task todo waiting with conversation to, oldest first, as a supervision entry lists them.
func (s *Service) heldAsks(todo, to string) []prompts.SuperviseAsk {
	ctx := context.Background()
	return s.heldAsksFor(ctx, todo, to, s.supervisionRecipientKey(ctx, to))
}

func (s *Service) heldAsksFor(ctx context.Context, todo, to string, recipient sessiontree.NodeKey) []prompts.SuperviseAsk {
	rules, err := s.sessionReferenceRules(ctx, recipient.MachineID, recipient.SessionID)
	if err != nil {
		return nil
	}
	mainFallback := rules.InTree() && to != recipient.SessionID && s.isMain(ctx, recipient.SessionID)
	type held struct {
		ix       proto.Interaction
		step     int
		reminded bool
	}
	now := time.Now()
	var list []held
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		if r := p.route; r != nil && !p.claimed && r.todo == todo && r.at() == to &&
			(!rules.InTree() || !p.told && now.Before(p.ix.ExpiresAt)) {
			list = append(list, held{p.ix, r.step, r.reminded})
		}
	}
	s.fleet.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].ix.CreatedAt.Before(list[j].ix.CreatedAt) })
	out := make([]prompts.SuperviseAsk, 0, len(list))
	for _, h := range list {
		if rules.InTree() && questionNeedsMessage(h.ix) && recipient.SessionID != to && !mainFallback ||
			s.cardReviewerReference(rules, h.ix) != sessiontree.ReferenceAllowed {
			continue
		}
		machine, session := s.machineName(h.ix.MachineID), short(h.ix.SessionID)
		if h.ix.Agent == "codex" {
			machine, session = h.ix.MachineID, h.ix.SessionID
		}
		out = append(out, prompts.SuperviseAsk{ID: h.ix.ID, Kind: h.ix.Kind, Machine: machine,
			Session: session, Text: noticeAsk(h.ix), Raised: h.step > 0, Reminded: h.reminded})
	}
	return out
}

// routedSessions are the agents with a card on its way up: their needs_you is the card's entry already.
func (s *Service) routedSessions() map[[2]string]bool {
	out := map[[2]string]bool{}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.route != nil && !p.claimed {
			out[[2]string{p.ix.MachineID, p.ix.SessionID}] = true
			if s.devs != nil { // the watch has the task's agents under their canonical machine
				out[[2]string{s.devs.Canonical(p.ix.MachineID), p.ix.SessionID}] = true
			}
		}
	}
	return out
}

// routedTo: pending card id is on its way up and with conversation self now, or with one below it (the main
// conversation answering what its leader still holds); its task. main: self is the main conversation, which may
// answer any card still on its way up, the background supervisor's too (its ladder does not pass the main conversation).
func (s *Service) routedTo(id, self string, main bool) (string, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.route == nil || p.claimed || s.sameSupervisor(self, p.ix.SessionID) || p.route.step >= len(p.route.ladder) || !main && !slices.ContainsFunc(p.route.ladder[p.route.step:], func(rung string) bool { return s.sameSupervisor(rung, self) }) {
		return "", false
	}
	return p.route.todo, true
}

func (r *askRoute) holdLocked(s *Service, now, expires time.Time) int {
	undelivered := !r.delivered && !r.parked && r.step+1 < len(r.ladder) && now.Before(expires)
	return cardpolicy.AskCardHold(now, r.held, r.since, expires, undelivered, false, r.busyLocked(s), false, askHoldFor, askBusyMax)
}

// askTick moves each card held past askHoldFor one rung up, to the next conversation. The time a card has spent with
// a conversation on a turn does not count (busyLocked): it is being worked through, not waiting to be looked at. A
// conversation still on a turn askBusyMax after the card came is stuck instead, and its time counts again. A permission
// or plan moves up at once when the conversation holding it itself needs the user (needsYouLocked) and there is a rung
// above it.
//
// A task's card goes back to its supervisor past the last rung. It stays there, parked, reminding the supervisor
// each askHoldFor up to askRemindMax times; only ask_escalate hands it to the user. A route with no rung at all
// has no supervisor to hold it. A standalone permission has no task to escalate and becomes answerable in the app
// if the main conversation has not handled it within askHoldFor.
func (s *Service) askTick(now time.Time) {
	type up struct {
		todo, to string
		ix       proto.Interaction
		step     int
		reason   string
	}
	var ups, reminds []up
	var standalone []proto.Interaction
	toUser := map[string][]string{}
	type questionRungs struct {
		ix       proto.Interaction
		route    askRoute
		eligible []bool
	}
	questions := map[string]questionRungs{}
	s.fleet.mu.Lock()
	for id, p := range s.fleet.interactions {
		if r := p.route; r != nil && len(r.ladder) > 1 && !r.parked &&
			p.ix.Kind == proto.IxQuestion && !p.claimed && !p.told && r.holdLocked(s, now, p.ix.ExpiresAt) == cardpolicy.HoldMove {
			questions[id] = questionRungs{ix: p.ix, route: *r}
		}
	}
	s.fleet.mu.Unlock()
	if len(questions) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for id, q := range questions {
			q.eligible = s.questionRungAccess(ctx, q.ix, q.route.machine, q.route.ladder)
			questions[id] = q
		}
	}
	s.fleet.mu.Lock()
	for id, p := range s.fleet.interactions {
		r := p.route
		if r == nil || p.claimed || p.told || p.ix.Kind == proto.IxScreen {
			continue // A terminal question stays with its supervisor until an explicit escalation.
		}
		if !r.standaloneUntil.IsZero() {
			if !now.Before(r.standaloneUntil) && now.Before(p.ix.ExpiresAt) {
				p.route = nil
				p.ix.Delegating = false
				standalone = append(standalone, p.ix)
			}
			continue
		}
		if len(r.ladder) == 0 {
			toUser[r.todo] = append(toUser[r.todo], id)
			continue
		}
		ownerOnly := p.ix.Kind == proto.IxPermission || p.ix.Kind == proto.IxPlan
		release := ownerOnly && !r.parked && r.step+1 < len(r.ladder) && r.needsYouLocked(s)
		if !release {
			switch r.holdLocked(s, now, p.ix.ExpiresAt) {
			case cardpolicy.HoldPause:
				r.since = now // its conversation is on a turn: the hold starts again once the turn ends
				continue
			case cardpolicy.HoldWait:
				continue
			}
		}
		if r.parked {
			r.since, r.held = now, now
			if r.reminders < askRemindMax {
				r.reminders++
				reminds = append(reminds, up{r.todo, r.at(), p.ix, r.reminders, ""})
			}
			continue
		}
		var eligible []bool
		if p.ix.Kind == proto.IxQuestion && len(r.ladder) > 1 {
			q, checked := questions[id]
			if !checked || !p.ix.CreatedAt.Equal(q.ix.CreatedAt) || !r.held.Equal(q.route.held) {
				continue
			}
			eligible = q.eligible
		}
		next := r.nextStep(r.step+1, eligible)
		park := next == len(r.ladder)
		early := !release && now.Sub(r.since) < askHoldFor
		if park {
			if early {
				continue
			}
			next = r.nextStep(0, eligible)
			if next == len(r.ladder) {
				continue // the revocation sweep settles questions with a disallowed reviewer
			}
		}
		r.step, r.delivered = next, false
		r.since, r.held = now, now
		if !park {
			reason := fmt.Sprintf("not handled in %v", askHoldFor)
			if release {
				reason = "its supervisor needs the user"
			} else if early {
				reason = "undelivered and about to expire"
			}
			ups = append(ups, up{r.todo, r.at(), p.ix, r.step, reason})
			continue
		}
		// Past its last rung: back to the task's supervisor, not the user, and kept there.
		r.reminded, r.parked, r.reminders = true, true, 1
		reminds = append(reminds, up{r.todo, r.at(), p.ix, 1, ""})
	}
	s.fleet.mu.Unlock()
	for _, u := range ups {
		s.logf("ask %s: %s, up to %s", u.ix.ID, u.reason, u.to)
		s.signalAsk(u.todo, u.to, u.ix, u.step)
	}
	for _, u := range reminds {
		s.quietRemind(u.todo, u.to, u.ix, u.step)
	}
	for todo, ids := range toUser {
		s.logf("asks %v of task %s: no supervisor holds them, to the user", ids, todo)
		s.ringAsks(todo, ids, nil, escalation{})
	}
	for _, ix := range standalone {
		s.show(ix) // Restore the app controls without sending an alert to another surface.
	}
}

// needsYouLocked: the conversation holding the card needs the user itself, so it cannot handle an owner-only card.
// s.fleet.mu is held.
func (r *askRoute) needsYouLocked(s *Service) bool {
	to := r.at()
	if to == "" || r.machine == "" {
		return false
	}
	mk, ok := s.fleet.stateSince[[2]string{r.machine, to}]
	return ok && mk.state == proto.StateNeedsYou
}

// busyLocked: the conversation the card waits with is on a turn now, as the state the apps show it says: it is working
// through the card (or whatever else), so its hold does not run out meanwhile. s.fleet.mu is held.
func (r *askRoute) busyLocked(s *Service) bool {
	to := r.at()
	if to == "" || r.machine == "" {
		return false
	}
	mk, ok := s.fleet.stateSince[[2]string{r.machine, to}]
	return ok && mk.state == proto.StateWorking
}

// ringAsks tells the user of task todo's cards ids, still pending and not told yet, as one: the apps get each card
// (with the supervisor's context d, when it gave some) and the channels each card to answer, but only the first one
// pushes. Cards that come later are not folded into it: they go to the supervisor as any. d nil is a card without a
// supervisor's context (a route with no rung, askTick): a quiet task's cards then only go on the apps, as they did
// before routing (main_tasks_quiet: never pushed unless the supervisor says so), and so does a question restored after
// a restart, which may have rung the user before it. The cards rung.
//
// esc is an escalation's push level (escalateLevel): its push carries it, and a P1 one in low-distraction mode (held) is put on the
// apps and given to the hub as a P1 push only, which the hub holds for the "Needs you" list and the briefing: no alert,
// no Feishu card, no channel message.
func (s *Service) ringAsks(todo string, ids []string, d *proto.Delegate, esc escalation) []proto.Interaction {
	var list []proto.Interaction
	maybeTold := map[string]bool{}
	s.fleet.mu.Lock()
	for _, id := range ids {
		p := s.fleet.interactions[id]
		if p == nil || p.claimed || p.told {
			continue
		}
		if p.route != nil && p.route.maybeTold {
			maybeTold[id] = true
		}
		var from string
		if p.route != nil {
			from = p.route.at()
		}
		p.route = nil
		p.ix.Delegating = false
		p.ix.EscalatedTo = ""
		if esc.level != "" {
			p.ix.PushLevel = esc.level
		}
		if d != nil {
			c := *d
			p.ix.Delegate = &c
			if from != "" {
				appendEscalationHop(&p.ix, from, "owner", "", c, esc.whyOwner, time.Now())
			}
		}
		list = append(list, p.ix)
	}
	if len(list) > 0 && s.askUp.escalated == nil {
		s.askUp.escalated = map[string]escalatedCard{}
	}
	now := time.Now()
	for id, c := range s.askUp.escalated {
		if now.Sub(c.at) > escalatedKeep {
			delete(s.askUp.escalated, id)
		}
	}
	for _, ix := range list {
		s.askUp.escalated[ix.ID] = escalatedCard{
			todo:         todo,
			machineID:    ix.MachineID,
			sessionID:    ix.SessionID,
			sessionTitle: strings.TrimSpace(ix.SessionTitle),
			at:           now,
		}
	}
	s.fleet.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	s.tellRungAsks(list, d != nil, maybeTold, esc)
	return list
}

// tellRungAsks publishes cards after their routes have been released under fleet.mu.
func (s *Service) tellRungAsks(list []proto.Interaction, explicit bool, maybeTold map[string]bool, esc escalation) {
	pushed := false
	for _, ix := range list {
		if explicit {
			ix = s.suggestOnCard(ix) // a card a supervisor passed up may offer a standing rule (rule_suggest.go)
		}
		ix = s.tellApps(ix)
		if !explicit && (maybeTold[ix.ID] || s.quietSession(ix.MachineID, ix.SessionID)) {
			continue // a question that may have rung before, or a quiet task's: the apps, no second push
		}
		switch {
		case esc.held:
			s.recordConfirmationNotification(ix)
			s.heldAnnounced(ix.ID) // no Feishu card or channel message, now or when the channels catch up
			if !pushed {
				s.notifyInteractionAt(ix, s.machineName(ix.MachineID), false, esc.level, esc.key, esc.whyOwner)
			}
		case esc.level != "":
			s.recordConfirmationNotification(ix)
			if !pushed && !s.muted(ix.MachineID, ix.SessionID) {
				s.notifyInteractionAt(ix, s.machineName(ix.MachineID), s.linkCovers(ix), esc.level, esc.key, esc.whyOwner)
				go s.threadAgentAsks(ix)
			}
			s.InteractionAnnounced(context.Background(), InteractionAnnounced{Interaction: ix})
		default:
			s.tellUser(ix, !pushed)
		}
		pushed = true
	}
}

// waitingCards are the pending cards of task t's agents the user has not been told of: held by a supervisor, or put
// back on the apps after a restart without a route (its task is not supervised any more).
func (s *Service) waitingCards(t Todo, terminalOnly bool) []string {
	agents := map[[2]string]bool{}
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			agents[[2]string{a.MachineID, a.SessionID}] = true
		}
	}
	var ids []string
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for id, p := range s.fleet.interactions {
		if terminalOnly && p.ix.Kind != proto.IxScreen || p.ix.Kind == proto.IxScreen && p.route == nil {
			continue
		}
		if p.claimed || p.told || !routable(p.ix) || p.route == nil && p.ix.Delegating {
			continue // the user's already, or the assistant deciding on it for them (fleet_delegate.go): it tells the user itself
		}
		mid := p.ix.MachineID
		if s.devs != nil {
			mid = s.devs.Canonical(mid)
		}
		if p.route != nil && p.route.todo == t.ID || agents[[2]string{mid, p.ix.SessionID}] {
			ids = append(ids, id)
		}
	}
	return ids
}

// ---- ask_escalate (prompts/mcp/agents) ----

// escalation is how an escalated card rings (ringAsks): its push level and related key, and whether low-distraction mode holds it
// back from the phone. The zero value is a timeout's: the level the hub derives, as before.
type escalation struct {
	level, key, whyOwner string
	held                 bool
}

// quietPushWhys are the why_owner values whose escalation still pushes in low-distraction mode: what cannot be undone, what other
// people will see, and what only the owner knows. priority and acceptance wait for the "Needs you" list and the briefing.
var quietPushWhys = []string{whyIrreversible, whyVisible, whyOnlyOwnerKnow}

// escalateLevel is the push level of an escalation that says why the owner must decide (why_owner) and whether the
// supervisor marked it P0: P0 for one of quietPushWhys or the mark, else P1. With low-distraction mode off both push as before.
func escalateLevel(why string, p0 bool) string {
	if p0 || slices.Contains(quietPushWhys, why) {
		return assistantwire.LevelP0
	}
	return assistantwire.LevelP1
}

// toolAskEscalate hands the user a task's waiting cards or one taskless card held by the caller.
func (s *Service) toolAskEscalate(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		TodoID        string `json:"todo_id"`
		InteractionID string `json:"interaction_id"`
		Reason        string `json:"reason"`
		Recommend     string `json:"recommend"`
		WhyOwner      string `json:"why_owner"`
		P0            bool   `json:"p0"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	todoID, interactionID := strings.TrimSpace(a.TodoID), strings.TrimSpace(a.InteractionID)
	if (todoID == "") == (interactionID == "") {
		return "", errors.New("provide exactly one of todo_id and interaction_id")
	}
	a.WhyOwner = strings.TrimSpace(a.WhyOwner)
	if a.WhyOwner != "" && !slices.Contains(whyOwners, a.WhyOwner) {
		return "", fmt.Errorf("why_owner is one of %s", strings.Join(whyOwners, ", "))
	}
	const escalateReasonMaxRunes = 600
	reason, recommend := clip(cleanDecisionText(a.Reason), escalateReasonMaxRunes), clip(oneLine(a.Recommend), 120)
	if reason == "" {
		return "", errors.New("reason is required: in a sentence, what the user is to decide")
	}
	d := proto.Delegate{Reason: reason, Recommend: recommend}
	esc := escalation{level: escalateLevel(a.WhyOwner, a.P0), whyOwner: a.WhyOwner}
	esc.held = esc.level != assistantwire.LevelP0 && s.quietModeOn(ctx)
	if interactionID != "" {
		return s.escalateStandaloneAsk(ctx, self, interactionID, d, esc)
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return "", errTodosUnavailable
	}
	t, ok := s.todoNow(todoID)
	if !ok || t.DoneAt != nil || t.Supervision == nil {
		return "", fmt.Errorf("no open supervised task %s", a.TodoID)
	}
	terminalOnly := false
	main := s.isMain(ctx, self)
	if !main && !s.sameSupervisor(t.Supervision.Supervisor, self) && !s.backgroundSupervises(ctx, self, t) {
		above, _ := s.supervisorAboveTask(ctx, t)
		if above == "" || !s.sameSupervisor(above, self) {
			return "", fmt.Errorf("task %s is not yours to supervise: its supervisor or the main conversation escalates its cards", t.ID)
		}
		terminalOnly = true // The conversation above a worker's leader can escalate only its routed terminal question.
	}
	ids := s.waitingCards(t, terminalOnly)
	if len(ids) == 0 {
		return "", fmt.Errorf("task %s has no card waiting that the user has not been told of", t.ID)
	}
	if !main {
		if msg, forwarded, err := s.tryEscalateTodoToTier(ctx, self, t, ids, d, esc); forwarded || err != nil {
			return msg, err
		}
	}
	rung := s.ringAsks(t.ID, ids, &d, esc)
	if len(rung) == 0 {
		return "", fmt.Errorf("task %s has no card waiting any more", t.ID)
	}
	if esc.held {
		s.logf("ask_escalate of task %s by %s: low-distraction mode, why_owner %q: %d card(s) to the Needs you list, not pushed", t.ID, self, a.WhyOwner, len(rung))
	}
	cards := make([]prompts.SuperviseAsk, 0, len(rung))
	for _, ix := range rung {
		cards = append(cards, prompts.SuperviseAsk{ID: ix.ID, Kind: ix.Kind, Machine: s.machineName(ix.MachineID),
			Session: short(ix.SessionID), Text: noticeAsk(ix)})
	}
	for _, ix := range rung {
		s.fleet.mu.Lock()
		if c, ok := s.askUp.escalated[ix.ID]; ok {
			c.conversation = self
			s.askUp.escalated[ix.ID] = c
		}
		s.fleet.mu.Unlock()
		s.recordAskEscalation(ix, self, t.ID, recommend, esc)
		s.appendEscalatedAskFeed(ctx, self, t.ID, ix, d)
	}
	if !main {
		// The main conversation knows the user was asked, and what this leader recommends: it does not ask again.
		cfg := s.settings(ctx)
		s.signal(superviseSignal{Todo: t.ID, Kind: sigEscalated, To: cfg.Main, Key: "ask@" + rung[0].ID,
			Detail: reason, Ask: recommend, Cards: cards})
	}
	if esc.held {
		return fmt.Sprintf("Low-distraction mode is on and this is not the user's alone (why_owner %q, no p0): %d card(s) of task %s "+
			"went to their Needs you list and briefing without a push, with your reason and recommendation. Their answers go to the "+
			"agents and are kept as the task's decisions; don't ask them the same again. These cards cannot be escalated again: "+
			"next time, when the user must act on it themselves now, escalate with p0 or the right why_owner from the start.",
			a.WhyOwner, len(rung), t.ID), nil
	}
	return fmt.Sprintf("The user is asked now: %d card(s) of task %s went to them as one, with your reason and "+
		"recommendation. Their answers go to the agents and are kept as the task's decisions; don't ask them the same again.", len(rung), t.ID), nil
}

func (s *Service) nextEscalationTarget(ctx context.Context, self string, ix proto.Interaction, route askRoute, explicitOnly bool) (string, string) {
	cfg := s.settings(ctx)
	if self == "" || s.isMain(ctx, self) {
		return "", ""
	}
	dirID := s.leaderDirectionID(ctx, cfg, self)
	if dirID == "" {
		return "", ""
	}
	snap := s.projects().NewSessionRoutingSnapshot(ctx)
	var targets []string
	if explicitOnly {
		targets = snap.ExplicitEscalationsForMaster(dirID)
	} else {
		targets = snap.EscalationsForMaster(dirID)
	}
	visited := route.ladder
	if route.step >= 0 && route.step+1 < len(visited) {
		visited = visited[:route.step+1]
	}
	for _, cand := range targets {
		cand = strings.TrimSpace(cand)
		if cand == "" || s.sameSupervisor(cand, self) || s.sameSupervisor(cand, ix.SessionID) {
			continue
		}
		if slices.ContainsFunc(visited, func(r string) bool { return s.sameSupervisor(r, cand) }) {
			continue
		}
		mach := cfg.MachineID
		if s.isMain(ctx, cand) {
			mach = cfg.mainRouteMachine()
		} else {
			mach = s.conversationMachine(ctx, cand, cfg.MachineID)
		}
		mach = s.canonical(cmp.Or(mach, cfg.MachineID))
		if err := s.checkCardReviewerReference(ctx, s.referenceKey(mach, cand), ix); err != nil {
			continue
		}
		return cand, mach
	}
	return "", ""
}

func (s *Service) tryEscalateTodoToTier(ctx context.Context, self string, t Todo, ids []string, d proto.Delegate, esc escalation) (string, bool, error) {
	var firstIx proto.Interaction
	var firstRoute askRoute
	found := false
	s.fleet.mu.Lock()
	for _, id := range ids {
		if p := s.fleet.interactions[id]; p != nil && !p.claimed && !p.told && p.route != nil && p.route.todo == t.ID {
			firstIx, firstRoute, found = p.ix, *p.route, true
			break
		}
	}
	s.fleet.mu.Unlock()
	if !found {
		return "", false, nil
	}
	nextTo, nextMachine := s.nextEscalationTarget(ctx, self, firstIx, firstRoute, true)
	if nextTo == "" {
		return "", false, nil
	}
	now := time.Now()
	type movedCard struct {
		ix       proto.Interaction
		oldRoute askRoute
	}
	var moved []movedCard
	s.fleet.mu.Lock()
	for _, id := range ids {
		p := s.fleet.interactions[id]
		if p == nil || p.claimed || p.told || p.route == nil || p.route.todo != t.ID || !now.Before(p.ix.ExpiresAt) {
			continue
		}
		oldRoute := *p.route
		prefix := p.route.ladder
		if p.route.step >= 0 && p.route.step+1 <= len(prefix) {
			prefix = prefix[:p.route.step+1]
		}
		nextLadder := append(slices.Clone(prefix), nextTo)
		p.route.ladder = nextLadder
		p.route.step = len(nextLadder) - 1
		p.route.machine = nextMachine
		p.route.since, p.route.held = now, now
		p.route.parked, p.route.reminded, p.route.delivered = false, false, false
		p.ix.Delegate = &d
		p.ix.PushLevel = esc.level
		appendEscalationHop(&p.ix, self, nextTo, nextMachine, d, esc.whyOwner, now)
		moved = append(moved, movedCard{ix: p.ix, oldRoute: oldRoute})
	}
	s.fleet.mu.Unlock()
	if len(moved) == 0 {
		return "", false, fmt.Errorf("task %s has no card waiting any more", t.ID)
	}
	cards := make([]prompts.SuperviseAsk, 0, len(moved))
	for _, m := range moved {
		s.retireRoutedCardWakes(ctx, self, m.ix.ID, m.oldRoute)
		s.show(m.ix)
		s.publishSessions(m.ix.MachineID)
		if nextMachine != "" && nextMachine != m.ix.MachineID {
			s.publishSessions(nextMachine)
		}
		s.workEvent(m.ix.MachineID, m.ix.SessionID, "ask_escalated_tier", map[string]any{
			"by": self, "to": nextTo, "todo": t.ID, "card": m.ix.ID, "kind": m.ix.Kind,
			"reason": d.Reason, "recommend": d.Recommend, "why_owner": esc.whyOwner, "level": esc.level,
		})
		cards = append(cards, prompts.SuperviseAsk{ID: m.ix.ID, Kind: m.ix.Kind, Machine: s.machineName(m.ix.MachineID),
			Session: short(m.ix.SessionID), Text: noticeAsk(m.ix)})
	}
	s.signal(superviseSignal{Todo: t.ID, Kind: sigAsk, To: nextTo, Key: "escalate@" + moved[0].ix.ID,
		Detail: d.Reason, Ask: d.Recommend, Cards: cards})
	return fmt.Sprintf("Escalated %d card(s) of task %s to %s for review, with your reason and recommendation.", len(moved), t.ID, nextTo), true, nil
}

func appendEscalationHop(ix *proto.Interaction, from, to, machine string, d proto.Delegate, whyOwner string, at time.Time) {
	chain := slices.Clone(ix.EscalationChain)
	chain = append(chain, proto.EscalationHop{
		From:      from,
		To:        to,
		MachineID: machine,
		Reason:    d.Reason,
		Recommend: d.Recommend,
		WhyOwner:  whyOwner,
		At:        at.UTC(),
	})
	ix.EscalationChain = chain
	if to == "owner" {
		ix.EscalatedTo = ""
	} else {
		ix.EscalatedTo = to
	}
}

func (s *Service) escalateStandaloneAsk(ctx context.Context, self, id string, d proto.Delegate, esc escalation) (string, error) {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[id]
	if self == "" || p == nil || p.claimed || p.told || !p.answerDelivery.IsOpen() || p.route == nil || !time.Now().Before(p.ix.ExpiresAt) ||
		s.sameSupervisor(p.ix.SessionID, self) || !s.sameSupervisor(p.route.at(), self) {
		s.fleet.mu.Unlock()
		return "", fmt.Errorf("interaction %s is not a pending card held by you", id)
	}
	if todo := p.route.todo; todo != "" {
		s.fleet.mu.Unlock()
		return "", fmt.Errorf("interaction %s belongs to a task; escalate with todo_id %s", id, todo)
	}
	route := *p.route
	ix := p.ix
	heldAt := p.route.held
	s.fleet.mu.Unlock()

	if nextTo, nextMachine := s.nextEscalationTarget(ctx, self, ix, route, false); nextTo != "" {
		now := time.Now()
		s.fleet.mu.Lock()
		p = s.fleet.interactions[id]
		if p == nil || p.claimed || p.told || !p.answerDelivery.IsOpen() || p.route == nil || !now.Before(p.ix.ExpiresAt) ||
			!p.route.held.Equal(heldAt) || !s.sameSupervisor(p.route.at(), self) {
			s.fleet.mu.Unlock()
			return "", fmt.Errorf("interaction %s is not a pending card held by you", id)
		}
		prefix := p.route.ladder
		if p.route.step >= 0 && p.route.step+1 <= len(prefix) {
			prefix = prefix[:p.route.step+1]
		}
		nextLadder := append(slices.Clone(prefix), nextTo)
		p.route.ladder = nextLadder
		p.route.step = len(nextLadder) - 1
		p.route.machine = nextMachine
		p.route.routedAt, p.route.since, p.route.held = now, now, now
		p.route.delivered = false
		if !p.route.standaloneUntil.IsZero() && p.route.standaloneUntil.Before(p.ix.ExpiresAt) {
			if remaining := p.ix.ExpiresAt.Sub(now); remaining > 0 {
				p.route.standaloneUntil = now.Add(min(askHoldFor, remaining/2))
			}
		}
		p.ix.Delegate = &d
		p.ix.PushLevel = esc.level
		appendEscalationHop(&p.ix, self, nextTo, nextMachine, d, esc.whyOwner, now)
		updatedIx := p.ix
		s.fleet.mu.Unlock()

		src := s.inputCardSource(updatedIx, false)
		data := prompts.RoutedCard{
			Language:            string(s.lang(ctx)),
			EscalatedBy:         self,
			EscalationReason:    d.Reason,
			EscalationRecommend: d.Recommend,
			EscalationWhyOwner:  esc.whyOwner,
		}
		if src == cardConfirmOutbound {
			data.Target = s.outboundCardTarget(ctx, updatedIx, s.settings(ctx).Main)
		}
		msg := routedCardRelay(updatedIx, src, now, data)
		if _, err := s.queueRelayDurable(nextTo, msg); err != nil {
			s.fleet.mu.Lock()
			if cur := s.fleet.interactions[id]; cur != nil && cur.route != nil && cur.route.held.Equal(now) {
				restored := route
				cur.route = &restored
				cur.ix.Delegate = ix.Delegate
				cur.ix.PushLevel = ix.PushLevel
				cur.ix.EscalationChain = ix.EscalationChain
				cur.ix.EscalatedTo = ix.EscalatedTo
			}
			s.fleet.mu.Unlock()
			return "", fmt.Errorf("could not deliver escalated card to %s: %w", nextTo, err)
		}
		s.retireRoutedCardWakes(ctx, self, id, route)
		s.show(updatedIx)
		s.publishSessions(updatedIx.MachineID)
		if nextMachine != "" && nextMachine != updatedIx.MachineID {
			s.publishSessions(nextMachine)
		}
		s.drainAfter(nextMachine, nextTo, 0)
		s.publish(ctx)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_escalated_tier", map[string]any{
			"by": self, "to": nextTo, "card": ix.ID, "kind": ix.Kind,
			"reason": d.Reason, "recommend": d.Recommend, "why_owner": esc.whyOwner, "level": esc.level,
		})
		return fmt.Sprintf("Escalated card %s to %s for review, with your reason and recommendation. Wait for their decision or follow-up.", id, nextTo), nil
	}

	s.fleet.mu.Lock()
	p = s.fleet.interactions[id]
	if p == nil || p.claimed || p.told || !p.answerDelivery.IsOpen() || p.route == nil || !time.Now().Before(p.ix.ExpiresAt) ||
		!p.route.held.Equal(heldAt) || !s.sameSupervisor(p.route.at(), self) {
		s.fleet.mu.Unlock()
		return "", fmt.Errorf("interaction %s is not a pending card held by you", id)
	}
	route = *p.route
	ix = p.ix
	ix.Delegating, ix.Delegate, ix.PushLevel = false, &d, esc.level
	appendEscalationHop(&ix, self, "owner", "", d, esc.whyOwner, time.Now())
	if ix.Resumable {
		// Save before releasing authority. Restoration must see the same handoff.
		if err := s.saveStandaloneHandoff(ctx, ix); err != nil {
			s.fleet.mu.Unlock()
			return "", fmt.Errorf("could not save the card handoff: %w", err)
		}
	}
	p.route, p.told, p.handedToOwner = nil, true, true
	p.ix.Delegating, p.ix.Delegate, p.ix.PushLevel = ix.Delegating, ix.Delegate, ix.PushLevel
	p.ix.EscalationChain, p.ix.EscalatedTo = ix.EscalationChain, ix.EscalatedTo
	if s.askUp.escalated == nil {
		s.askUp.escalated = map[string]escalatedCard{}
	}
	now := time.Now()
	for eid, c := range s.askUp.escalated {
		if now.Sub(c.at) > escalatedKeep {
			delete(s.askUp.escalated, eid)
		}
	}
	s.askUp.escalated[ix.ID] = escalatedCard{
		conversation: self,
		machineID:    ix.MachineID,
		sessionID:    ix.SessionID,
		sessionTitle: strings.TrimSpace(ix.SessionTitle),
		at:           now,
	}
	s.fleet.mu.Unlock()

	s.retireRoutedCardWakes(ctx, self, id, route)
	s.tellRungAsks([]proto.Interaction{ix}, true, nil, esc)
	s.publishSessions(ix.MachineID)
	s.recordAskEscalation(ix, self, "", d.Recommend, esc)
	s.appendEscalatedAskFeed(ctx, self, "", ix, d)
	if esc.held {
		return "The card is in the user's Needs you list and briefing without a push, with your reason and recommendation.", nil
	}
	return "The user is asked now, with your reason and recommendation.", nil
}

type standaloneHandoffStore interface {
	SaveInteractionHandoff(context.Context, proto.Interaction) error
}

func (s *Service) saveStandaloneHandoff(ctx context.Context, ix proto.Interaction) error {
	st, ok := s.store().(standaloneHandoffStore)
	if !ok {
		return errNoTable
	}
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	return st.SaveInteractionHandoff(ctx, ix)
}

func (s *Service) recordAskEscalation(ix proto.Interaction, self, todo, recommend string, esc escalation) {
	// Card, kind and recommend are what a suggested rule counts the owner's answer against (rule_suggest.go).
	s.workEvent(ix.MachineID, ix.SessionID, "ask_escalated", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind,
		"recommend": recommend, "why_owner": esc.whyOwner, "level": esc.level, "held": esc.held})
}

// ---- the answers, as the task's decisions ----

// askAnswered keeps a supervisor's answer to a card of task todo (interaction_answer on a routed card) as the
// task's decision: the agent's call, not the user's, made by conversation self.
func (s *Service) askAnswered(ctx context.Context, todo, self string, ix proto.Interaction, answers map[string]string, reason string) {
	st := s.todoDB()
	if st == nil || todo == "" {
		return
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote := false
	for i, q := range ix.Questions {
		c := decisionText(answers[q.Question])
		if c == "" {
			continue
		}
		ok, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo,
			Question: decisionText(q.Question), Choice: c, Reason: decisionText(reason), Source: db.DecisionAgent,
			SourceSession: self, SourceMessage: ix.ID, CreatedAt: at.Add(time.Duration(i) * time.Microsecond)})
		if err != nil {
			s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
			return
		}
		wrote = wrote || ok
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
}

// userApprovalWords are the riskyWords (agents_work_turns.go) that make an approval the user's own rather than its
// supervisor's: what goes out in their name (a message, a reply, a comment), spending money, and deleting. Pushing,
// merging and deploying are not among them: those are the supervisor's within the task the user asked for.
var userApprovalWords = []string{"发消息", "回复", "评论", "comment", "send", "发送", "删除", "delete", "购买", "付费", "续费", "充值"} // i18n-ignore: matched against the card

// userApprovalActionVerbs are tool-name verbs, normalized by connector.WriteVerb, that delete or spend even when the
// payload has no risk word. Outward verbs use the connector gate's existing list (outboundVerbs in card_layers.go).
var userApprovalActionVerbs = []string{"delete", "remove", "destroy", "erase", "purge", "trash", "buy", "purchase", "pay", "charge"}

// localFileEditPermission reports whether ix's payload is local file data. Antigravity's ACP permission
// callback passes the display title to mapToolCall, so a local write arrives as "File <path>" with the
// original raw input instead of map.js's canonical Write/Edit name. Recognize that display shape only
// with a known string write/edit field; a path-like title alone never suppresses action classification.
func localFileEditPermission(ix proto.Interaction) bool {
	switch ix.ToolName {
	case "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch":
		return true
	}
	path, ok := strings.CutPrefix(ix.ToolName, "File ")
	if !ok || strings.TrimSpace(path) == "" {
		return false
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(ix.ToolInput, &input) != nil {
		return false
	}
	for _, key := range [...]string{
		"CodeContent", "Content", "content",
		"TargetContent", "Target", "old_string",
		"ReplacementContent", "Replacement", "new_string",
	} {
		raw, exists := input[key]
		if !exists {
			continue
		}
		var content string
		if json.Unmarshal(raw, &content) == nil {
			return true
		}
	}
	return false
}

var localTerminalInputPrompt = lazyre.New(`(?i)^(?:would you like to )?send input to (?:an existing )?terminal\b(?:[ \t]+[0-9]+\b)?\??`)

func stripLocalTerminalInputPrompt(text string) string {
	return localTerminalInputPrompt.ReplaceAllString(text, "")
}

func terminalInputRiskText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return string(raw)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return string(raw)
	}
	var parts []string
	for decoder.More() {
		key, err := decoder.Token()
		var value json.RawMessage
		if err != nil || decoder.Decode(&value) != nil {
			return string(raw)
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			text = string(value)
		} else if key == "title" || key == "detail" {
			text = stripLocalTerminalInputPrompt(text)
		}
		parts = append(parts, key.(string), text)
	}
	return strings.Join(parts, "\n")
}

func permissionRiskContext(ix proto.Interaction) (string, string) {
	tool, input := ix.ToolName, string(ix.ToolInput)
	if ix.Kind == proto.IxPermission && !ix.OutwardWrite && ix.DecisionClass == "" && ix.GatedCommand == nil &&
		ix.EditableText == "" && len(ix.SenderOptions) == 0 && ix.MCPServerName == "" && ix.MCPConfigSource == "" {
		name := strings.ToLower(strings.TrimSpace(tool))
		bare := name == "send_command_input" || name == "send_input"
		if bare || tool == "Codex" {
			if bare {
				tool = ""
			}
			ix.ToolTitle = stripLocalTerminalInputPrompt(ix.ToolTitle)
			ix.Summary = stripLocalTerminalInputPrompt(ix.Summary)
			ix.Reason = stripLocalTerminalInputPrompt(ix.Reason)
			input = terminalInputRiskText(ix.ToolInput)
		}
	}
	return tool, strings.ToLower(strings.Join([]string{tool, ix.ToolTitle, ix.Summary, ix.Reason, ix.Plan, ix.EditableText, input}, "\n"))
}

// userApproval says why permission or plan card ix is the user's to allow, not its supervisor's ("" when the
// supervisor may allow it; either may always deny it): it asks for a form or a secret, it is an owner-action proposal
// or a secret hand-off, or its actual action goes out in the user's name, spends money or deletes. A local file edit's
// payload is data, not an outward or destructive action; known tool actions are classified structurally before the
// remaining text falls back to userApprovalWords.
func userApproval(ix proto.Interaction) string {
	switch {
	case len(ix.Fields) > 0, ix.Secret, ix.Elicitation != nil:
		return "asks for a form or a secret, which only the user fills in"
	case ix.OwnerProposal, ix.ApprovalBatchID != "", ix.ToolName == proto.SecretHandoffTool:
		return "is an owner action"
	}
	if ix.Kind == proto.IxPermission && (ix.ToolName == "Skill" || localFileEditPermission(ix)) {
		// Skill only loads instructions; later tool calls are classified on their own.
		return ""
	}
	tool, text := permissionRiskContext(ix)
	if verb := connector.WriteVerb(tool); slices.Contains(outboundVerbs, verb) || slices.Contains(userApprovalActionVerbs, verb) {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (tool action %s)", verb)
	}
	var hit []string
	for _, w := range userApprovalWords {
		if strings.Contains(text, w) {
			hit = append(hit, w)
		}
	}
	if len(hit) > 0 {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (%s)", strings.Join(hit, ", "))
	}
	return ""
}

func readOnlyCommand(ix proto.Interaction) bool { return shellread.PermissionCard(ix) }

// permissionDecisionClass classifies a node- or Codex-originated permission card that userApproval
// reserves for the owner (by tool action verb or owner-decision risk word) into its trusted six-class
// DecisionClass. Ordinary execution permissions, local file edits, Skill loads, secrets/forms, and
// already-marked OutwardWrite/OwnerProposal cards return "" so routing and existing sources stay unchanged.
func permissionDecisionClass(ix proto.Interaction) proto.DecisionClass {
	if ix.Kind != proto.IxPermission || secretOrForm(ix) || ix.OutwardWrite || ix.Elicitation != nil ||
		ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.ToolName == proto.SecretHandoffTool {
		return ""
	}
	if ix.ToolName == "Skill" || localFileEditPermission(ix) {
		return ""
	}
	tool, text := permissionRiskContext(ix)
	if verb := connector.WriteVerb(tool); slices.Contains(outboundVerbs, verb) || slices.Contains(userApprovalActionVerbs, verb) {
		if class := proto.ConnectorVerbDecisionClass(verb); class.Valid() {
			return class
		}
	}
	return approvalWordsDecisionClass(text)
}

// answeredApproval allows (or denies) permission or plan card ix of task todo for its supervisor, conversation self,
// and keeps that as the task's decision: the supervisor's call, made by self, never the user's. The agent gets it
// marked as the assistant's answer (AnsweredBy), with reason.
func (s *Service) answeredApproval(ctx context.Context, todo, self string, ix proto.Interaction, allow bool, reason string) error {
	r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, Reason: reason}
	if ix.Kind == proto.IxPlan {
		r.Approve = &allow
		if allow {
			r.Mode = "default"
		} else {
			r.Feedback = reason
		}
	} else {
		r.Allow = &allow
		if !allow {
			r.Message = reason
		}
	}
	if !allow {
		s.fleet.mu.Lock()
		upper := false
		if pending := s.fleet.interactions[ix.ID]; pending != nil && pending.route != nil && len(pending.route.ladder) > 0 {
			upper = !s.sameSupervisor(self, pending.route.ladder[0])
		}
		s.fleet.mu.Unlock()
		r.ReceiptMessage = cardreceipt.Deny(s.lang(ctx), ix.Kind, cardreceipt.ActorFromAnsweredBy(r.AnsweredBy, !upper, upper), reason)
	}
	expected := &interactionExpectation{occurrence: &ix}
	if nativeLocalApproval(ix) {
		s.fleet.mu.Lock()
		pending := s.fleet.interactions[ix.ID]
		if pending == nil || pending.route == nil || !sameApprovalOccurrence(ix, pending.ix) || pending.route.todo != todo {
			s.fleet.mu.Unlock()
			return errNotPending
		}
		held, worker := pending.route.held, pending.route.worker
		s.fleet.mu.Unlock()
		if worker != "" {
			task, linked := s.taskOf(ctx, s.canonical(ix.MachineID), worker)
			if !linked || task.ID != todo || s.cardDispatch(ctx, ix) != worker {
				return errNotPending
			}
			expected.routeHeldAt, expected.supervisorDecision = &held, true
		}
	}
	if err := s.resolveAnswerAt(context.Background(), ix.ID, r, false, nil, nil, expected); err != nil {
		return err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "allow": allow})
	st := s.todoDB()
	if st == nil || todo == "" {
		return nil
	}
	l := s.lang(ctx)
	q, c := decisionText(interactionQuestion(l, ix)), decisionText(resolutionText(l, ix, r))
	if q == "" || c == "" {
		return nil
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c,
		Reason: decisionText(reason), Source: db.DecisionAgent, SourceSession: self, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return nil
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
	return nil
}

// answeredScreen picks option o of terminal dialog ix of task todo for its supervisor, conversation self, as
// answeredApproval allows a permission: the keys go to the agent's terminal (the card's own answer, screenAnswer), the
// history and the channels say the assistant answered (AnsweredBy), and the pick is kept as the task's decision, made
// by self, never the user's.
func (s *Service) answeredScreen(ctx context.Context, todo, self string, ix proto.Interaction, o screen.Option, reason string) error {
	r := proto.Resolution{Option: o.Key, AnsweredBy: proto.AnsweredByAssistant, Reason: reason}
	if err := s.resolveRemembered(ix.ID, r, false); err != nil {
		return err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "option": o.Key})
	st := s.todoDB()
	if st == nil || todo == "" {
		return nil
	}
	l := s.lang(ctx)
	q, c := decisionText(screenQuestion(l, ix)), decisionText(o.Label)
	if q == "" || c == "" {
		return nil
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c,
		Reason: decisionText(reason), Source: db.DecisionAgent, SourceSession: self, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return nil
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
	return nil
}

// escalatedResolved keeps the user's answer to an approval or plan they got through an escalation as the task's
// decision (a question's answer is kept as every card's is, cardDecisions), so a later card cannot quietly go the other way.
func (s *Service) escalatedResolved(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	if status == "failed" {
		return // a Codex card the node could not answer is open again: its next answer counts
	}
	s.settleEscalatedAskFeed(ctx, ix.ID, status, endedByOf(status, &r), &ix, &r)
	s.fleet.mu.Lock()
	card, ok := s.askUp.escalated[ix.ID]
	delete(s.askUp.escalated, ix.ID)
	s.fleet.mu.Unlock()
	todo := card.todo
	st := s.todoDB()
	if !ok || todo == "" || st == nil || status != "resolved" || r.Dismiss || ix.Kind == proto.IxQuestion {
		return
	}
	if r.AnsweredBy != "" || r.Late {
		return // answered for the user (the assistant, a supervisor, the terminal, a default), not the user's own decision
	}
	l := s.lang(ctx)
	q, c := decisionText(interactionQuestion(l, ix)), decisionText(resolutionText(l, ix, r))
	if q == "" || c == "" {
		return
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c,
		Source: db.DecisionCard, SourceMachine: ix.MachineID, SourceSession: ix.SessionID, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
}
