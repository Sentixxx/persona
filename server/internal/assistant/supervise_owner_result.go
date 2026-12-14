package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

var errOwnerResultNeedsReview = errors.New("bare accepted refused: the owner needs this task's result; use accepted with user_check: true to show the result, or needs_user if the owner has a decision to make")

// ownerResultDelivery is bound to the Agent work and conversation checked before the review. For a
// same-turn delivery, notice must be committed with the closure. A promotion alone can leave an empty turn.
type ownerResultDelivery struct {
	task     Todo
	work     time.Time
	after    time.Time
	agents   []turnLook
	archived map[SessionRef]ownerResultArchivedProof
	replyID  string
	notice   *FeedItem
}

// ownerResultArchivedProof is a settled session that has left the live
// inventory. row is synthetic settlement evidence, never a live observation;
// end comes from its independently read persisted turn.
type ownerResultArchivedProof struct {
	row proto.Session
	end turnClose
}

// ownerResultRelayTurn correlates the delivered wake with the turn that raised its review.
// A digest about multiple tasks can still deliver each explicitly in a review notice.
func (s *Service) ownerResultRelayTurn(ctx context.Context, to string, msg relayMsg) proto.TaskResultTurnID {
	signals, _ := decodeDigestSignals(msg.Signals)
	if len(signals) != 1 || signals[0].Kind != sigReview || !turnSignalKind(signals[0]) {
		return ""
	}
	g := signals[0]
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Origin != to || t.PlanID == "" || t.DoneAt != nil {
		return ""
	}
	turn, ok := s.turnOf(ctx, t.ID)
	if !ok || turn.State != turnDone || !turn.Signal.matches(g) || !s.taskWorkCurrent(t.ID, turn.Work) {
		return ""
	}
	return proto.TaskResultTurnID(receiptID(t.ID, turn))
}

// checkOwnerResultBeforeAccept separates delivery of an investigation from requests for owner action.
// The group Inbox and explicit owner gates still take precedence over visible replies.
func (s *Service) checkOwnerResultBeforeAccept(ctx context.Context, self string, t Todo, in conclusionInput) (*ownerResultDelivery, error) {
	// A selected option in the current review is an owner action. An expired, superseded or previous
	// decision does not establish that the owner settled the current result.
	if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == reviewNeedsUser {
		if a, ok := s.askCopy(t.ID); ok && decideAsk(&a) && a.OutsideID == "" && !a.ByDefault &&
			!a.Superseded && !a.AcceptedAt.IsZero() && !a.AskedAt.Before(r.At) && !acceptAskStale(&a, t) &&
			(a.OptionTaken || a.Chosen == "" && a.Response == "" && a.AgentReply == nil) {
			return nil, nil
		}
	}
	group, err := s.inboxItemIsGroup(ctx, t.InboxItem)
	if err != nil {
		return nil, err
	}
	if group {
		return nil, errOwnerResultNeedsReview
	}
	if t.PlanID == "" {
		return nil, nil
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if errors.Is(err, errTaskNotInPlan) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read task assignment before accepting: %w", err)
	}
	if !p.Tasks[i].Readonly || !p.Tasks[i].UserRequested {
		return nil, nil
	}
	if state := t.Supervision.state(t); state == reviewUserCheck || state == reviewNeedsUser {
		return nil, errOwnerResultNeedsReview
	}
	delivery := s.ownerResultDelivery(ctx, self, t, in)
	if delivery == nil {
		return nil, fmt.Errorf("%w. A read-only result can also close after a visible reply following the latest result in the original conversation, or with the result in reason or note in an open owner or supervision turn there", errOwnerResultNeedsReview)
	}
	return delivery, nil
}

func (s *Service) ownerResultDelivery(ctx context.Context, self string, t Todo, in conclusionInput) *ownerResultDelivery {
	if t.Origin == "" || s.isLeaderRef(t.Origin) || s.isBackground(ctx, s.supervisionHoldKey(ctx, t.Origin)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	delivery := &ownerResultDelivery{task: t, work: s.taskStretch(t)}
	if heard, _ := s.turnStartHeard(t.ID); heard && !s.ownerResultCompactTail(ctx, t) {
		// The last stopped row predates a start the hub has already heard. That
		// start is a real new stretch unless the worker page's tail is only the
		// runtime compaction fragment of the already judged result turn; a genuine
		// resume still blocks the bare accept.
		return nil
	}
	turn, _ := s.turnOf(ctx, t.ID)
	agents, gone, archived, ok := s.ownerResultAgents(ctx, t, turn)
	if !ok || !taskAgentsSettledCurrent(t, s.rowsProven(agents), gone) {
		return nil
	}
	delivery.archived = archived
	var resultTurnEnd time.Time
	for _, agent := range currentTaskAgents(agents, gone) {
		proof, isArchived := archived[SessionRef{MachineID: agent.MachineID, SessionID: agent.SessionID}]
		if s.devs != nil && !isArchived {
			// The final guard reads the same raw inventory, without the app's state decorations.
			raw, ok := s.nodeSession(agent.MachineID, agent.SessionID)
			if !ok || raw.Starting || raw.Status == proto.StatusWorking || raw.Rev != agent.Rev ||
				raw.Rev == 0 && !raw.UpdatedAt.Equal(agent.UpdatedAt) {
				return nil
			}
			delivery.agents = append(delivery.agents, lookOf(raw))
		}
		end := proof.end
		if !isArchived {
			end = s.ownerResultAgentEnd(ctx, t.ID, agent, turn)
		}
		if end.At.IsZero() {
			return nil
		}
		if turn.State == turnDone && turn.of(agent, end) {
			resultTurnEnd = end.At
		}
		delivery.after = maxTime(delivery.after, end.At)
	}
	if t.ReopenedAt != nil {
		delivery.after = maxTime(delivery.after, *t.ReopenedAt)
	}
	machine := s.conversationMachine(ctx, t.Origin, "")
	var resultTurn proto.TaskResultTurnID
	if !resultTurnEnd.IsZero() && resultTurnEnd.Equal(delivery.after) && s.taskWorkCurrent(t.ID, turn.Work) {
		resultTurn = proto.TaskResultTurnID(receiptID(t.ID, turn))
	}
	replyID, supervising := s.ownerResultHistory(ctx, machine, t.Origin, delivery.after, resultTurn)
	if replyID != "" {
		delivery.replyID = replyID
		return delivery
	}
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	result := cmp.Or(strings.TrimSpace(in.Reason), in.Note)
	if self != t.Origin || caller.machine != "" && !s.sameMachine(machine, caller.machine) || !supervising || result == "" {
		return nil
	}
	delivery.notice = s.ownerResultNotice(ctx, t, result)
	return delivery
}

// ownerResultAgents adds only those missing rows whose archived completion can
// be proven independently. Supersession stays fixed to the actual live inventory:
// a synthetic archived row must never hide an older live worker that still runs.
func (s *Service) ownerResultAgents(ctx context.Context, t Todo, turn taskTurn) (
	agents []proto.Session, gone map[[2]string]bool, archived map[SessionRef]ownerResultArchivedProof, ok bool,
) {
	agents = s.taskAgents(ctx, t)
	gone = supersededAgents(t, agents)
	for _, link := range t.Agents {
		key := [2]string{link.MachineID, link.SessionID}
		if !link.active() || gone[key] {
			continue
		}
		listed := slices.ContainsFunc(agents, func(row proto.Session) bool {
			return row.MachineID == link.MachineID && sessionNamesID(row, link.SessionID)
		})
		if listed {
			continue
		}
		proof, proved := s.ownerResultArchivedAgent(ctx, t, link, turn)
		if !proved {
			return nil, nil, nil, false
		}
		if archived == nil {
			archived = make(map[SessionRef]ownerResultArchivedProof)
		}
		ref := SessionRef{MachineID: link.MachineID, SessionID: link.SessionID}
		archived[ref] = proof
		agents = append(agents, proof.row)
	}
	return agents, gone, archived, true
}

// ownerResultArchivedAgent proves a missing live row without treating absence
// itself as completion. The machine's current connection must have listed its
// sessions, a fresh node probe must still omit the session, no interaction may
// wait for it, and its persisted last turn must close through the same proof
// required of a listed session (or an exact unnamed turnDone receipt).
func (s *Service) ownerResultArchivedAgent(ctx context.Context, t Todo, link TodoAgent, turn taskTurn) (ownerResultArchivedProof, bool) {
	if s.physicalDevices() == nil || !s.physicalSessionMissing(ctx, link.MachineID, link.SessionID) ||
		s.ownerResultArchivedInteractionPending(link.MachineID, link.SessionID) {
		return ownerResultArchivedProof{}, false
	}
	row := proto.Session{MachineID: link.MachineID, SessionID: link.SessionID, Agent: link.Agent, Status: proto.StatusDone}
	if turn.State == turnDone && turn.Machine == link.MachineID && turn.Session == link.SessionID {
		row.Rev, row.UpdatedAt = turn.Rev, turn.Seen
	}
	end := s.ownerResultAgentEnd(ctx, t.ID, row, turn)
	if end.At.IsZero() {
		return ownerResultArchivedProof{}, false
	}
	return ownerResultArchivedProof{row: row, end: end}, true
}

// ownerResultArchivedInteractionPending reads only the manager's in-memory
// pending inventory. It is safe at both the initial proof and the DB transaction's
// final guard; an unknown or archived row must not make an open card disappear.
func (s *Service) ownerResultArchivedInteractionPending(machine, session string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID == machine && p.ix.SessionID == session {
			return true
		}
	}
	return false
}

func (s *Service) ownerResultAgentEnd(ctx context.Context, todo string, agent proto.Session, turn taskTurn) turnClose {
	var page historyPage
	if agent.Starting || s.call(ctx, agent.MachineID, DeviceSessionItems, map[string]any{
		"session_id": agent.SessionID, "turns": 1, "lazy_images": true,
	}, &page) != nil || !ownerResultPageUsable(page, false) {
		return turnClose{}
	}
	_, items := splitLastTurn(page.Items)
	if end, closed := turnEndForSession(agent, items); closed {
		return end
	}
	// Older runtimes may omit a turn end. Use only the manager's receipt for this exact stopped row.
	if turn.State == turnDone && turn.Machine == agent.MachineID && turn.Session == agent.SessionID &&
		turn.Key == "" && turn.Open != "" && turn.Open == turnOpen(items) && !taskTurnAwaitingAnswer(items) &&
		turn.Rev == agent.Rev && turn.Seen.Equal(agent.UpdatedAt) && !turn.At.IsZero() && s.taskWorkCurrent(todo, turn.Work) {
		return turnClose{At: maxTime(turn.Seen, turn.At)}
	}
	return turnClose{}
}

// ownerResultHistory uses the conversation's persisted history, including retired logical segments. Never
// use unread or last-text summaries here, which can outlive a reply or include folded work.
func (s *Service) ownerResultHistory(ctx context.Context, machine, conversation string, after time.Time, turn proto.TaskResultTurnID) (replyID string, supervising bool) {
	var items []proto.Item
	var history string
	before := 0
	for range conversationAttentionScan {
		params := map[string]any{"session_id": conversation, "turns": 8, "lazy_images": true}
		if before > 0 {
			params["before_seq"] = before
		}
		var page struct {
			historyPage
			MoreBefore bool `json:"more_before"`
		}
		if err := s.call(ctx, machine, DeviceSessionItems, params, &page); err != nil || !ownerResultPageUsable(page.historyPage, true) {
			return "", false
		}
		if len(page.Items) == 0 {
			break
		}
		if before > 0 && page.History != history {
			break
		}
		history = page.History
		first := page.Items[0].Seq
		if before > 0 && page.Items[len(page.Items)-1].Seq >= before {
			break // an older node may ignore before_seq
		}
		items = append(page.Items, items...)
		replyID, supervising = transcript.AssistantReplyDelivery(items, after, conversation, turn)
		if replyID != "" || first <= 1 || !(page.MoreBefore || page.More || page.HasMore != nil && *page.HasMore) {
			break
		}
		before = first
	}
	return replyID, supervising
}

func ownerResultPageUsable(page historyPage, checkSupervisionTools bool) bool {
	if page.Partial || page.Fallback {
		return false
	}
	var uses map[string]proto.Item
	if checkSupervisionTools {
		uses = make(map[string]proto.Item)
		for _, item := range page.Items {
			if item.Kind == proto.KindToolUse && item.ToolUseID != "" {
				uses[item.ToolUseID] = item
			}
		}
	}
	for _, item := range page.Items {
		if item.Stored == nil || item.Stored.Complete {
			continue
		}
		if item.Wake || item.SupervisionUser || item.Injected != nil || item.Fold != nil {
			return false
		}
		switch item.Kind {
		case proto.KindToolResult:
			if checkSupervisionTools && item.ToolUseID != "" {
				use, ok := uses[item.ToolUseID]
				if !ok || transcript.IsSupervisionToolName(use.ToolName) {
					return false
				}
			}
		case proto.KindToolUse:
			if checkSupervisionTools && transcript.IsSupervisionToolName(item.ToolName) {
				return false
			}
		case proto.KindThinking:
		case proto.KindImage, proto.KindVisualization:
			if item.FullSize != 0 || item.Stored.SourceBytes > conversationlog.MaxItemBytes {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (d *ownerResultDelivery) messageID() string {
	if d == nil {
		return ""
	}
	if d.notice != nil {
		return d.notice.ID
	}
	return d.replyID
}

// current rechecks the proof at the review transaction's final guard without making any RPC or DB calls.
func (d *ownerResultDelivery) current(s *Service, t Todo) bool {
	if d == nil || t.DoneAt != nil {
		return true
	}
	if d.messageID() == "" || t.ID != d.task.ID || t.Origin != d.task.Origin || t.PlanID != d.task.PlanID || t.InboxItem != d.task.InboxItem ||
		!sameOptionalTime(t.ReopenedAt, d.task.ReopenedAt) || !slices.EqualFunc(t.Agents, d.task.Agents, sameOwnerResultAgent) || !s.taskWorkCurrent(t.ID, d.work) {
		return false
	}
	if (t.Supervision == nil) != (d.task.Supervision == nil) || t.Supervision != nil && t.Supervision.Round != d.task.Supervision.Round {
		return false
	}
	if state := t.Supervision.state(t); state == reviewUserCheck || state == reviewNeedsUser {
		return false
	}
	for _, observed := range d.agents {
		current, ok := s.nodeSessionNoDB(observed.Machine, observed.Session)
		if !ok || current.Starting || lookOf(current) != observed {
			return false
		}
	}
	for _, proof := range d.archived {
		// No RPC or DB read is allowed here. The current connection must still
		// have a known list that omits the archived session; any reappearance,
		// disconnect, reconnection grace or newly pending interaction refuses.
		if proof.end.At.IsZero() ||
			!physicalSessionUnlisted(s.physicalDevices(), proof.row.MachineID, proof.row.SessionID) ||
			s.ownerResultArchivedInteractionPending(proof.row.MachineID, proof.row.SessionID) {
			return false
		}
	}
	return true
}

func sameOwnerResultAgent(a, b TodoAgent) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt) &&
		sameOptionalTime(a.ReleasedAt, b.ReleasedAt) && sameOptionalTime(a.DismissedAt, b.DismissedAt)
}
