package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- the fixture ----

// teamMemStore is a memory database with team mode's tables over the durable history fake.
type teamMemStore struct {
	*memHistoryStore
	tmu    sync.Mutex
	convs  map[string]*db.TeamConversation
	routes map[string]*db.TeamRoute
	dirs   []*db.TeamDirective
}

func newTeamMemStore() *teamMemStore {
	return &teamMemStore{memHistoryStore: newMemHistoryStore(), convs: map[string]*db.TeamConversation{}, routes: map[string]*db.TeamRoute{}}
}

func (m *teamMemStore) TeamConversation(_ context.Context, id string) (*db.TeamConversation, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	if c := m.convs[id]; c != nil {
		cp := *c
		return &cp, nil
	}
	return nil, nil
}

func (m *teamMemStore) MainTeamConversation(ctx context.Context) (*db.TeamConversation, error) {
	m.tmu.Lock()
	var id string
	for _, c := range m.convs {
		if c.ArchivedAt == nil {
			id = c.ID
		}
	}
	m.tmu.Unlock()
	if id == "" {
		return nil, nil
	}
	return m.TeamConversation(ctx, id)
}

func (m *teamMemStore) EnsureMainTeamConversation(ctx context.Context, c db.TeamConversation) (*db.TeamConversation, error) {
	if got, _ := m.MainTeamConversation(ctx); got != nil {
		return got, nil
	}
	m.tmu.Lock()
	c.Role, c.TurnState, c.CreatedAt = "main_front", "idle", time.Now()
	m.convs[c.ID] = &c
	m.tmu.Unlock()
	return m.TeamConversation(ctx, c.ID)
}

func (m *teamMemStore) BeginTeamTurn(_ context.Context, id, trigger string, auto bool) (int, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	c := m.convs[id]
	if c == nil || c.TurnState != "idle" {
		return 0, db.ErrTeamTurnBusy
	}
	c.TurnSeq++
	c.TurnState, c.TurnTrigger = "running", trigger
	if auto {
		c.AutoHops++
	} else {
		c.AutoHops = 0
	}
	return c.TurnSeq, nil
}

func (m *teamMemStore) EndTeamTurn(_ context.Context, id string, seq int) error {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	if c := m.convs[id]; c != nil && c.TurnSeq == seq {
		c.TurnState = "idle"
	}
	return nil
}

func (m *teamMemStore) InterruptedTeamTurns(_ context.Context, running []string) (map[string]int, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	out := map[string]int{}
	for _, c := range m.convs {
		if c.TurnState == "running" && !slices.Contains(running, c.ID) {
			c.TurnState = "idle"
			out[c.ID] = c.TurnSeq
		}
	}
	return out, nil
}

func (m *teamMemStore) PutTeamSummary(_ context.Context, id, summary string, through int) error {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	if c := m.convs[id]; c != nil && c.SummaryThroughSeq <= through {
		c.Summary, c.SummaryThroughSeq = summary, through
	}
	return nil
}

func (m *teamMemStore) TeamRoutes(_ context.Context, conv string) ([]db.TeamRoute, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	var out []db.TeamRoute
	for _, r := range m.routes {
		if r.Conversation == conv && r.State != "closed" {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b db.TeamRoute) int { return strings.Compare(a.RouteKey, b.RouteKey) })
	return out, nil
}

func (m *teamMemStore) EnsureTeamRoute(_ context.Context, r db.TeamRoute) (db.TeamRoute, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	for _, have := range m.routes {
		if have.Conversation == r.Conversation && have.RouteKey == r.RouteKey && have.State != "closed" {
			return *have, nil
		}
	}
	if r.State == "" {
		r.State = "idle"
	}
	m.routes[r.ID] = &r
	return r, nil
}

func (m *teamMemStore) MarkTeamRouteDigested(_ context.Context, id, machine, session string, seq int) (bool, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	r := m.routes[id]
	if r == nil || r.LastDigestMachine == machine && r.LastDigestSession == session && r.LastDigestSeq >= seq {
		return false, nil
	}
	r.LastDigestMachine, r.LastDigestSession, r.LastDigestSeq = machine, session, seq
	return true, nil
}

func (m *teamMemStore) ProposeTeamDirective(_ context.Context, t db.TeamDirective) (db.TeamDirective, bool, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	for _, d := range m.dirs {
		if d.Conversation == t.Conversation && d.TurnSeq == t.TurnSeq && d.DirectiveID == t.DirectiveID {
			return *d, false, nil
		}
	}
	t.State, t.CreatedAt, t.UpdatedAt = "proposed", time.Now(), time.Now()
	m.dirs = append(m.dirs, &t)
	return t, true, nil
}

func (m *teamMemStore) MoveTeamDirective(_ context.Context, once string, u db.TeamDirectiveUpdate) error {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	for _, d := range m.dirs {
		if d.OnceID != once {
			continue
		}
		if !slices.Contains(u.From, d.State) {
			return db.ErrTeamDirectiveState
		}
		d.State, d.UpdatedAt = u.To, time.Now()
		if len(u.Decision) > 0 {
			d.Decision = u.Decision
		}
		d.RouteID = cmp.Or(u.RouteID, d.RouteID)
		d.ResolvedMachine = cmp.Or(u.ResolvedMachine, d.ResolvedMachine)
		d.ResolvedSession = cmp.Or(u.ResolvedSession, d.ResolvedSession)
		d.Error = cmp.Or(u.Error, d.Error)
		if u.Dispatched {
			now := time.Now()
			d.DispatchedAt = &now
		}
		return nil
	}
	return db.ErrTeamDirectiveState
}

func (m *teamMemStore) OpenTeamDirectives(context.Context) ([]db.TeamDirective, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	var out []db.TeamDirective
	for _, d := range m.dirs {
		if d.State == "proposed" || d.State == "awaiting_approval" || d.State == "dispatching" {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (m *teamMemStore) TeamDirectivesOf(_ context.Context, conv string, limit int) ([]db.TeamDirective, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	var out []db.TeamDirective
	for i := len(m.dirs) - 1; i >= 0 && len(out) < limit; i-- {
		if m.dirs[i].Conversation == conv {
			out = append(out, *m.dirs[i])
		}
	}
	return out, nil
}

func (m *teamMemStore) directive(once string) db.TeamDirective {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	for _, d := range m.dirs {
		if d.OnceID == once {
			return *d
		}
	}
	return db.TeamDirective{}
}

var _ teamStore = (*teamMemStore)(nil)

// teamModel is the front's scripted model: each call answers the next reply, streamed in chunks of chunk bytes.
type teamModel struct {
	mu      sync.Mutex
	replies []string
	asked   []ai.Request
	chunk   int
	gate    chan struct{} // when set, a call waits for it after its first chunk
}

func (m *teamModel) client() *ai.Client {
	return ai.NewRun(ai.Config{Model: "front-test"}, func(ctx context.Context, r ai.Request) (ai.Reply, error) {
		m.mu.Lock()
		m.asked = append(m.asked, r)
		if len(m.replies) == 0 {
			m.mu.Unlock()
			return ai.Reply{}, errors.New("no scripted reply")
		}
		reply := m.replies[0]
		m.replies = m.replies[1:]
		size, gate := max(m.chunk, 1), m.gate
		m.mu.Unlock()
		for i := 0; i < len(reply); i += size {
			if r.OnDelta != nil {
				r.OnDelta(reply[i:min(i+size, len(reply))])
			}
			if gate != nil && i == 0 {
				select {
				case <-gate:
				case <-ctx.Done():
					return ai.Reply{}, ctx.Err()
				}
			}
		}
		return ai.Reply{Text: reply}, nil
	})
}

// script queues replies (after any still queued).
func (m *teamModel) script(replies ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies = append(m.replies, replies...)
}

func (m *teamModel) calls() []ai.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.asked)
}

type teamFixture struct {
	t     *testing.T
	s     *Service
	f     *fakeHub
	st    *teamMemStore
	model *teamModel
}

func newTeamFixture(t *testing.T) *teamFixture {
	t.Helper()
	f := newFakeHub()
	st := newTeamMemStore()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	withMainConversation(t, s, f)
	m := &teamModel{chunk: 3}
	s.team.model = m.client()
	s.team.projectsList = func(context.Context) ([]assistantwire.ProjectRecord, error) { return nil, nil }
	old := teamWakeDelay
	teamWakeDelay = 20 * time.Millisecond
	t.Cleanup(func() {
		s.team.work.Wait()
		teamWakeDelay = old
	})
	return &teamFixture{t: t, s: s, f: f, st: st, model: m}
}

func (x *teamFixture) teamOn() mainModeView {
	x.t.Helper()
	cfg, err := x.s.setMainMode(context.Background(), mainModeRequest{Mode: mainModeTeam})
	if err != nil {
		x.t.Fatal(err)
	}
	return x.s.mainModeView(cfg)
}

func (x *teamFixture) front() *db.TeamConversation {
	x.t.Helper()
	cfg := x.s.settings(context.Background())
	c, _ := x.st.TeamConversation(context.Background(), cfg.MainFront)
	if c == nil {
		x.t.Fatal("no front")
	}
	return c
}

// call is a node call through devices.call's interception, as the hub makes it.
func (x *teamFixture) call(method string, params any) (json.RawMessage, bool, error) {
	x.t.Helper()
	raw, _ := json.Marshal(params)
	front := x.front()
	return x.s.teamCall(context.Background(), front.MachineID, method, raw)
}

func (x *teamFixture) send(text, id string) {
	x.t.Helper()
	if _, handled, err := x.call("session.send", map[string]any{"session_id": x.front().ID, "text": text, "client_msg_id": id}); !handled || err != nil {
		x.t.Fatalf("send: handled=%v err=%v", handled, err)
	}
}

func (x *teamFixture) settle() {
	x.t.Helper()
	x.s.team.work.Wait()
}

func (x *teamFixture) items() []proto.Item {
	x.t.Helper()
	got, _, err := x.s.teamTail(context.Background(), x.front(), 1000)
	if err != nil {
		x.t.Fatal(err)
	}
	return got
}

// frontEvents are the node events the front sent the hub, in order.
func (x *teamFixture) frontEvents(event string) []json.RawMessage {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	var out []json.RawMessage
	for _, e := range x.f.told {
		if e.event != devicewire.EventNode {
			continue
		}
		var ev devicewire.NodeEvent
		if json.Unmarshal(e.params, &ev) == nil && ev.Event == event {
			out = append(out, ev.Params)
		}
	}
	return out
}

// sentTo waits for n relays into conversation id (relay delivery runs on its own goroutine) and answers them.
func (x *teamFixture) sentTo(id string, n int) []string {
	x.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := x.f.sentTexts(id)
		if len(got) >= n || time.Now().After(deadline) {
			time.Sleep(50 * time.Millisecond) // and nothing more arrives
			return x.f.sentTexts(id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// answerCards waits for at least one front card and answers each with answer(its first question, its options).
func (x *teamFixture) answerCards(answer func(question string, options []proto.QuestionOption) proto.Resolution) int {
	x.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		x.s.questions.mu.Lock()
		n := 0
		for _, q := range x.s.questions.m {
			if strings.HasPrefix(q.ix.ID, teamAskPrefix) {
				q.answer <- answer(q.ix.Questions[0].Question, q.ix.Questions[0].Options)
				n++
			}
		}
		x.s.questions.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func control(directives string) string {
	return `<persona-control>{"v":1,"directives":[` + directives + `]}</persona-control>`
}

// ---- single_agent ----

// Single agent mode is the default and team mode leaves everything of it alone: no main_mode in the saved
// settings, no interception, no report from Main's turns.
func TestTeamSingleAgentUntouched(t *testing.T) {
	x := newTeamFixture(t)
	ctx := context.Background()
	cfg := x.s.settings(ctx)
	if cfg.teamMode() || cfg.MainMode != "" || cfg.MainFront != "" {
		t.Fatalf("settings start in team mode: %+v", cfg)
	}
	raw, _ := json.Marshal(cfg)
	for _, key := range []string{`"main_mode"`, `"main_front"`, `"team"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("single agent settings carry %s: %s", key, raw)
		}
	}
	if _, handled, _ := x.s.teamCall(ctx, "server", "session.send", json.RawMessage(`{"session_id":"conv1","text":"hi"}`)); handled {
		t.Fatal("a send to Main was intercepted")
	}
	if _, handled, _ := x.s.teamCall(ctx, "server", "session.send", json.RawMessage(`{"session_id":"team-unknown","text":"hi"}`)); handled {
		t.Fatal("an unknown team id was intercepted")
	}
	x.f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: "q"}, proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "a"})
	x.s.teamTurnSettled(ctx, "server", "conv1")
	if len(x.frontEvents("session.items")) != 0 || len(x.model.calls()) != 0 {
		t.Fatal("a Main turn in single agent mode reached a front")
	}
	if v := x.s.mainModeView(cfg); v.MainMode != mainModeSingle {
		t.Fatalf("view = %+v", v)
	}
}

// ---- switching ----

func TestTeamModeSwitchRoundTrip(t *testing.T) {
	x := newTeamFixture(t)
	ctx := context.Background()
	v := x.teamOn()
	if v.MainMode != mainModeTeam || !strings.HasPrefix(v.MainFront, teamSessionPrefix) || v.MainFrontMachineID != "server" || v.Main != "conv1" {
		t.Fatalf("team view = %+v", v)
	}
	routes, _ := x.st.TeamRoutes(ctx, v.MainFront)
	if len(routes) != 1 || routes[0].RouteKey != teamMainRoute || routes[0].Kind != "symbolic_main" {
		t.Fatalf("routes = %+v", routes)
	}
	// The assistant's view carries the mode for the apps (GET /api/v1/assistant).
	rec := httptest.NewRecorder()
	x.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view struct {
		MainMode  string `json:"main_mode"`
		MainFront string `json:"main_front"`
		Main      string `json:"main"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.MainMode != mainModeTeam || view.MainFront != v.MainFront || view.Main != "conv1" {
		t.Fatalf("GET /api/v1/assistant = %d %s", rec.Code, rec.Body.String())
	}
	cfg, err := x.s.setMainMode(ctx, mainModeRequest{Mode: mainModeSingle})
	if err != nil || cfg.teamMode() || cfg.MainFront != v.MainFront || cfg.Main != "conv1" {
		t.Fatalf("back to single agent: %+v %v", cfg, err)
	}
	if again := x.teamOn(); again.MainFront != v.MainFront {
		t.Fatalf("team mode made another front: %s, then %s", v.MainFront, again.MainFront)
	}
	if _, err := x.s.setMainMode(ctx, mainModeRequest{Mode: "both"}); err == nil {
		t.Fatal("an unknown mode was taken")
	}
	if _, err := x.s.setMainMode(ctx, mainModeRequest{Mode: mainModeTeam, Team: &teamSettings{ReusePolicy: "nope"}}); err == nil {
		t.Fatal("an unknown reuse policy was taken")
	}
	if _, err := x.s.setMainMode(ctx, mainModeRequest{Mode: mainModeTeam, Team: &teamSettings{HarnessPolicy: teamHarnessDefault}}); err != nil {
		t.Fatal(err)
	}
}

// The switch goes through PUT /api/v1/assistant (a route the hub relays already) and answers the mode's view; a body
// with other settings too takes the ordinary path.
func TestTeamModeSwitchOverPut(t *testing.T) {
	x := newTeamFixture(t)
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		x.s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	rec := put(`{"main_mode":"team","team":{"harness_policy":"off"}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"main_mode":"team"`) || !strings.Contains(rec.Body.String(), `"harness_policies":["off","default"]`) {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	if cfg := x.s.settings(context.Background()); !cfg.teamMode() || cfg.Team == nil || cfg.Team.HarnessPolicy != "off" {
		t.Fatalf("settings = %+v", cfg)
	}
	if rec := put(`{"main_mode":"sometimes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a bad mode = %d", rec.Code)
	}
	// An ordinary save leaves the mode alone, even one that names it beside other settings.
	if rec := put(`{"main_tasks_quiet":false,"main_mode":"single_agent"}`); rec.Code != http.StatusOK {
		t.Fatalf("ordinary PUT = %d %s", rec.Code, rec.Body.String())
	}
	if cfg := x.s.settings(context.Background()); !cfg.teamMode() {
		t.Fatal("an ordinary settings save changed the mode")
	}
	if rec := put(`{"main_mode":"single_agent"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"main_mode":"single_agent"`) {
		t.Fatalf("back = %d %s", rec.Code, rec.Body.String())
	}
}

// ---- a turn ----

// The owner's message streams an answer whose directive block never reaches the apps, and the delegation goes into
// Main once, marked as the front's.
func TestTeamTurnStreamsAndDelegatesToMain(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script("好的，我让执行层查一下。" + control(`{"id":"d1","op":"delegate","route":"main","brief":"Check API pool streaming.","intent":"readonly"}`))
	x.send("帮我看看 API 池支持流式吗", "c1")
	x.settle()

	for _, raw := range x.frontEvents("session.delta") {
		var d struct{ Text string }
		_ = json.Unmarshal(raw, &d)
		for _, leak := range []string{"<persona", "<", `"directives"`, "Check API pool"} {
			if strings.Contains(d.Text, leak) {
				t.Fatalf("a delta showed %q: %q", leak, d.Text)
			}
		}
	}
	deltas := x.frontEvents("session.delta")
	if len(deltas) < 2 || string(deltas[len(deltas)-1]) != fmt.Sprintf(`{"session_id":%q,"text":""}`, x.front().ID) {
		t.Fatalf("the live text was not cleared last: %s", deltas)
	}
	items := x.items()
	if len(items) != 3 || items[0].ClientMsgID != "c1" || items[1].Role != "assistant" || items[1].Text != "好的，我让执行层查一下。" ||
		items[2].Injected == nil || items[2].Injected.State != "team_notice" || items[2].Injected.Title != "delegated" {
		t.Fatalf("items = %+v", items)
	}
	for i, it := range items {
		if it.Seq != i+1 {
			t.Fatalf("seq %d at %d", it.Seq, i)
		}
	}
	texts := x.sentTo("conv1", 1)
	if len(texts) != 1 || !strings.Contains(texts[0], "Check API pool streaming.") || !strings.Contains(texts[0], "Persona") {
		t.Fatalf("Main got %q", texts)
	}
	once := teamOnceID(x.front().ID, 1, "d1")
	if d := x.st.directive(once); d.State != "dispatched" || d.ResolvedSession != "conv1" || d.DispatchedAt == nil {
		t.Fatalf("directive = %+v", d)
	}
	// A retried send of the same message changes nothing.
	x.send("帮我看看 API 池支持流式吗", "c1")
	x.settle()
	if n := len(x.items()); n != 3 || len(x.model.calls()) != 1 {
		t.Fatalf("a retried send ran again: %d items, %d model calls", n, len(x.model.calls()))
	}
	// The front's context: its system prompt with the state, the owner's message last.
	call := x.model.calls()[0]
	if !strings.Contains(call.System, "<persona-control>") || call.Messages[len(call.Messages)-1].Role != ai.RoleUser || call.OnDelta == nil {
		t.Fatalf("call = %+v", call)
	}
}

// A block split anywhere in the stream stays out of the deltas (one byte at a time here).
func TestTeamTurnByteStreamNeverLeaks(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.chunk = 1
	x.model.script("a < b, 还有 <persona-ctl 不是标签。" + control(`{"id":"d1","op":"delegate","route":"main","brief":"secret brief"}`))
	x.send("q", "c1")
	x.settle()
	for _, raw := range x.frontEvents("session.delta") {
		if strings.Contains(string(raw), "persona-control") || strings.Contains(string(raw), "secret") {
			t.Fatalf("leak: %s", raw)
		}
	}
	if got := x.items()[1].Text; got != "a < b, 还有 <persona-ctl 不是标签。" {
		t.Fatalf("reply = %q", got)
	}
}

// An invalid block is corrected once; one that stays invalid carries nothing out and says so.
func TestTeamTurnInvalidBlock(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script("ok"+control(`{"id":"d1","op":"delegate","route":"main"}`), control(`{"id":"d1","op":"todo"}`))
	x.send("q", "c1")
	x.settle()
	if n := len(x.sentTo("conv1", 1)); n != 0 {
		t.Fatalf("an invalid directive went out %d times", n)
	}
	calls := x.model.calls()
	if len(calls) != 2 || !strings.Contains(calls[1].Messages[len(calls[1].Messages)-1].Content, "brief") {
		t.Fatalf("correction call = %+v", calls)
	}
	items := x.items()
	if last := items[len(items)-1]; last.Injected == nil || last.Injected.Title != "directive_error" {
		t.Fatalf("last item = %+v", last)
	}
}

// ---- reports ----

// Acceptance 2: front delegates to Main, Main works and its turn ends, the report comes back and wakes the front,
// which tells the owner in a sentence.
func TestTeamClosedLoop(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script(
		"我交给执行层了。"+control(`{"id":"d1","op":"delegate","route":"main","brief":"Research API pools."}`),
		"查完了：两个池都支持流式。",
	)
	x.send("查一下 API 池", "c1")
	x.settle()
	x.f.setItems(proto.Item{Seq: 7, Role: "user", Kind: proto.KindText, Text: "delegated"},
		proto.Item{Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Both pools stream. PR: https://example.com/pr/1."})
	x.s.teamTurnSettled(context.Background(), "server", "conv1")
	x.s.teamTurnSettled(context.Background(), "server", "conv1") // a settle that fires twice reports once
	time.Sleep(3 * teamWakeDelay)
	x.settle()
	items := x.items()
	var reports int
	for _, it := range items {
		if it.Injected != nil && it.Injected.State == "team_digest" {
			reports++
			if it.Injected.Title != teamMainRoute || !strings.Contains(it.Injected.Detail, "https://example.com/pr/1") || !strings.Contains(it.Text, "status=done") {
				t.Fatalf("report = %+v", it)
			}
		}
	}
	if reports != 1 {
		t.Fatalf("%d reports", reports)
	}
	if last := items[len(items)-1]; last.Role != "assistant" || last.Text != "查完了：两个池都支持流式。" {
		t.Fatalf("last = %+v", last)
	}
	second := x.model.calls()[1]
	if !strings.Contains(second.Messages[len(second.Messages)-1].Content, "Both pools stream.") {
		t.Fatalf("the report did not reach the front: %+v", second.Messages)
	}
	if c := x.front(); c.AutoHops != 1 || c.TurnState != "idle" {
		t.Fatalf("front = %+v", c)
	}
}

// Reports alone never run the front more than teamMaxAutoHops turns in a row.
func TestTeamAutoHopsBounded(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	for range teamMaxAutoHops + 2 {
		x.model.script("继续。" + control(`{"id":"d1","op":"delegate","route":"main","brief":"again"}`))
	}
	x.send("go", "c1")
	x.settle()
	for i := range teamMaxAutoHops + 1 {
		x.f.setItems(proto.Item{Seq: 10 + i, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("round %d", i)})
		x.s.teamTurnSettled(context.Background(), "server", "conv1")
		time.Sleep(3 * teamWakeDelay)
		x.settle()
	}
	if n := len(x.model.calls()); n != 1+teamMaxAutoHops {
		t.Fatalf("%d front turns, want %d", n, 1+teamMaxAutoHops)
	}
}

// ---- routes ----

// Acceptance 3: a project delegation goes to the project's existing leader; nothing new starts.
func TestTeamProjectRouteUsesLeader(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.s.team.projectsList = func(context.Context) ([]assistantwire.ProjectRecord, error) {
		return []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "p1", Name: "Persona"},
			Manager: &assistantwire.ProjectManager{MachineID: wireids.MachineID("server"), SessionID: wireids.SessionID("lead1")}}}, nil
	}
	x.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	x.f.mu.Lock()
	x.f.known["lead1"] = true
	started := len(x.f.starts)
	x.f.mu.Unlock()
	x.model.script("好。"+control(`{"id":"d1","op":"delegate","route":"project:p1","brief":"Plan the next release."}`),
		"发布计划好了。",
		"好。"+control(`{"id":"d1","op":"delegate","route":"project:p2","brief":"No such project."}`))
	x.send("q1", "c1")
	x.settle()
	if texts := x.sentTo("lead1", 1); len(texts) != 1 || !strings.Contains(texts[0], "Plan the next release.") {
		t.Fatalf("leader got %q", texts)
	}
	x.f.mu.Lock()
	if len(x.f.starts) != started {
		t.Fatal("a conversation was started for a project delegation")
	}
	x.f.mu.Unlock()
	routes, _ := x.st.TeamRoutes(context.Background(), x.front().ID)
	if len(routes) != 2 || routes[1].RouteKey != "project:p1" || routes[1].Kind != "symbolic_project" {
		t.Fatalf("routes = %+v", routes)
	}
	// The leader's turn reports back under its project route.
	x.f.setItems(proto.Item{Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Release planned."})
	x.s.teamTurnSettled(context.Background(), "server", "lead1")
	found := false
	for _, it := range x.items() {
		found = found || it.Injected != nil && it.Injected.State == "team_digest" && it.Injected.Title == "project:p1"
	}
	if !found {
		t.Fatal("the leader's turn did not report")
	}
	time.Sleep(3 * teamWakeDelay)
	x.settle()
	// A project with no leader is refused.
	x.send("q2", "c2")
	x.settle()
	items := x.items()
	if last := items[len(items)-1]; last.Injected == nil || last.Injected.Title != "rejected" {
		t.Fatalf("last = %+v", last)
	}
}

// The main route follows Main as it rolls over: the next delegation goes to the new Main, and only its turns report.
func TestTeamMainRouteFollowsRoll(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	setSettings(t, x.s, func(v *Settings) { v.Main = "conv2" })
	x.f.setSessions("server", proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	x.f.mu.Lock()
	x.f.known["conv2"] = true
	x.f.mu.Unlock()
	x.model.script("好。" + control(`{"id":"d1","op":"delegate","route":"main","brief":"After the roll."}`))
	x.send("q", "c1")
	x.settle()
	if len(x.sentTo("conv2", 1)) != 1 || len(x.f.sentTexts("conv1")) != 0 {
		t.Fatalf("old main %q, new main %q", x.f.sentTexts("conv1"), x.f.sentTexts("conv2"))
	}
	x.model.script("收到。")
	x.f.setItems(proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "from the old main"})
	x.s.teamTurnSettled(context.Background(), "server", "conv1")
	x.f.setItems(proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "from the new main"})
	x.s.teamTurnSettled(context.Background(), "server", "conv2")
	var details []string
	for _, it := range x.items() {
		if it.Injected != nil && it.Injected.State == "team_digest" {
			details = append(details, it.Injected.Detail)
		}
	}
	if len(details) != 1 || details[0] != "from the new main" {
		t.Fatalf("reports = %q", details)
	}
	time.Sleep(3 * teamWakeDelay)
}

// ---- replay ----

// Reconnecting with since_seq reads every item after it, page by page, and the newest turns page ends at the tail.
func TestTeamItemsReplay(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	front := x.front()
	for i := range 7 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if _, err := x.s.teamAppend(context.Background(), front, proto.Item{Role: role, Kind: proto.KindText, Text: fmt.Sprintf("m%d", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(params map[string]any) historyPage {
		params["session_id"] = front.ID
		raw, handled, err := x.call(DeviceSessionItems, params)
		if !handled || err != nil {
			t.Fatalf("items: %v %v", handled, err)
		}
		var p historyPage
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var seqs []int
	after := 2
	for {
		p := read(map[string]any{"after_seq": after, "limit": 2})
		for _, it := range p.Items {
			seqs = append(seqs, it.Seq)
		}
		if !p.MoreAfter {
			break
		}
		after = *p.ToSeq
	}
	if !slices.Equal(seqs, []int{3, 4, 5, 6, 7}) {
		t.Fatalf("replay after 2 = %v", seqs)
	}
	p := read(map[string]any{"turns": 2})
	if len(p.Items) != 3 || p.Items[0].Text != "m5" || p.HasMore == nil || !*p.HasMore || *p.CommittedToSeq != 7 {
		t.Fatalf("last turns = %+v", p)
	}
	p = read(map[string]any{"before_seq": 3})
	if len(p.Items) != 2 || p.Items[1].Seq != 2 || *p.HasMore {
		t.Fatalf("before 3 = %+v", p)
	}
	raw, _, err := x.call("session.item", map[string]any{"session_id": front.ID, "item_id": p.Items[0].ID})
	if err != nil || !strings.Contains(string(raw), `"text":"m1"`) {
		t.Fatalf("item = %s %v", raw, err)
	}
	if _, handled, err := x.call("session.watch", map[string]any{"session_id": front.ID}); !handled || err != nil {
		t.Fatal("watch was not answered")
	}
	if _, handled, err := x.call("session.rewind", map[string]any{"session_id": front.ID}); !handled || err == nil {
		t.Fatal("an unsupported call reached a node")
	}
}

// ---- restarts ----

// Acceptance 4: after a restart a cut turn is told, a dispatching delegation the queue holds or Main's transcript
// shows is not sent again, and one that never went out goes exactly once.
func TestTeamRecoverAfterRestart(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	ctx := context.Background()
	front := x.front()
	propose := func(seq int, id, brief string) string {
		payload, _ := json.Marshal(map[string]any{"id": id, "op": "delegate", "route": "main", "brief": brief})
		once := teamOnceID(front.ID, seq, id)
		if _, _, err := x.st.ProposeTeamDirective(ctx, db.TeamDirective{Conversation: front.ID, TurnSeq: seq, DirectiveID: id, Op: "delegate",
			Payload: payload, OnceID: once}); err != nil {
			t.Fatal(err)
		}
		if err := x.st.MoveTeamDirective(ctx, once, db.TeamDirectiveUpdate{From: []string{"proposed"}, To: "dispatching",
			ResolvedMachine: "server", ResolvedSession: "conv1"}); err != nil {
			t.Fatal(err)
		}
		return once
	}
	queued := propose(1, "d1", "queued before the restart")
	if _, err := x.s.admitRelay("conv1", relayMsg{OnceID: queued, From: front.ID, Tool: teamDelegateTool, Text: "queued before the restart"}, true); err != nil {
		t.Fatal(err)
	}
	delivered := propose(2, "d1", "delivered before the restart")
	lost := propose(3, "d1", "never sent")
	x.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	x.f.setItems(proto.Item{Seq: 4, Role: "user", Kind: proto.KindText, Text: "<persona-context kind=\"context\" title=\"x\">\nhi\n</persona-context>\ndelivered before the restart"})
	if _, err := x.st.BeginTeamTurn(ctx, front.ID, teamTriggerUser, false); err != nil {
		t.Fatal(err)
	}
	if done, started := x.s.teamRecover(ctx, true); !done || !started {
		t.Fatal("recovery did not finish")
	}
	for _, once := range []string{queued, delivered, lost} {
		if d := x.st.directive(once); d.State != "dispatched" {
			t.Fatalf("%s = %s", once, d.State)
		}
	}
	x.s.relays.mu.Lock()
	var q []string
	for _, m := range x.s.relays.st.Queue["conv1"] {
		q = append(q, m.OnceID)
	}
	x.s.relays.mu.Unlock()
	if !slices.Equal(q, []string{queued, lost}) {
		t.Fatalf("queue = %q", q)
	}
	// A second pass adds nothing.
	x.s.teamRecover(ctx, false)
	if c := x.front(); c.TurnState != "idle" {
		t.Fatalf("the cut turn still runs: %+v", c)
	}
	var notices []string
	for _, it := range x.items() {
		if it.Injected != nil {
			notices = append(notices, it.Injected.Title)
		}
	}
	if !slices.Equal(notices, []string{"interrupted", "delegated"}) {
		t.Fatalf("notices = %q", notices)
	}
}

// A stop keeps what was shown and says it stopped; nothing of the block runs.
func TestTeamInterrupt(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.gate = make(chan struct{})
	x.model.script("partial answer" + control(`{"id":"d1","op":"delegate","route":"main","brief":"x"}`))
	x.send("q", "c1")
	deadline := time.Now().Add(2 * time.Second)
	for len(x.model.calls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, _, err := x.call("session.interrupt", map[string]any{"session_id": x.front().ID}); err != nil {
		t.Fatal(err)
	}
	x.settle()
	items := x.items()
	if last := items[len(items)-1]; last.Injected == nil || last.Injected.Title != "stopped" {
		t.Fatalf("items = %+v", items)
	}
	if len(x.sentTo("conv1", 1)) != 0 {
		t.Fatal("a stopped turn delegated")
	}
}

// Acceptance 5: back in single agent mode Main is the same conversation and its supervised to-dos keep their
// supervisor; nothing of the front reaches it.
func TestTeamSwitchBackKeepsMain(t *testing.T) {
	x := newTeamFixture(t)
	ctx := context.Background()
	todo, err := x.s.createTodo(ctx, "甲", "做甲", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.s.superviseTodo(ctx, todo.ID, "conv1", []string{"PR merged"}, 0); err != nil {
		t.Fatal(err)
	}
	x.teamOn()
	if got := x.s.teamTodos(ctx, x.s.settings(ctx)); len(got) != 1 || got[0].Title != "甲" {
		t.Fatalf("front todos = %+v", got)
	}
	if _, err := x.s.setMainMode(ctx, mainModeRequest{Mode: mainModeSingle}); err != nil {
		t.Fatal(err)
	}
	cfg := x.s.settings(ctx)
	if cfg.Main != "conv1" || todoNow(x.s, todo.ID).Supervision.Supervisor != "conv1" {
		t.Fatalf("main = %s, supervisor = %s", cfg.Main, todoNow(x.s, todo.ID).Supervision.Supervisor)
	}
	x.f.setItems(proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "done"})
	x.s.teamTurnSettled(ctx, "server", "conv1")
	if n := len(x.items()); n != 0 {
		t.Fatalf("%d front items after switching back", n)
	}
}

func TestTeamLinks(t *testing.T) {
	got := teamLinks("PR: https://example.com/pr/1. See (https://example.com/a), again https://example.com/pr/1")
	if !slices.Equal(got, []string{"https://example.com/pr/1", "https://example.com/a"}) {
		t.Fatalf("links = %q", got)
	}
}

// ---- review findings ----

// A block that something follows (a retraction, a second block) runs nothing, not even after a correction that
// does the same again.
func TestTeamTrailingBlockNeverRuns(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	block := control(`{"id":"d1","op":"delegate","route":"main","brief":"do it"}`)
	x.model.script("好。"+block+" 算了，不用了。", block+block)
	x.send("q", "c1")
	x.settle()
	if n := len(x.sentTo("conv1", 1)); n != 0 {
		t.Fatalf("a block followed by more text went out %d times", n)
	}
	items := x.items()
	if last := items[len(items)-1]; last.Injected == nil || last.Injected.Title != "directive_error" {
		t.Fatalf("last = %+v", last)
	}
	if got := items[1].Text; got != "好。" {
		t.Fatalf("reply = %q", got)
	}
}

// What the front could not keep whole or read is refused before it is taken: nothing is stored and the hub may
// let the owner try again.
func TestTeamSendRefusesWhatItCannotKeep(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	front := x.front().ID
	for name, params := range map[string]map[string]any{
		"long":    {"session_id": front, "text": strings.Repeat("<", 20000), "client_msg_id": "c1"},
		"picture": {"session_id": front, "text": "look", "images": []map[string]any{{"mime": "image/png", "data": "AA=="}}, "client_msg_id": "c2"},
	} {
		_, handled, err := x.call("session.send", params)
		var re *rpc.Error
		if !handled || !errors.As(err, &re) || !strings.Contains(string(re.Data), `"delivered":"none"`) {
			t.Fatalf("%s: handled=%v err=%v", name, handled, err)
		}
	}
	if n := len(x.items()); n != 0 {
		t.Fatalf("%d items kept", n)
	}
	// A long message that fits a row whole is taken whole.
	text := strings.Repeat("长", 15000)
	x.model.script("收到。")
	x.send(text, "c3")
	x.settle()
	if got := x.items()[0]; got.Text != text || got.FullSize != 0 {
		t.Fatalf("kept %d bytes, full_size %d", len(got.Text), got.FullSize)
	}
}

// A message that arrives while a turn runs is answered by the next turn, after the running turn's answer.
func TestTeamLateMessageIsAnswered(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.gate = make(chan struct{})
	x.model.script("first answer", "second answer")
	x.send("first", "c1")
	deadline := time.Now().Add(2 * time.Second)
	for len(x.model.calls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	x.send("second", "c2") // stored before the first answer
	x.model.mu.Lock()
	gate := x.model.gate
	x.model.gate = nil
	x.model.mu.Unlock()
	close(gate)
	x.settle()
	calls := x.model.calls()
	if len(calls) != 2 {
		t.Fatalf("%d turns", len(calls))
	}
	msgs := calls[1].Messages
	if last := msgs[len(msgs)-1]; last.Role != ai.RoleUser || last.Content != "second" || msgs[len(msgs)-2].Content != "first answer" {
		t.Fatalf("second turn read %+v", msgs)
	}
	items := x.items()
	if last := items[len(items)-1]; last.Text != "second answer" {
		t.Fatalf("last = %+v", last)
	}
}

// Reports that wait while the mode goes back to single agent never start a front turn.
func TestTeamReportAfterSwitchBackWakesNothing(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.f.setItems(proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "done"})
	x.s.teamTurnSettled(context.Background(), "server", "conv1")
	if _, err := x.s.setMainMode(context.Background(), mainModeRequest{Mode: mainModeSingle}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * teamWakeDelay)
	x.settle()
	if n := len(x.model.calls()); n != 0 {
		t.Fatalf("%d front turns after switching back", n)
	}
}

// A delegation settles when its conversation reports back, so the front's state stops listing it.
func TestTeamReportSettlesDelegation(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script("好。"+control(`{"id":"d1","op":"delegate","route":"main","brief":"look"}`), "查完了。")
	x.send("q", "c1")
	x.settle()
	once := teamOnceID(x.front().ID, 1, "d1")
	delegated := x.sentTo("conv1", 1)
	if len(delegated) != 1 {
		t.Fatalf("delegated %q", delegated)
	}
	// A turn that did not read the delegation (a supervision wake-up) settles nothing.
	x.model.script("嗯。")
	x.f.setItems(proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Text: "supervision"}, proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "checked tasks"})
	x.s.teamTurnSettled(context.Background(), "server", "conv1")
	if d := x.st.directive(once); d.State != "dispatched" {
		t.Fatalf("a turn that did not read it settled it: %s", d.State)
	}
	time.Sleep(3 * teamWakeDelay)
	x.settle()
	x.f.setItems(proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, Text: delegated[0]}, proto.Item{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "looked"})
	x.s.teamTurnSettled(context.Background(), "server", "conv1")
	time.Sleep(3 * teamWakeDelay)
	x.settle()
	if d := x.st.directive(once); d.State != "settled" {
		t.Fatalf("directive = %s", d.State)
	}
	if second := x.model.calls()[len(x.model.calls())-1]; strings.Contains(second.System, "Directives still in progress") || strings.Contains(second.System, "未完成的委派") {
		t.Fatal("a settled delegation is still listed as in progress")
	}
}

// After a restart a question card from before is told lost once; one recorded but never shown is shown now and
// stays open.
func TestTeamRecoverQuestions(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	ctx := context.Background()
	front := x.front()
	ask := func(seq int, state string) string {
		payload, _ := json.Marshal(map[string]any{"id": "q1", "op": "ask_user", "question": fmt.Sprintf("question %d", seq)})
		once := teamOnceID(front.ID, seq, "q1")
		if _, _, err := x.st.ProposeTeamDirective(ctx, db.TeamDirective{Conversation: front.ID, TurnSeq: seq, DirectiveID: "q1", Op: "ask_user",
			Payload: payload, OnceID: once}); err != nil {
			t.Fatal(err)
		}
		if state != "proposed" {
			for _, to := range []string{"dispatching", "dispatched"} {
				_ = x.st.MoveTeamDirective(ctx, once, db.TeamDirectiveUpdate{From: []string{"proposed", "dispatching"}, To: to})
			}
		}
		return once
	}
	old := ask(1, "dispatched")
	fresh := ask(2, "proposed")
	if done, _ := x.s.teamRecover(ctx, true); !done {
		t.Fatal("recovery did not finish")
	}
	if d := x.st.directive(old); d.State != "failed" {
		t.Fatalf("old question = %s", d.State)
	}
	if d := x.st.directive(fresh); d.State != "dispatched" {
		t.Fatalf("question shown after the restart = %s", d.State)
	}
	x.s.teamRecover(ctx, false)
	if d := x.st.directive(fresh); d.State != "dispatched" {
		t.Fatalf("a later pass closed the new card: %s", d.State)
	}
	if n := x.answerCards(func(string, []proto.QuestionOption) proto.Resolution { return proto.Resolution{Cancel: true} }); n != 1 {
		t.Fatalf("%d cards open", n)
	}
	x.settle()
	if d := x.st.directive(fresh); d.State != "failed" {
		t.Fatalf("a dismissed question = %s", d.State)
	}
}

// A turn this process runs is not taken for one a restart cut off.
func TestTeamRecoverLeavesOwnTurn(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	ctx := context.Background()
	front := x.front()
	if _, err := x.st.BeginTeamTurn(ctx, front.ID, teamTriggerUser, false); err != nil {
		t.Fatal(err)
	}
	x.s.teamHold(front.ID, true)
	x.s.teamRecover(ctx, true)
	if c := x.front(); c.TurnState != "running" {
		t.Fatal("this process's own turn was ended")
	}
	x.s.teamHold(front.ID, false)
}

// The new-execution-conversation path (harness policy "default"): a writable one waits for the owner, and the work
// reaches the new conversation once, as its first message.
func TestTeamNewLayerAsksThenStartsOnce(t *testing.T) {
	x := newTeamFixture(t)
	if _, err := x.s.setMainMode(context.Background(), mainModeRequest{Mode: mainModeTeam, Team: &teamSettings{HarnessPolicy: teamHarnessDefault}}); err != nil {
		t.Fatal(err)
	}
	x.model.script("好。" + control(`{"id":"d1","op":"delegate","route":"research/pools","brief":"Change the pool config.","intent":"write","project":"ghost"}`))
	x.send("q", "c1")
	once := teamOnceID(x.front().ID, 1, "d1")
	for deadline := time.Now().Add(3 * time.Second); x.st.directive(once).State != "awaiting_approval" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if d := x.st.directive(once); d.State != "awaiting_approval" {
		t.Fatalf("a writable new conversation started without the owner: %s", d.State)
	}
	x.f.mu.Lock()
	if len(x.f.sends) != 0 {
		t.Fatal("something was sent before approval")
	}
	x.f.mu.Unlock()
	if n := x.answerCards(func(q string, options []proto.QuestionOption) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{q: options[0].Label}}
	}); n != 1 {
		t.Fatalf("%d approval cards", n)
	}
	x.settle()
	x.settle()
	delivered := func() (n int) {
		x.f.mu.Lock()
		defer x.f.mu.Unlock()
		for _, a := range x.f.sends {
			if text, _ := a["text"].(string); strings.Contains(text, "Change the pool config.") {
				n++
			}
		}
		return n
	}
	if n := delivered(); n != 1 {
		t.Fatalf("the work reached the new conversation %d times", n)
	}
	if d := x.st.directive(once); d.State != "dispatched" || d.ResolvedSession == "" {
		t.Fatalf("directive = %+v", d)
	}
	x.s.relays.mu.Lock()
	queued := len(x.s.relays.st.Queue[x.st.directive(once).ResolvedSession])
	x.s.relays.mu.Unlock()
	if queued != 0 {
		t.Fatal("the new conversation's work was also relayed")
	}
}

// Every card the front raises is the owner's own: no supervisor or reviewing model may answer it.
func TestTeamCardsAreOwnerOnly(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script("问一下。"+control(`{"id":"q1","op":"ask_user","question":"Which pool?","options":["A","B"]}`), "好的，用 A。")
	x.send("q", "c1")
	var ix proto.Interaction
	for deadline := time.Now().Add(3 * time.Second); ix.ID == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		x.s.questions.mu.Lock()
		for _, q := range x.s.questions.m {
			ix = q.ix
		}
		x.s.questions.mu.Unlock()
	}
	if ix.ID == "" || !ix.DecisionClass.Valid() || x.s.internalCard(ix) {
		t.Fatalf("card = %+v, internal = %v", ix, x.s.internalCard(ix))
	}
	x.answerCards(func(q string, _ []proto.QuestionOption) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{q: "A"}}
	})
	x.settle()
	items := x.items()
	if last := items[len(items)-1]; last.Text != "好的，用 A。" {
		t.Fatalf("last = %+v", last)
	}
}

// An answer too long to keep whole is never kept cut: the question fails and the owner is told.
func TestTeamLongAnswerIsNotCut(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	x.model.script("问一下。" + control(`{"id":"q1","op":"ask_user","question":"Details?"}`))
	x.send("q", "c1")
	x.answerCards(func(q string, _ []proto.QuestionOption) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{q: strings.Repeat("&", 12000)}}
	})
	x.settle()
	if d := x.st.directive(teamOnceID(x.front().ID, 1, "q1")); d.State != "failed" {
		t.Fatalf("directive = %s", d.State)
	}
	items := x.items()
	if last := items[len(items)-1]; last.Injected == nil || last.Injected.Title != "answer_too_long" {
		t.Fatalf("last = %+v", last)
	}
	for _, it := range items {
		if it.FullSize > 0 {
			t.Fatalf("a cut item was kept: %+v", it)
		}
	}
}

// A turn the database says is taken waits and tries again later: no spin, and it runs once the turn is free.
func TestTeamBusyTurnWaits(t *testing.T) {
	x := newTeamFixture(t)
	x.teamOn()
	old := teamBusyRetry
	teamBusyRetry = 50 * time.Millisecond
	t.Cleanup(func() { teamBusyRetry = old })
	front := x.front()
	if _, err := x.st.BeginTeamTurn(context.Background(), front.ID, teamTriggerUser, false); err != nil { // a cut-off turn
		t.Fatal(err)
	}
	x.model.script("在。")
	x.send("q", "c1")
	time.Sleep(120 * time.Millisecond)
	if n := len(x.model.calls()); n != 0 {
		t.Fatalf("%d calls while the turn was taken", n)
	}
	if done, _ := x.s.teamRecover(context.Background(), true); !done {
		t.Fatal("recovery did not finish")
	}
	for deadline := time.Now().Add(3 * time.Second); len(x.model.calls()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	x.settle()
	items := x.items()
	if last := items[len(items)-1]; last.Text != "在。" {
		t.Fatalf("items = %+v", items)
	}
}

// A second new conversation under a route name keeps the first one's route (its reports still come back).
func TestTeamNewLayerKeepsSameNameRoute(t *testing.T) {
	x := newTeamFixture(t)
	if _, err := x.s.setMainMode(context.Background(), mainModeRequest{Mode: mainModeTeam, Team: &teamSettings{HarnessPolicy: teamHarnessDefault}}); err != nil {
		t.Fatal(err)
	}
	front := x.front()
	if _, err := x.st.EnsureTeamRoute(context.Background(), db.TeamRoute{ID: "old", Conversation: front.ID, RouteKey: "research/pools", Kind: "pinned",
		ExecMachine: "server", ExecSession: "old-session", Harness: json.RawMessage(`{"readonly":true}`), State: "busy"}); err != nil {
		t.Fatal(err)
	}
	x.model.script("好。" + control(`{"id":"d1","op":"delegate","route":"research/pools","reuse":"new","brief":"Look again.","intent":"readonly"}`))
	x.send("q", "c1")
	x.settle()
	routes, _ := x.st.TeamRoutes(context.Background(), front.ID)
	var keys []string
	for _, r := range routes {
		keys = append(keys, r.RouteKey+"="+r.ExecSession)
	}
	if len(routes) != 3 || !slices.Contains(keys, "research/pools=old-session") {
		t.Fatalf("routes = %q", keys)
	}
	d := x.st.directive(teamOnceID(front.ID, 1, "d1"))
	if d.State != "dispatched" || d.ResolvedSession == "old-session" || !strings.Contains(string(d.Decision), `"approval":"auto"`) {
		t.Fatalf("directive = %+v (%s)", d, d.Decision)
	}
}
