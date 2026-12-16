package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Carrying out the front's directives (docs/assistant/team-mode.md "Directives and restarts"). Each one is recorded in
// team_directives before anything happens (its once id is the conversation, the turn and its id), then moves
// proposed → dispatching → dispatched. A delegation goes into its execution conversation through the relay queue,
// durably and under the once id, so a restart neither loses it nor delivers it twice (team_recover.go).

// teamDirect carries out the directives of front turn seq, in order.
func (s *Service) teamDirect(ctx context.Context, front *db.TeamConversation, seq int, list []teamDirective) {
	for _, d := range list {
		s.teamDirectOne(ctx, front, seq, d)
	}
}

func (s *Service) teamDirectOne(ctx context.Context, front *db.TeamConversation, seq int, d teamDirective) {
	st := s.teamDB()
	lang := s.lang(ctx)
	rec, fresh, err := st.ProposeTeamDirective(ctx, db.TeamDirective{Conversation: front.ID, TurnSeq: seq, DirectiveID: d.ID, Op: d.Op,
		Payload: d.raw, OnceID: teamOnceID(front.ID, seq, d.ID)})
	if err != nil {
		s.logf("team %s: record directive %s: %v", front.ID, d.ID, err)
		s.teamNotice(ctx, front, "rejected", i18n.T(lang, "assistant-team.rejected", i18n.Args{"reason": err.Error()}))
		return
	}
	if !fresh && rec.State != "proposed" {
		return // carried out already (a retried turn end)
	}
	switch d.Op {
	case "ask_user":
		s.teamAsk(ctx, front, rec, d)
	case "delegate":
		s.teamDelegate(ctx, front, rec, d)
	}
}

// teamTarget is where a delegation goes now.
type teamTarget struct {
	route            db.TeamRoute
	machine, session string
	label            string // the route as the owner reads it
}

// teamDelegate decides where delegation d goes (the reuse policy over the front's routes) and relays it there.
func (s *Service) teamDelegate(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective) {
	st := s.teamDB()
	cfg := s.settings(ctx)
	lang := s.lang(ctx)
	policies := cfg.teamPolicies()
	reg := s.teamRegistry()
	reject := func(reason string) {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"proposed", "awaiting_approval"}, To: "rejected", Error: reason})
		s.teamNotice(ctx, front, "rejected", i18n.T(lang, "assistant-team.rejected", i18n.Args{"reason": reason}))
	}
	routes, err := st.TeamRoutes(ctx, front.ID)
	if err != nil {
		reject(err.Error())
		return
	}
	hasLeader, projectID := false, ""
	if id, ok := strings.CutPrefix(d.Route, teamProjectRoutePrefix); ok {
		projectID = id
		_, _, hasLeader = s.teamProjectLeader(ctx, id)
	}
	allowNew := reg.allowsNew(policies.HarnessPolicy)
	decision := reg.decide(policies.ReusePolicy, d, routes, hasLeader, allowNew)
	var route db.TeamRoute
	switch decision.kind {
	case "reuse", "queue":
		for _, r := range routes {
			if r.ID == decision.routeID {
				route = r
			}
		}
		if route.ID == "" {
			reject(decision.reason)
			return
		}
	case "new":
		switch {
		case projectID != "":
			// A project's leader exists already: the route only names it (it follows the project's current leader).
			route, err = st.EnsureTeamRoute(ctx, db.TeamRoute{ID: "route-" + randomHex(8), Conversation: front.ID, RouteKey: d.Route,
				Kind: "symbolic_project", ExecSession: "@" + d.Route, ProjectID: projectID})
		default:
			// A new execution conversation gets the work as its first message: it is dispatched there, never relayed.
			if err := s.teamNewLayer(ctx, front, rec, d, policies, routes); err != nil {
				reject(err.Error())
			}
			return
		}
		if err != nil {
			reject(err.Error())
			return
		}
	default:
		reject(s.teamReason(lang, decision.reason, d))
		return
	}
	target, why := s.teamResolve(ctx, cfg, route)
	if why != "" {
		reject(i18n.T(lang, why, i18n.Args{"project": route.ProjectID}))
		return
	}
	decisionJSON, _ := json.Marshal(map[string]any{"policy": cmp.Or(policies.ReusePolicy, teamDefaultReuse), "kind": decision.kind,
		"route_id": route.ID, "reason": decision.reason, "fallback": decision.fallback})
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"proposed", "awaiting_approval"}, To: "dispatching",
		Decision: decisionJSON, RouteID: route.ID, ResolvedMachine: target.machine, ResolvedSession: target.session}); err != nil {
		s.logf("team %s: directive %s: %v", front.ID, rec.DirectiveID, err)
		return
	}
	s.teamDispatch(ctx, front, rec.OnceID, target, d)
}

// teamDispatch puts a dispatching delegation into its target's relay queue and marks it dispatched; a refused queue
// marks it failed.
func (s *Service) teamDispatch(ctx context.Context, front *db.TeamConversation, onceID string, target teamTarget, d teamDirective) {
	st := s.teamDB()
	lang := s.lang(ctx)
	if !s.teamRelayQueued(target.session, onceID) {
		msg := relayMsg{OnceID: onceID, From: front.ID, FromMachine: front.MachineID, FromTitle: i18n.T(lang, "assistant-team.front_title"),
			Tool: teamDelegateTool, Text: prompts.RenderTeamDelegate(prompts.TeamDelegate{Language: string(lang), Brief: d.Brief,
				Intent: d.Intent, TodoID: d.TodoID}), At: time.Now().UTC()}
		if _, err := s.admitRelay(target.session, msg, true); err != nil {
			_ = st.MoveTeamDirective(ctx, onceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "failed", Error: err.Error()})
			s.teamNotice(ctx, front, "rejected", i18n.T(lang, "assistant-team.rejected", i18n.Args{"reason": err.Error()}))
			return
		}
		s.teamKick(ctx, target.machine, target.session)
	}
	if err := st.MoveTeamDirective(ctx, onceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true}); err != nil {
		s.logf("team %s: directive %s dispatched: %v", front.ID, onceID, err)
	}
	s.teamNotice(ctx, front, "delegated", i18n.T(lang, "assistant-team.delegated", i18n.Args{"route": target.label, "brief": clipRunes(d.Brief, 120)}))
}

// teamKick delivers what waits for conversation to now when it is idle, as other relays into a conversation do
// (ask_todo.go); a busy one takes it when its turn ends.
func (s *Service) teamKick(ctx context.Context, machine, to string) {
	s.publish(context.WithoutCancel(ctx)) // shown waiting above its composer
	c, ok := s.session(ctx, machine, to)
	if !ok {
		return
	}
	if c.Status != proto.StatusWorking && !c.Starting {
		s.drainRelays(machine, []proto.Session{c})
		return
	}
	s.drainIfIdle(context.WithoutCancel(ctx), machine, to)
}

// teamRelayQueued: the relay queue holds the message with once id for conversation to.
func (s *Service) teamRelayQueued(to, onceID string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	for _, m := range b.st.Queue[to] {
		if relayMsgID(to, m) == onceID {
			return true
		}
	}
	return false
}

// teamResolve is route's execution conversation now; why is the i18n key of the reason when there is none.
func (s *Service) teamResolve(ctx context.Context, cfg Settings, route db.TeamRoute) (teamTarget, string) {
	lang := s.lang(ctx)
	switch route.Kind {
	case "symbolic_main":
		if cfg.Main == "" {
			return teamTarget{}, "assistant-team.main_missing"
		}
		return teamTarget{route: route, machine: s.canonical(cfg.mainRouteMachine()), session: cfg.Main,
			label: i18n.T(lang, "assistant-team.route_main")}, ""
	case "symbolic_project":
		machine, session, ok := s.teamProjectLeader(ctx, route.ProjectID)
		if !ok {
			return teamTarget{}, "assistant-team.project_missing"
		}
		return teamTarget{route: route, machine: machine, session: session,
			label: i18n.T(lang, "assistant-team.route_project", i18n.Args{"name": s.teamProjectName(ctx, route.ProjectID)})}, ""
	}
	if route.ExecSession == "" {
		return teamTarget{}, "assistant-team.new_routes_off"
	}
	return teamTarget{route: route, machine: route.ExecMachine, session: route.ExecSession, label: route.RouteKey}, ""
}

// teamProjectLeader is project id's current leader conversation.
func (s *Service) teamProjectLeader(ctx context.Context, id string) (string, string, bool) {
	list, err := s.teamProjectList(ctx)
	if err != nil {
		return "", "", false
	}
	for _, p := range list {
		if string(p.ID) == id {
			if ref, ok := teamLeaderOf(p); ok {
				return s.canonical(ref.MachineID), ref.SessionID, true
			}
		}
	}
	return "", "", false
}

func (s *Service) teamProjectName(ctx context.Context, id string) string {
	list, _ := s.teamProjectList(ctx)
	for _, p := range list {
		if string(p.ID) == id {
			return cmp.Or(p.Name, id)
		}
	}
	return id
}

// teamLeaderOf is project p's leader conversation, when it has a live one.
func teamLeaderOf(p assistantwire.ProjectRecord) (SessionRef, bool) {
	if projects.RetiredProject(p) || p.Manager == nil || p.Manager.SessionID == "" || p.Manager.MachineID == "" {
		return SessionRef{}, false
	}
	return SessionRef{MachineID: string(p.Manager.MachineID), SessionID: string(p.Manager.SessionID)}, true
}

// teamReason is a policy's refusal as the owner reads it.
func (s *Service) teamReason(lang i18n.Lang, reason string, d teamDirective) string {
	switch reason {
	case teamReasonMainMissing:
		return i18n.T(lang, "assistant-team.main_missing")
	case teamReasonLeaderMissing:
		return i18n.T(lang, "assistant-team.project_missing", i18n.Args{"project": strings.TrimPrefix(d.Route, teamProjectRoutePrefix)})
	case teamReasonNewDisabled:
		return i18n.T(lang, "assistant-team.new_routes_off")
	}
	return reason
}

// teamNewLayer opens a new execution conversation for d as the harness policy says, with the work as its first
// message. Only a read-only one the policy approves starts by itself (read only is the plan permission mode); every
// other one asks the owner first and carries on from the approval (teamAskApproval). The directive is dispatching
// before the start and records no target until it is known, so a restart in between never starts a second one
// (team_recover.go fails a dispatching directive without a target).
func (s *Service) teamNewLayer(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective,
	policies teamSettings, routes []db.TeamRoute) error {
	st := s.teamDB()
	lang := s.lang(ctx)
	hasProject := false
	if d.Project != "" {
		_, _, hasProject = s.teamProjectLeader(ctx, d.Project)
	}
	h, ok := s.teamRegistry().harness(policies.HarnessPolicy, d, hasProject)
	if !ok {
		return errors.New(i18n.T(lang, "assistant-team.new_routes_off"))
	}
	if (h.approval != "auto" || !h.readonly) && rec.State == "proposed" {
		if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"proposed"}, To: "awaiting_approval"}); err != nil {
			return err
		}
		s.teamAskApproval(ctx, front, rec, d)
		return nil
	}
	approval := "auto"
	if rec.State == "awaiting_approval" {
		approval = "owner"
	}
	decision, _ := json.Marshal(map[string]any{"policy": cmp.Or(policies.HarnessPolicy, teamHarnessOff), "kind": "new",
		"purpose": h.purpose, "workspace": h.workspace, "readonly": h.readonly, "approval": approval})
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"proposed", "awaiting_approval"}, To: "dispatching",
		Decision: decision}); err != nil {
		return err
	}
	fail := func(err error) error {
		_ = st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "failed", Error: err.Error()})
		return err
	}
	// A route of the same name keeps its conversation (its reports still come back): the new one gets a name of its
	// own beside it.
	key := d.Route
	for _, r := range routes {
		if r.RouteKey == key {
			key = d.Route + "#" + randomHex(3)
		}
	}
	cfg := s.settings(ctx)
	permission := ""
	if h.readonly {
		permission = "plan"
	}
	c, err := s.start(ctx, StartParams{Text: prompts.RenderTeamDelegate(prompts.TeamDelegate{Language: string(lang), Brief: d.Brief,
		Intent: d.Intent, TodoID: d.TodoID, Workspace: h.workspace, Readonly: h.readonly}),
		MachineID: cfg.MachineID, PermissionMode: permission, Origin: OriginSpawned, OriginRef: front.ID, Untitled: true})
	if err != nil {
		return fail(err)
	}
	harness, _ := json.Marshal(map[string]any{"purpose": h.purpose, "workspace": h.workspace, "readonly": h.readonly, "approval": approval})
	var route db.TeamRoute
	for try := 0; ; try++ {
		route, err = st.EnsureTeamRoute(ctx, db.TeamRoute{ID: "route-" + randomHex(8), Conversation: front.ID, RouteKey: key, Kind: "pinned",
			ExecMachine: s.canonical(c.MachineID), ExecSession: c.SessionID, TodoID: d.TodoID, Harness: harness, State: "busy"})
		if err != nil {
			return fail(err)
		}
		if route.ExecSession == c.SessionID || try == 3 {
			break
		}
		key = d.Route + "#" + randomHex(3) // another start took the name meanwhile: never record its conversation as this one
	}
	if route.ExecSession != c.SessionID {
		return fail(errors.New("no route name left for the new conversation"))
	}
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true,
		RouteID: route.ID, ResolvedMachine: route.ExecMachine, ResolvedSession: route.ExecSession}); err != nil {
		s.logf("team %s: directive %s dispatched: %v", front.ID, rec.OnceID, err)
	}
	s.teamNotice(ctx, front, "delegated", i18n.T(lang, "assistant-team.delegated", i18n.Args{"route": d.Route, "brief": clipRunes(d.Brief, 120)}))
	return nil
}

// ---- questions ----

// teamAskPrefix starts the id of every card the front raises.
const teamAskPrefix = "ix_team_"

// teamOwnerDecision makes every front card the owner's own: the front asks the owner, so no supervisor or reviewing
// model may answer it for them (internalCard).
var teamOwnerDecision = askUserDecisionClass(whyOnlyOwnerKnow, "")

// teamAsk shows the owner the front's question as a card; the answer comes back as a message to the front.
func (s *Service) teamAsk(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective) {
	st := s.teamDB()
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"proposed"}, To: "dispatching"}); err != nil {
		return
	}
	args, _ := json.Marshal(map[string]any{"questions": []map[string]any{{"question": d.Question, "options": d.Options}}})
	q := proto.Question{Question: d.Question}
	for _, o := range d.Options {
		q.Options = append(q.Options, proto.QuestionOption{Label: o})
	}
	ix := proto.Interaction{ID: teamAskPrefix + randomHex(6), MachineID: front.MachineID, SessionID: front.ID, SessionTitle: "Persona",
		Kind: proto.IxQuestion, CanCancel: true, ToolName: "ask_user", ToolInput: args, Questions: []proto.Question{q},
		DecisionClass: teamOwnerDecision, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(askUserWait).UTC()}
	if err := st.MoveTeamDirective(ctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true,
		ResolvedMachine: front.MachineID, ResolvedSession: ix.ID}); err != nil {
		return
	}
	s.team.work.Go(func() {
		actx, cancel := context.WithTimeout(context.Background(), askUserWait+time.Minute)
		defer cancel()
		r, err := s.ask(actx, ix)
		s.teamAnswered(context.Background(), front, rec.OnceID, d.Question, r, err)
	})
}

// teamAnswered takes the owner's answer to a front question into the front and wakes it.
func (s *Service) teamAnswered(ctx context.Context, front *db.TeamConversation, onceID, question string, r proto.Resolution, err error) {
	st := s.teamDB()
	lang := s.lang(ctx)
	answer := ""
	for _, a := range r.Answers {
		answer = cmp.Or(answer, a)
	}
	if err != nil || r.Cancel || r.Dismiss || answer == "" {
		_ = st.MoveTeamDirective(ctx, onceID, db.TeamDirectiveUpdate{From: []string{"dispatched"}, To: "failed", Error: teamErrText(err)})
		return
	}
	// Kept first, settled after: an answer that could not be kept leaves its question open (a restart tells the owner).
	line := i18n.T(lang, "assistant-team.answered", i18n.Args{"answer": clipRunes(firstLine(answer), 120)})
	item := proto.Item{ID: "team-item-" + randomHex(8), Role: "user", Kind: proto.KindText, TS: time.Now().UTC(),
		Text:     prompts.RenderTeamFrontAnswer(prompts.TeamFrontAnswer{Language: string(lang), Question: question, Answer: answer}),
		Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "team_answer", Title: clipRunes(question, 200), Line: line}}
	if !teamItemFits(item) {
		// Never a cut copy: the owner is asked to send it as a message instead.
		_ = st.MoveTeamDirective(ctx, onceID, db.TeamDirectiveUpdate{From: []string{"dispatched"}, To: "failed", Error: "answer too long"})
		s.teamNotice(ctx, front, "answer_too_long", i18n.T(lang, "assistant-team.answer_too_long"))
		return
	}
	if _, err := s.teamAppend(ctx, front, item); err != nil {
		s.logf("team %s: keep the answer: %v", front.ID, err)
		return
	}
	_ = st.MoveTeamDirective(ctx, onceID, db.TeamDirectiveUpdate{From: []string{"dispatched"}, To: "settled"})
	s.teamStartTurn(front.ID, teamTriggerAnswer)
}

// teamAskApproval asks the owner before a new execution conversation that needs approval starts.
func (s *Service) teamAskApproval(ctx context.Context, front *db.TeamConversation, rec db.TeamDirective, d teamDirective) {
	lang := s.lang(ctx)
	yes, no := i18n.T(lang, "assistant-team.approve"), i18n.T(lang, "assistant-team.decline")
	question := i18n.T(lang, "assistant-team.approve_question", i18n.Args{"brief": clipRunes(d.Brief, 200)})
	ix := proto.Interaction{ID: teamAskPrefix + randomHex(6), MachineID: front.MachineID, SessionID: front.ID, SessionTitle: "Persona",
		Kind: proto.IxQuestion, CanCancel: true, ToolName: "ask_user", DecisionClass: teamOwnerDecision,
		Questions: []proto.Question{{Question: question, Options: []proto.QuestionOption{{Label: yes}, {Label: no}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(askUserWait).UTC()}
	s.team.work.Go(func() {
		actx, cancel := context.WithTimeout(context.Background(), askUserWait+time.Minute)
		defer cancel()
		r, err := s.ask(actx, ix)
		bctx := context.Background()
		if err != nil || r.Answers[question] != yes {
			_ = s.teamDB().MoveTeamDirective(bctx, rec.OnceID, db.TeamDirectiveUpdate{From: []string{"awaiting_approval"}, To: "rejected",
				Error: "declined"})
			return
		}
		rec.State = "awaiting_approval"
		s.teamDelegate(bctx, front, rec, d)
	})
}

func teamErrText(err error) string {
	if err == nil {
		return "dismissed"
	}
	return err.Error()
}
