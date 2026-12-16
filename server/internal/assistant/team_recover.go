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

// teamRecoverLoop recovers once the relay queue and the store can be read, retrying while they cannot.
func (s *Service) teamRecoverLoop(ctx context.Context) {
	for wait := 2 * time.Second; ; wait = min(wait*2, time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if s.teamRecover(ctx) {
			return
		}
	}
}

// teamRecover is one recovery pass; false when it has to be tried again.
func (s *Service) teamRecover(ctx context.Context) bool {
	st := s.teamDB()
	if st == nil {
		return true
	}
	if !s.relayReadable() {
		return false
	}
	lang := s.lang(ctx)
	cut, err := st.InterruptedTeamTurns(ctx)
	if err != nil {
		s.logf("team: recover turns: %v", err)
		return false
	}
	for id := range cut {
		if front, err := st.TeamConversation(ctx, id); err == nil && front != nil {
			s.teamLive(front, "")
			s.teamNotice(ctx, front, "interrupted", i18n.T(lang, "assistant-team.interrupted"))
		}
	}
	open, err := st.OpenTeamDirectives(ctx)
	if err != nil {
		s.logf("team: recover directives: %v", err)
		return false
	}
	for _, rec := range open {
		s.teamRecoverDirective(ctx, rec)
	}
	cfg := s.settings(ctx)
	if cfg.MainFront != "" {
		// A question card the front raised is gone with the process that held it.
		recent, err := st.TeamDirectivesOf(ctx, cfg.MainFront, 50)
		if err == nil {
			for _, rec := range recent {
				if rec.Op == "ask_user" && rec.State == "dispatched" {
					s.teamAskLost(ctx, rec)
				}
			}
		}
	}
	return true
}

// relayReadable: the relay queue has been read from the store.
func (s *Service) relayReadable() bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.relayLocked(context.Background())
}

func (s *Service) teamRecoverDirective(ctx context.Context, rec db.TeamDirective) {
	st := s.teamDB()
	front, err := st.TeamConversation(ctx, rec.Conversation)
	if err != nil || front == nil {
		return
	}
	d, ok := teamDirectiveOf(rec.Payload)
	if !ok {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{rec.State}, To: "failed", Error: "unreadable payload"})
		return
	}
	switch {
	case rec.State == "proposed":
		// Recorded, nothing done yet: carry it out now.
		if d.Op == "ask_user" {
			s.teamAsk(ctx, front, rec, d)
		} else {
			s.teamDelegate(ctx, front, rec, d)
		}
	case rec.State == "awaiting_approval" || d.Op == "ask_user":
		s.teamAskLost(ctx, rec)
	case rec.State == "dispatching":
		s.teamRedispatch(ctx, front, rec, d)
	}
}

// teamRedispatch settles a delegation a restart left dispatching: delivered or queued already, it is dispatched;
// otherwise it goes into the queue again under its once id.
func (s *Service) teamRedispatch(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective) {
	st := s.teamDB()
	target := teamTarget{machine: rec.ResolvedMachine, session: rec.ResolvedSession, label: i18n.T(s.lang(ctx), "assistant-team.route_main")}
	if target.session == "" {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "failed", Error: "no target recorded"})
		return
	}
	if s.teamRelayQueued(target.session, rec.OnceID) {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true})
		return
	}
	msg := relayMsg{OnceID: rec.OnceID, From: front.ID, Tool: teamDelegateTool, Text: prompts.RenderTeamDelegate(prompts.TeamDelegate{
		Language: string(s.lang(ctx)), Brief: d.Brief, Intent: d.Intent, TodoID: d.TodoID}), TriedAt: rec.UpdatedAt}
	arrived, err := s.relayArrived(target.machine, target.session, msg)
	if err != nil {
		s.logf("team %s: directive %s: the target cannot be read (%v); it stays dispatching", front.ID, rec.OnceID, err)
		return
	}
	if arrived {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true})
		return
	}
	s.teamDispatch(ctx, front, rec.OnceID, target, d)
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
