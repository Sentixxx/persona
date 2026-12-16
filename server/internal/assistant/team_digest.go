package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Execution reports (docs/assistant/team-mode.md "Reports"). While team mode is on, every settled turn of an
// execution conversation the front routes to (Main, a project's leader it delegated to, a conversation it opened) is
// digested into the front: the turn's last reply cut short, its status and its links, as one report item. Turns the
// front did not ask for come back too (a supervision wake-up of Main): the front decides whether the owner hears of
// them. Reports arriving within teamWakeDelay of each other wake the front once.

// teamWakeDelay is how long a report waits for others before it wakes the front.
var teamWakeDelay = 4 * time.Second

// teamTurnSettled is the settle hook of every non-meeting turn (service.go turnEnded).
func (s *Service) teamTurnSettled(ctx context.Context, machine, sid string) {
	cfg := s.settings(ctx)
	if !cfg.teamMode() {
		return
	}
	st := s.teamDB()
	if st == nil {
		return
	}
	front, err := st.TeamConversation(ctx, cfg.MainFront)
	if err != nil || front == nil || front.ArchivedAt != nil {
		return
	}
	routes, err := st.TeamRoutes(ctx, front.ID)
	if err != nil {
		return
	}
	route, label, ok := s.teamRouteOf(ctx, cfg, routes, machine, sid)
	if !ok {
		return
	}
	items, ok := s.lastTurnItems(ctx, machine, sid)
	if !ok {
		return
	}
	_, answer := turnExchange(items)
	answer = s.taskAnswer(ctx, machine, sid, items, answer)
	last := 0
	for _, it := range items {
		if it.Role == "assistant" && it.Kind == proto.KindText {
			last = max(last, it.Seq)
		}
	}
	if last == 0 || strings.TrimSpace(answer) == "" {
		return
	}
	// One report per reply: checked, kept and marked under the route's lock, and marked only once it is kept, so a
	// settle that fires twice reports once and a report that could not be kept is tried again by the next settle.
	lock := s.team.writeLock("route:" + route.ID)
	lock.Lock()
	defer lock.Unlock()
	if fresh, err := st.TeamRoutes(ctx, front.ID); err == nil {
		for _, r := range fresh {
			if r.ID == route.ID && r.LastDigestMachine == s.canonical(machine) && r.LastDigestSession == sid && r.LastDigestSeq >= last {
				return
			}
		}
	}
	status := s.teamExecStatus(ctx, machine, sid)
	if !s.teamReport(ctx, front, route.RouteKey, label, status, answer, teamLinks(answer), cfg) {
		return
	}
	if _, err := st.MarkTeamRouteDigested(ctx, route.ID, s.canonical(machine), sid, last); err != nil {
		s.logf("team %s: mark the report: %v", front.ID, err)
	}
	// The delegations this turn worked on are done with for the front's state: their outcome is the report.
	s.teamSettleRead(ctx, front, sid, items)
	s.teamWakeSoon(front.ID)
}

// teamSettleRead settles the dispatched delegations to session sid whose message is among items (the turn that just
// reported): only those, never one still waiting in the conversation's queue.
func (s *Service) teamSettleRead(ctx context.Context, front *db.TeamConversation, sid string, items []proto.Item) {
	st := s.teamDB()
	list, err := st.TeamDirectivesOf(ctx, front.ID, 100)
	if err != nil {
		return
	}
	lang := string(s.lang(ctx))
	for _, rec := range list {
		if rec.Op != "delegate" || rec.State != "dispatched" || rec.ResolvedSession != sid {
			continue
		}
		d, ok := teamDirectiveOf(rec.Payload)
		if !ok {
			continue
		}
		want := relayWords(prompts.RenderTeamDelegate(prompts.TeamDelegate{Language: lang, Brief: d.Brief, Intent: d.Intent, TodoID: d.TodoID}))
		for _, it := range items {
			if it.Role == "user" && it.Kind == proto.KindText && want != "" && relayWords(it.Text) == want {
				if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatched"}, To: "settled"}); err != nil {
					s.logf("team %s: settle %s: %v", front.ID, rec.OnceID, err)
				}
				break
			}
		}
	}
}

// teamRouteOf is the front route machine/sid executes now: Main through the main route, a project's current leader
// through its project route, a pinned conversation through its own.
func (s *Service) teamRouteOf(ctx context.Context, cfg Settings, routes []db.TeamRoute, machine, sid string) (db.TeamRoute, string, bool) {
	lang := s.lang(ctx)
	for _, r := range routes {
		switch r.Kind {
		case "symbolic_main":
			if cfg.Main != "" && sid == cfg.Main && s.sameMachine(machine, cfg.mainRouteMachine()) {
				return r, i18n.T(lang, "assistant-team.route_main"), true
			}
		case "symbolic_project":
			if m, leader, ok := s.teamProjectLeader(ctx, r.ProjectID); ok && leader == sid && s.sameMachine(machine, m) {
				return r, i18n.T(lang, "assistant-team.route_project", i18n.Args{"name": s.teamProjectName(ctx, r.ProjectID)}), true
			}
		case "pinned":
			if r.ExecSession == sid && s.sameMachine(machine, r.ExecMachine) {
				return r, r.RouteKey, true
			}
		}
	}
	return db.TeamRoute{}, "", false
}

// teamExecStatus is how an execution conversation's turn ended for the owner: it waits on one of the owner's cards,
// or it is done.
func (s *Service) teamExecStatus(ctx context.Context, machine, sid string) string {
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	for _, q := range s.questions.m {
		if q.ix.SessionID == sid && s.sameMachine(q.ix.MachineID, machine) {
			return "needs_you"
		}
	}
	return "done"
}

// teamReport keeps one execution report in the front; false when it could not be kept.
func (s *Service) teamReport(ctx context.Context, front *db.TeamConversation, routeKey, label, status, answer string, links []string, cfg Settings) bool {
	lang := s.lang(ctx)
	dg := s.teamRegistry().digest(cfg.teamPolicies().Digest, routeKey, answer, status, links)
	text := prompts.RenderTeamFrontReport(prompts.TeamFrontReport{Language: string(lang), Route: routeKey, Status: dg.status, Text: dg.text,
		Links: dg.links, Cut: dg.cut})
	line := i18n.T(lang, "assistant-team.digest", i18n.Args{"route": label, "status": i18n.T(lang, "assistant-team.status_"+dg.status)})
	detail := dg.text
	if len(dg.links) > 0 {
		detail += "\n" + strings.Join(dg.links, "\n")
	}
	if _, err := s.teamAppend(context.WithoutCancel(ctx), front, proto.Item{Role: "user", Kind: proto.KindText, Text: text,
		Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "team_digest", Title: routeKey, Line: line, Detail: detail}}); err != nil {
		s.logf("team %s: keep a report: %v", front.ID, err)
		return false
	}
	return true
}

// teamWakeSoon starts a front turn teamWakeDelay after the first report of a batch.
func (s *Service) teamWakeSoon(id string) {
	b := &s.team
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wake == nil {
		b.wake = map[string]*time.Timer{}
	}
	if b.wake[id] != nil {
		return
	}
	b.work.Add(1)
	b.wake[id] = time.AfterFunc(teamWakeDelay, func() {
		defer b.work.Done()
		b.mu.Lock()
		delete(b.wake, id)
		b.mu.Unlock()
		s.teamStartTurn(id, teamTriggerDigest)
	})
}

// teamLinks are the URLs a reply names, in order, once each.
func teamLinks(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.Fields(text) {
		i := strings.Index(f, "https://")
		if i < 0 {
			i = strings.Index(f, "http://")
		}
		if i < 0 {
			continue
		}
		u := strings.TrimRight(f[i:], ".,;:!?)]}>\"'`")
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}
