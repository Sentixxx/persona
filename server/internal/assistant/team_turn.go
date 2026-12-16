package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A front turn (docs/assistant/team-mode.md "Turns"): one streamed model call over the front's context, its visible
// text pushed as it comes, then the reply kept in the history and its directives carried out. One turn of a front runs
// at a time (team_conversations.turn_state); input that arrives meanwhile starts the next one when it ends.

const (
	teamTriggerUser   = "user"
	teamTriggerDigest = "digest"
	teamTriggerAnswer = "answer"
	// teamTurnTimeout bounds one front turn's model calls.
	teamTurnTimeout = 3 * time.Minute
	// teamLiveEvery is how often a streaming reply's text is pushed at most.
	teamLiveEvery = 80 * time.Millisecond
	// teamContextItems is how many of the newest items the front reads each turn; older ones it knows from its summary.
	teamContextItems = 40
	// teamMaxOutput bounds one front answer.
	teamMaxOutput = 4096
)

// teamStartTurn runs a turn of front id on its own goroutine, or keeps the trigger for when the running one ends (the
// owner's message wins over a digest, so a waiting message never counts as a turn the owner did not start).
func (s *Service) teamStartTurn(id, trigger string) {
	b := &s.team
	b.mu.Lock()
	if b.running == nil {
		b.running = map[string]context.CancelFunc{}
	}
	if _, busy := b.running[id]; busy {
		b.keepPendingLocked(id, trigger)
		b.mu.Unlock()
		return
	}
	b.running[id] = func() {}
	b.mu.Unlock()
	b.work.Go(func() {
		for next := trigger; next != ""; {
			ctx, cancel := context.WithTimeout(context.Background(), teamTurnTimeout)
			b.mu.Lock()
			b.running[id] = cancel
			b.mu.Unlock()
			s.teamTurn(ctx, id, next)
			cancel()
			b.mu.Lock()
			next = b.pending[id]
			delete(b.pending, id)
			if next == "" {
				delete(b.running, id)
			}
			b.mu.Unlock()
		}
	})
}

func (b *teamBook) keepPendingLocked(id, trigger string) {
	if b.pending == nil {
		b.pending = map[string]string{}
	}
	if b.pending[id] == "" || trigger == teamTriggerUser || trigger == teamTriggerAnswer {
		b.pending[id] = trigger
	}
}

// teamInterrupt stops front id's running turn (the stop button): what it showed so far is kept.
func (s *Service) teamInterrupt(id string) {
	b := &s.team
	b.mu.Lock()
	cancel := b.running[id]
	delete(b.pending, id)
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// teamTurn is one turn of front id.
func (s *Service) teamTurn(ctx context.Context, id, trigger string) {
	st := s.teamDB()
	if st == nil {
		return
	}
	front, err := st.TeamConversation(ctx, id)
	if err != nil || front == nil || front.ArchivedAt != nil {
		return
	}
	auto := trigger == teamTriggerDigest
	if cfg := s.settings(ctx); auto && (!cfg.teamMode() || cfg.MainFront != id) {
		return // the mode went back to single agent while the reports waited: they stay in the front's history
	}
	if auto && front.AutoHops >= teamMaxAutoHops {
		s.logf("team %s: %d turns in a row without the owner; the digest waits for the owner's next message", id, front.AutoHops)
		return
	}
	seq, err := st.BeginTeamTurn(ctx, id, trigger, auto)
	if errors.Is(err, db.ErrTeamTurnBusy) {
		// Another manager's turn, or one a restart cut off that recovery has not ended yet: try again in a while,
		// never at once (that would spin on the database).
		time.AfterFunc(teamBusyRetry, func() { s.teamStartTurn(id, trigger) })
		return
	}
	if err != nil {
		s.logf("team %s: begin a turn: %v", id, err)
		return
	}
	s.teamHold(id, true)
	defer func() {
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := st.EndTeamTurn(ectx, id, seq); err != nil {
			s.logf("team %s: end turn %d: %v", id, seq, err)
		}
		s.teamHold(id, false)
	}()
	cfg := s.settings(ctx)
	lang := s.lang(ctx)
	system, messages, fresh, err := s.teamContext(ctx, front, cfg, lang)
	if err != nil {
		s.logf("team %s: context: %v", id, err)
		s.teamNotice(context.WithoutCancel(ctx), front, "error", i18n.T(lang, "assistant-team.model_error", i18n.Args{"error": teamErrorLine(err)}))
		return
	}
	if !fresh || len(messages) == 0 || messages[len(messages)-1].Role != ai.RoleUser {
		return // nothing new to answer
	}
	client, err := s.teamClient(ctx, cfg)
	if err != nil {
		s.teamNotice(context.WithoutCancel(ctx), front, "error", i18n.T(lang, "assistant-team.model_error", i18n.Args{"error": teamErrorLine(err)}))
		return
	}
	defer s.teamCompact(context.WithoutCancel(ctx), id, client, lang)
	stream := newTeamStream()
	var visible strings.Builder
	var pushed time.Time
	req := ai.Request{System: system, Messages: messages, MaxTokens: teamMaxOutput, SessionID: id,
		OnDelta: func(chunk string) {
			if safe := stream.feed(chunk); safe != "" {
				visible.WriteString(safe)
				if time.Since(pushed) >= teamLiveEvery {
					pushed = time.Now()
					s.teamLive(front, visible.String())
				}
			}
		}}
	reply, callErr := client.Chat(ctx, req)
	end := stream.finish()
	// A reply the stream did not show (a client that answered without streaming) is filtered as a whole.
	if callErr == nil && end.body == "" && !end.opened && strings.TrimSpace(reply.Text) != "" && visible.Len() == 0 {
		whole := newTeamStream()
		whole.feed(reply.Text)
		end = whole.finish()
	}
	wctx := context.WithoutCancel(ctx)
	if end.body != "" {
		if _, err := s.teamAppend(wctx, front, proto.Item{Role: "assistant", Kind: proto.KindText, Text: end.body}); err != nil {
			s.logf("team %s: keep the reply: %v", id, err)
		}
	}
	s.teamLive(front, "")
	if callErr != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
			s.teamNotice(wctx, front, "stopped", i18n.T(lang, "assistant-team.stopped"))
			return
		}
		s.logf("team %s: turn %d: %v", id, seq, callErr)
		s.teamNotice(wctx, front, "error", i18n.T(lang, "assistant-team.model_error", i18n.Args{"error": teamErrorLine(callErr)}))
		return
	}
	if !end.opened {
		return
	}
	allowNew := s.teamRegistry().allowsNew(cfg.teamPolicies().HarnessPolicy)
	directives, problems := parseTeamControl(end, allowNew)
	if len(problems) > 0 {
		directives, problems = s.teamFix(ctx, client, system, messages, reply.Text, problems, lang, allowNew)
	}
	if len(problems) > 0 {
		s.logf("team %s: turn %d: directive block refused: %s", id, seq, strings.Join(problems, "; "))
		s.teamNotice(wctx, front, "directive_error", i18n.T(lang, "assistant-team.directive_invalid"))
		return
	}
	s.teamDirect(wctx, front, seq, directives)
}

// teamCompactAfter is how many items past the summary a front keeps before the oldest go into it; the newest
// teamContextItems always stay as they are.
const teamCompactAfter = teamContextItems + 20

// teamCompact folds the front's older items into its rolling summary once there are more than teamCompactAfter after
// it: the model's own call, without streaming. A failure leaves the summary as it was (the next turn tries again).
func (s *Service) teamCompact(ctx context.Context, id string, client *ai.Client, lang i18n.Lang) {
	st := s.teamDB()
	front, err := st.TeamConversation(ctx, id)
	if err != nil || front == nil {
		return
	}
	items, tail, err := s.teamTail(ctx, front, 1000)
	if err != nil || tail-front.SummaryThroughSeq <= teamCompactAfter {
		return
	}
	through := tail - teamContextItems
	data := prompts.TeamFrontSummary{Language: string(lang), Previous: front.Summary}
	for _, it := range items {
		if it.Seq <= front.SummaryThroughSeq || it.Seq > through || it.Kind != proto.KindText {
			continue
		}
		who := "owner"
		switch {
		case it.Role == "assistant":
			who = "Persona"
		case it.Injected != nil && it.Injected.State == "team_notice":
			continue
		case it.Injected != nil && it.Injected.State == "team_digest":
			who = "report"
		case it.Injected != nil:
			who = "answer"
		}
		data.Lines = append(data.Lines, prompts.TeamFrontLine{Who: who, Text: clipRunes(it.Text, 2000)})
	}
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	reply, err := client.Chat(cctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderTeamFrontSummary(data)}},
		MaxTokens: 1500, OnDelta: func(string) {}})
	if err != nil || strings.TrimSpace(reply.Text) == "" {
		s.logf("team %s: summary not updated: %v", id, err)
		return
	}
	if err := st.PutTeamSummary(ctx, id, clipRunes(strings.TrimSpace(reply.Text), 3000), through); err != nil {
		s.logf("team %s: keep the summary: %v", id, err)
	}
}

// teamBusyRetry is how long a turn waits when its front's turn is taken in the database.
var teamBusyRetry = 3 * time.Second

// teamHold notes whether this process holds front id's turn in the database (what recovery must leave alone).
func (s *Service) teamHold(id string, on bool) {
	b := &s.team
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.holding == nil {
		b.holding = map[string]bool{}
	}
	if on {
		b.holding[id] = true
	} else {
		delete(b.holding, id)
	}
}

// teamFix asks the front once to correct an invalid directive block (without streaming: nothing of it is shown).
func (s *Service) teamFix(ctx context.Context, client *ai.Client, system string, messages []ai.Message, answer string, problems []string,
	lang i18n.Lang, allowNew bool) ([]teamDirective, []string) {
	fix := slices.Clone(messages)
	fix = append(fix, ai.Message{Role: ai.RoleAssistant, Content: answer},
		ai.Message{Role: ai.RoleUser, Content: prompts.RenderTeamFrontFix(prompts.TeamFrontFix{Language: string(lang), Problems: problems})})
	// OnDelta set (and nothing shown) lets a provider answer with one whole JSON body (ai.Request.OnDelta).
	reply, err := client.Chat(ctx, ai.Request{System: system, Messages: fix, MaxTokens: teamMaxOutput, OnDelta: func(string) {}})
	if err != nil {
		return nil, []string{err.Error()}
	}
	stream := newTeamStream()
	stream.feed(reply.Text)
	end := stream.finish()
	if !end.opened {
		return nil, nil // the front took the block back: nothing to do
	}
	return parseTeamControl(end, allowNew)
}

// teamClient is the front's model: the API pool team settings name, else the assistant.team use's own pool, else its
// model (Information processing's until it is given one).
func (s *Service) teamClient(ctx context.Context, cfg Settings) (*ai.Client, error) {
	if s.team.model != nil {
		return s.team.model, nil
	}
	pool := cfg.teamPolicies().APIPool
	if pool == "" {
		if r, err := s.modelRecord(ctx, purposeTeam); err == nil && r.Pool != "" {
			pool = r.Pool.String()
		}
	}
	if pool != "" {
		if client, _, _, ok := s.apiPoolClient(ctx, pool, purposeTeam, "team.front"); ok {
			return client, nil
		}
	}
	client, _, err := s.resolvePurposeClient(ctx, purposeTeam, "team.front")
	return client, err
}

// teamNotice adds one of the front's own notices (a stop, an error, a refused directive) to its history. It is not
// read back to the model.
func (s *Service) teamNotice(ctx context.Context, front *db.TeamConversation, state, line string) {
	if _, err := s.teamAppend(ctx, front, proto.Item{Role: "user", Kind: proto.KindText, Text: line,
		Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "team_notice", Title: state, Line: line}}); err != nil {
		s.logf("team %s: notice: %v", front.ID, err)
	}
}

// ---- the context ----

// teamContext is the front's system prompt (with its state) and its conversation as model turns: the newest items
// after its summary, the owner's messages, its own answers, execution reports and the owner's answers to its
// questions. Its own notices stay out. fresh: some input came after what the last turn read. Input that came while
// the last turn ran is read after that turn's answer, as it happened, even though it was stored before the answer.
func (s *Service) teamContext(ctx context.Context, front *db.TeamConversation, cfg Settings, lang i18n.Lang) (string, []ai.Message, bool, error) {
	st := s.teamDB()
	items, tail, err := s.teamTail(ctx, front, teamContextItems)
	if err != nil {
		return "", nil, false, err
	}
	routes, err := st.TeamRoutes(ctx, front.ID)
	if err != nil {
		return "", nil, false, err
	}
	open, err := st.TeamDirectivesOf(ctx, front.ID, 20)
	if err != nil {
		return "", nil, false, err
	}
	data := prompts.TeamFront{Language: string(lang), NewRoutes: s.teamRegistry().allowsNew(cfg.teamPolicies().HarnessPolicy),
		Summary: front.Summary, Projects: s.teamProjects(ctx), Todos: s.teamTodos(ctx, cfg)}
	last := teamLastReports(items)
	for _, r := range routes {
		data.Routes = append(data.Routes, prompts.TeamFrontRoute{Key: r.RouteKey, State: r.State, Last: last[r.RouteKey]})
	}
	for _, d := range open {
		if d.Op != "delegate" || (d.State != "dispatching" && d.State != "dispatched" && d.State != "proposed") {
			continue
		}
		dir, ok := teamDirectiveOf(d.Payload)
		if !ok {
			continue
		}
		data.Open = append(data.Open, prompts.TeamFrontDirective{Route: dir.Route, State: d.State, Brief: clipRunes(dir.Brief, 160)})
	}
	b := &s.team
	b.mu.Lock()
	read := b.consumed[front.ID]
	if b.consumed == nil {
		b.consumed = map[string]int{}
	}
	b.consumed[front.ID] = tail
	b.mu.Unlock()
	var messages []ai.Message
	add := func(role, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content += "\n\n" + text
			return
		}
		messages = append(messages, ai.Message{Role: role, Content: text})
	}
	var late []proto.Item
	for _, it := range items {
		if it.Seq <= front.SummaryThroughSeq {
			continue
		}
		input := teamInput(it)
		switch {
		case it.Injected != nil && it.Injected.State == "team_notice":
		case input && read > 0 && it.Seq > read:
			late = append(late, it)
		case input:
			add(ai.RoleUser, it.Text) // the owner's words, a report or an answer as the model reads it
		case it.Role == "assistant" && it.Kind == proto.KindText:
			add(ai.RoleAssistant, it.Text)
		}
	}
	for _, it := range late {
		add(ai.RoleUser, it.Text)
	}
	fresh := len(late) > 0 || read == 0
	// A conversation starts with the owner's turn.
	for len(messages) > 0 && messages[0].Role != ai.RoleUser {
		messages = messages[1:]
	}
	return prompts.RenderTeamFront(data), messages, fresh, nil
}

// teamInput: it is something the front answers (the owner's message, a report, an answer to its question).
func teamInput(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && (it.Injected == nil || it.Injected.State != "team_notice")
}

// teamErrorLine is an error as the front's notice shows it: short, and never anything a model echoed of a block.
func teamErrorLine(err error) string {
	line := firstLine(err.Error())
	if i := strings.Index(line, "<persona-control"); i >= 0 {
		line = line[:i]
	}
	return clipRunes(strings.TrimSpace(line), 200)
}

// teamLastReports is the first line of each route's newest report among items.
func teamLastReports(items []proto.Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		if it.Injected != nil && it.Injected.State == "team_digest" {
			out[it.Injected.Title] = clipRunes(firstLine(it.Injected.Detail), 160)
		}
	}
	return out
}

func clipRunes(text string, n int) string {
	r := []rune(text)
	if len(r) <= n {
		return text
	}
	return string(r[:n-1]) + "…"
}

// teamProjects are the projects with a leader the front may delegate to.
func (s *Service) teamProjects(ctx context.Context) []prompts.TeamFrontProject {
	list, err := s.teamProjectList(ctx)
	if err != nil {
		return nil
	}
	var out []prompts.TeamFrontProject
	for _, p := range list {
		if _, ok := teamLeaderOf(p); !ok {
			continue
		}
		out = append(out, prompts.TeamFrontProject{ID: string(p.ID), Title: cmp.Or(p.Name, string(p.ID))})
		if len(out) == 20 {
			break
		}
	}
	return out
}

// teamTodos are the open to-dos Main supervises, newest first, at most ten.
func (s *Service) teamTodos(ctx context.Context, cfg Settings) []prompts.TeamFrontTodo {
	if cfg.Main == "" {
		return nil
	}
	s.todos.mu.RLock()
	var open []Todo
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor != cfg.Main {
			continue
		}
		open = append(open, *t)
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(open, func(a, b Todo) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	var out []prompts.TeamFrontTodo
	for _, t := range open[:min(len(open), 10)] {
		out = append(out, prompts.TeamFrontTodo{Title: clipRunes(t.Title, 120), State: cmp.Or(t.Supervision.State, "in_progress")})
	}
	return out
}
