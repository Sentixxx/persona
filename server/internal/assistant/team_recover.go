package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// After a restart (docs/assistant/team-mode.md "Directives and restarts"): a front turn that was running is over, and the owner is
// told so (it is never run again by itself: its directives may have gone out); every directive still open is looked
// at again. A delegation that was dispatching is dispatched when the relay queue holds it or its target's transcript
// shows it, and is put into the queue again otherwise, under the same once id. Questions and approvals were cards
// held in memory, so they are gone: the front's history says so.

// teamRecoverLoop recovers once the relay queue and the store can be read, and tries again (backing off) while a
// delegation's target cannot be read to say whether it got the work.
func (s *Service) teamRecoverLoop(ctx context.Context) {
	first := true
	for wait := 2 * time.Second; ; wait = min(wait*2, 5*time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		done, started := s.teamRecover(ctx, first)
		first = first && !started
		if done {
			return
		}
	}
}

// teamRecover is one recovery pass. The first pass that gets going (started) also ends the turns a restart cut off
// and closes the cards it took away; later passes only look at the directives still open. done is false when a pass
// has to come again.
func (s *Service) teamRecover(ctx context.Context, first bool) (done, started bool) {
	st := s.teamDB()
	if st == nil {
		return true, false
	}
	if !s.relayReadable() {
		return false, false
	}
	lang := s.lang(ctx)
	if first {
		cut, err := st.InterruptedTeamTurns(ctx, s.teamRunning())
		if err != nil {
			s.logf("team: recover turns: %v", err)
			return false, false
		}
		for id := range cut {
			if front, err := st.TeamConversation(ctx, id); err == nil && front != nil {
				s.teamLive(front, "")
				s.teamNotice(ctx, front, "interrupted", i18n.T(lang, "assistant-team.interrupted"))
			}
		}
		// Cards held in the old process's memory: the ones out before this pass carries anything out again.
		if cfg := s.settings(ctx); cfg.MainFront != "" {
			if recent, err := st.TeamDirectivesOf(ctx, cfg.MainFront, 200); err == nil {
				for _, rec := range recent {
					if rec.Op == "ask_user" && rec.State == "dispatched" || rec.State == "awaiting_approval" {
						s.teamAskLost(ctx, rec)
					}
				}
			}
		}
	}
	open, err := st.OpenTeamDirectives(ctx)
	if err != nil {
		s.logf("team: recover directives: %v", err)
		return false, first
	}
	done = true
	for _, rec := range open {
		if !s.teamRecoverDirective(ctx, rec) {
			done = false
		}
	}
	return done, true
}

// teamRunning are the fronts whose turn this process holds in the database.
func (s *Service) teamRunning() []string {
	b := &s.team
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.holding))
	for id := range b.holding {
		out = append(out, id)
	}
	return out
}

// relayReadable: the relay queue has been read from the store.
func (s *Service) relayReadable() bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.relayLocked(context.Background())
}

// teamRecoverDirective looks at one open directive again; false when it has to be looked at again later.
func (s *Service) teamRecoverDirective(ctx context.Context, rec db.TeamDirective) bool {
	st := s.teamDB()
	front, err := st.TeamConversation(ctx, rec.Conversation)
	if err != nil || front == nil {
		return err == nil
	}
	d, ok := teamDirectiveOf(rec.Payload)
	if !ok {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{rec.State}, To: "failed", Error: "unreadable payload"})
		return true
	}
	switch {
	case rec.State == "proposed":
		// Recorded, nothing done yet: carry it out now.
		if d.Op == "ask_user" {
			s.teamAsk(ctx, front, rec, d)
		} else {
			s.teamDelegate(ctx, front, rec, d)
		}
	case rec.State == "awaiting_approval":
		// an approval this process asked for is waiting for its owner; the first pass closed the old ones
	case d.Op == "ask_user":
		s.teamAskLost(ctx, rec)
	case rec.State == "dispatching":
		return s.teamRedispatch(ctx, front, rec, d)
	}
	return true
}

// teamRedispatch settles a delegation a restart left dispatching: delivered or queued already, it is dispatched;
// otherwise it goes into the queue again under its once id. One that recorded no target (a new execution conversation
// whose start a restart cut off) fails rather than start a second one. false: its target could not be read.
func (s *Service) teamRedispatch(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective) bool {
	st := s.teamDB()
	target := teamTarget{machine: rec.ResolvedMachine, session: rec.ResolvedSession, label: i18n.T(s.lang(ctx), "assistant-team.route_main")}
	if target.session == "" {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "failed", Error: "no target recorded"})
		return true
	}
	if s.teamRelayQueued(target.session, rec.OnceID) {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true})
		return true
	}
	msg := relayMsg{OnceID: rec.OnceID, From: front.ID, Tool: teamDelegateTool, Text: prompts.RenderTeamDelegate(prompts.TeamDelegate{
		Language: string(s.lang(ctx)), Brief: d.Brief, Intent: d.Intent, TodoID: d.TodoID}), TriedAt: rec.UpdatedAt}
	arrived, err := s.relayArrived(target.machine, target.session, msg)
	if err != nil {
		s.logf("team %s: directive %s: the target cannot be read (%v); it is looked at again later", front.ID, rec.OnceID, err)
		return false
	}
	if arrived {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true})
		return true
	}
	s.teamDispatch(ctx, front, rec.OnceID, target, d)
	return true
}

// teamAskLost closes a front question or approval a restart took away and tells the owner in the front.
func (s *Service) teamAskLost(ctx context.Context, rec db.TeamDirective) {
	st := s.teamDB()
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{rec.State}, To: "failed", Error: "withdrawn by a restart"}); err != nil {
		return
	}
	front, err := st.TeamConversation(ctx, rec.Conversation)
	if err != nil || front == nil {
		return
	}
	question := ""
	if d, ok := teamDirectiveOf(rec.Payload); ok {
		question = clipRunes(firstLine(d.Question+d.Brief), 120)
	}
	s.teamNotice(ctx, front, "ask_lost", i18n.T(s.lang(ctx), "assistant-team.ask_lost", i18n.Args{"question": question}))
}
