package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stalled leads (docs/assistant/agent-work.md, "Stalled leads"). A task leader's agent (leadsTask) that stalls
// holds up all of its workers, so beyond the ordinary stalled signal to its supervisor it is escalated on its own
// (agentevent.Escalation): the first stall puts one nudge into its session through the ordinary send path (a
// watchdog event, kept and deduplicated per stall stretch, so a restarted manager does not nudge the same stretch
// twice); a second consecutive stall, with no structured progress since the nudge, tells the owner once.
//
// Where no structured signal exists (a stall is exactly that: the transcript and progress book did not move), the
// lead's screen is sampled and fingerprinted (agentevent.ScreenHash: spinner and timer lines and every digit dropped).
// A changed fingerprint only delays the next escalation step by one check; an unchanged one lets it proceed. The
// screen never closes, stops or escalates anything by itself.

// leadNudgeGrace is how long a nudged lead has to act before a stall that is still there tells the owner.
const leadNudgeGrace = 15 * time.Minute

// leadScreenWait bounds the screen sample a stall check takes.
const leadScreenWait = 5 * time.Second

// leadStallPass runs the escalation for task t's current lead agents: stalled are the stalled signals of this pass the
// supervisor has not handled, by session.
func (s *Service) leadStallPass(ctx context.Context, t Todo, agents []proto.Session, stalled map[string]superviseSignal, now time.Time) {
	for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
		if c.Assistant || !s.leadsTask(t, c) {
			continue
		}
		g, isStalled := stalled[c.SessionID]
		if !isStalled {
			s.stepLeadStall(ctx, t, c, superviseSignal{}, false, now)
			continue
		}
		if !leadStallAllowed(s.supervisionMode(ctx), g) {
			continue // automatic supervision is off, or only outcomes: a routine stall check sends nothing
		}
		key := [2]string{c.MachineID, c.SessionID}
		b := &s.agentDelivery
		b.mu.Lock()
		b.initLocked()
		busy := b.probing[key]
		b.probing[key] = true
		b.mu.Unlock()
		if busy {
			continue
		}
		go func() {
			defer func() {
				b.mu.Lock()
				delete(b.probing, key)
				b.mu.Unlock()
			}()
			probe := s.probeLeadScreen(context.WithoutCancel(ctx), c)
			if probe == agentevent.ProbeMoved {
				return // the screen moved: weak evidence of progress, the next check decides
			}
			if !s.leadStallStillDue(context.WithoutCancel(ctx), t, c, g) {
				return // the task closed, the session stopped leading or moved while its screen was read
			}
			s.stepLeadStall(context.WithoutCancel(ctx), t, c, g, true, now)
		}()
	}
}

// leadStallAllowed: the supervision mode lets stall signal g be acted on (supervise_switch.go). A lead's stall is a
// routine check: off and outcomes leave it alone, as they do the stalled signal to its supervisor.
func leadStallAllowed(mode string, g superviseSignal) bool {
	return supervisionSignalsAllowed(mode, []superviseSignal{g})
}

// leadsTask: c is task t's active leader agent: its row on t has source leader and is neither released nor dismissed.
// isLeaderSession is not enough here: it also answers for a leader row released, dismissed or on another task.
func (s *Service) leadsTask(t Todo, c proto.Session) bool {
	machine := s.canonical(c.MachineID)
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == machine && a.SessionID == c.SessionID && a.Source == sourceLeader && a.active()
	})
}

// leadStallStillDue checks, after the screen was read (it takes seconds), that the stall g of lead c on task t is
// still the one to act on: the task is open, c still actively leads this task (not unlinked or reassigned meanwhile),
// the mode still allows it, and the session has not moved since (its stall key is unchanged).
func (s *Service) leadStallStillDue(ctx context.Context, t Todo, c proto.Session, g superviseSignal) bool {
	cur, ok := s.todoNow(t.ID)
	if !ok || cur.DoneAt != nil || !s.leadsTask(cur, c) || !leadStallAllowed(s.supervisionMode(ctx), g) {
		return false
	}
	if now, listed := s.nodeSession(c.MachineID, c.SessionID); listed &&
		stalledSignalKey(c.SessionID, stalledSessionMoved(now)) != g.Key {
		return false
	}
	return true
}

// probeLeadScreen samples c's screen and compares its fingerprint with the last one (agentevent.ScreenProbe). A
// sample that fails reads as unknown: the escalation goes on as it would without the probe.
func (s *Service) probeLeadScreen(ctx context.Context, c proto.Session) agentevent.Probe {
	sctx, cancel := context.WithTimeout(ctx, leadScreenWait)
	defer cancel()
	text, _, _, err := s.screenDialog(sctx, c.MachineID, c.SessionID)
	hash := ""
	if err == nil {
		hash = agentevent.ScreenHash(text)
	}
	key := [2]string{c.MachineID, c.SessionID}
	b := &s.agentDelivery
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	prev := b.screens[key]
	if hash != "" {
		b.screens[key] = hash
	}
	return agentevent.ScreenProbe(false, prev, hash)
}

// stepLeadStall advances c's escalation for one check and acts on it.
func (s *Service) stepLeadStall(ctx context.Context, t Todo, c proto.Session, g superviseSignal, stalled bool, now time.Time) {
	key := [2]string{c.MachineID, c.SessionID}
	b := &s.agentDelivery
	b.mu.Lock()
	b.initLocked()
	before, known := b.leads[key]
	if !stalled && !known {
		b.mu.Unlock()
		return
	}
	progressed := before.Stage() > 0 && s.progressAfter(c.MachineID, c.SessionID, before.Nudged())
	next, act := before.Step(stalled, progressed, now, leadNudgeGrace)
	if next.Stage() == 0 {
		delete(b.leads, key)
		delete(b.screens, key)
	} else {
		b.leads[key] = next
	}
	b.mu.Unlock()
	if act != agentevent.ActNone && !leadStallAllowed(s.supervisionMode(ctx), g) {
		b.mu.Lock()
		b.leads[key] = before // the mode changed meanwhile: nothing is said, nothing is counted
		b.mu.Unlock()
		return
	}
	switch act {
	case agentevent.ActNudge:
		text := prompts.RenderAgentStallNudge(prompts.AgentStallNudge{Lang: string(s.lang(ctx)), Minutes: max(g.Minutes, 1)})
		_, err := s.deliverAgentEvent(ctx, agentEvent{Machine: c.MachineID, Session: c.SessionID, Source: agentevent.SourceWatchdog,
			Key: "stall-nudge:" + g.Key, Body: text, Now: true})
		if err != nil {
			s.logf("lead stall: nudge to %s on %s: %v; trying again at the next check", short(c.SessionID), c.MachineID, err)
			b.mu.Lock()
			b.leads[key] = before
			b.mu.Unlock()
			return
		}
		s.logf("lead stall: nudged task leader %s (%s)", short(c.SessionID), t.ID)
	case agentevent.ActNotify:
		s.notifyLeadStalled(ctx, t, c, g)
	}
}

// notifyLeadStalled tells the owner a lead stayed stuck after its nudge, in the conversation that handed out its task.
func (s *Service) notifyLeadStalled(ctx context.Context, t Todo, c proto.Session, g superviseSignal) {
	here := s.settings(ctx).MachineID
	if here == "" {
		here = c.MachineID
	}
	if t.Origin != "" && s.muted(here, t.Origin) {
		return
	}
	l := s.lang(ctx)
	sub := s.machineName(c.MachineID)
	if sub == "" {
		sub = "Persona"
	}
	s.push(withCard(ctx, cardLeadStalled), Notification{
		CardID:    "lead-stalled:" + c.MachineID + "/" + c.SessionID, // told again for a later stall: replaces the first
		Subtitle:  sub,
		DeviceID:  here,
		SessionID: t.Origin,
		Title:     i18n.T(l, "assistant-agent_events.lead_stalled_title"),
		Body: i18n.T(l, "assistant-agent_events.lead_stalled_body", i18n.Args{"agent": agentLabel(c),
			"minutes": max(g.Minutes, 1)}),
	})
	s.logf("lead stall: told the owner task leader %s (%s) is still stuck", short(c.SessionID), t.ID)
}
