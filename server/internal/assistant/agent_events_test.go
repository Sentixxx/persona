package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// eventStore is memStore with agent_events kept in memory, as the database keeps them (db/agent_events.go).
type eventStore struct {
	*memStore
	emu  sync.Mutex
	rows []db.AgentEvent
}

func (e *eventStore) PutAgentEvent(_ context.Context, ev db.AgentEvent) (db.AgentEvent, bool, error) {
	e.emu.Lock()
	defer e.emu.Unlock()
	if ev.IdemKey != "" {
		for _, r := range e.rows {
			if r.Machine == ev.Machine && r.Session == ev.Session && r.IdemKey == ev.IdemKey {
				return r, false, nil
			}
		}
	}
	e.rows = append(e.rows, ev)
	return ev, true, nil
}

func (e *eventStore) AgentEventByID(_ context.Context, id string) (db.AgentEvent, error) {
	e.emu.Lock()
	defer e.emu.Unlock()
	for _, r := range e.rows {
		if r.ID == id {
			return r, nil
		}
	}
	return db.AgentEvent{}, db.ErrAgentEventNotFound
}

func (e *eventStore) WaitingAgentEvents(_ context.Context, machine, session string, limit int) ([]db.AgentEvent, error) {
	e.emu.Lock()
	defer e.emu.Unlock()
	var out []db.AgentEvent
	for _, r := range e.rows {
		if r.Machine == machine && r.Session == session && r.Queued && r.DeliveredAt == nil {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b db.AgentEvent) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (e *eventStore) AgentEventTargets(context.Context) ([]db.AgentEventTarget, error) {
	e.emu.Lock()
	defer e.emu.Unlock()
	var out []db.AgentEventTarget
	for _, r := range e.rows {
		if r.Queued && r.DeliveredAt == nil {
			out = append(out, db.AgentEventTarget{Machine: r.Machine, Session: r.Session, Oldest: r.CreatedAt})
		}
	}
	return out, nil
}

func (e *eventStore) MarkAgentEventsDelivered(_ context.Context, ids []string, at time.Time) error {
	e.emu.Lock()
	defer e.emu.Unlock()
	for i := range e.rows {
		if slices.Contains(ids, e.rows[i].ID) && e.rows[i].DeliveredAt == nil {
			e.rows[i].DeliveredAt = &at
		}
	}
	return nil
}

func (e *eventStore) DropAgentEvents(_ context.Context, machine, session string, at time.Time) (int64, error) {
	e.emu.Lock()
	defer e.emu.Unlock()
	var n int64
	for i, r := range e.rows {
		if r.Machine == machine && r.Session == session && r.Queued && r.DeliveredAt == nil {
			e.rows[i].DeliveredAt = &at
			n++
		}
	}
	return n, nil
}

func (e *eventStore) PruneAgentEvents(context.Context, time.Time) (int64, error) { return 0, nil }

func (e *eventStore) waiting() int {
	e.emu.Lock()
	defer e.emu.Unlock()
	n := 0
	for _, r := range e.rows {
		if r.Queued && r.DeliveredAt == nil {
			n++
		}
	}
	return n
}

func newEventService(t *testing.T) (*Service, *fakeHub, *eventStore) {
	t.Helper()
	f := newFakeHub()
	f.setLocale("en")
	f.setSessions("m1", proto.Session{MachineID: "m1", SessionID: "lead", Title: "Lead", Agent: "claude"},
		proto.Session{MachineID: "m1", SessionID: "gone", Title: "Gone", Agent: "claude"})
	st := &eventStore{memStore: &memStore{}}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	return s, f, st
}

var pointerID = regexp.MustCompile(`show_event (ev_[0-9a-f]+)\]`)

// agentTexts are the texts agent event delivery sent (session.send_once), in order.
func (f *fakeHub) agentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.sentOnce {
		if id, _ := p["client_msg_id"].(string); strings.HasPrefix(id, "agent-event") {
			text, _ := p["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

func TestSpillAgentTextRoundTripsThroughShowEvent(t *testing.T) {
	s, _, _ := newEventService(t)
	ctx := context.Background()
	body := strings.Repeat("The worker ran the suite and found this. ", 60)
	tail := "Report back with report_to_supervisor."
	text := s.spillAgentText(ctx, "m1", "s1", agentevent.SourceChildReport, "", body, tail, 700)
	if !strings.HasSuffix(text, "\n\n"+tail) || len([]rune(text)) > 700 {
		t.Fatalf("spilled text: %d runes, tail kept %v", len([]rune(text)), strings.HasSuffix(text, tail))
	}
	m := pointerID.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no pointer in %q", text)
	}
	args, _ := json.Marshal(map[string]string{"id": m[1]})
	full, err := s.toolShowEvent(ctx, "m1", "s1", args)
	if err != nil || full != body+"\n\n"+tail {
		t.Fatalf("show_event: %v, round trip %v", err, full == body+"\n\n"+tail)
	}
	if _, err := s.toolShowEvent(ctx, "m1", "other", args); err == nil || !strings.Contains(err.Error(), "no event") {
		t.Fatalf("another session read the event: %v", err)
	}
	if got := s.spillAgentText(ctx, "m1", "s1", agentevent.SourceChildReport, "", "short", tail, 700); got != "short\n\n"+tail {
		t.Fatalf("a short event changed: %q", got)
	}
}

func TestSpillWithoutAnEventStoreSendsTheWholeText(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	body := strings.Repeat("x", 3000)
	if got := s.spillAgentText(context.Background(), "m1", "s1", agentevent.SourceChildReport, "", body, "", 700); got != body {
		t.Fatal("cut with nowhere to keep the full text")
	}
}

func TestInitialBriefSpillsAtTheBriefLimit(t *testing.T) {
	s, _, _ := newEventService(t)
	ctx := context.Background()
	short := strings.Repeat("brief ", 900) // 5400 runes: within 6000
	if got := s.withCloseoutBrief(ctx, "server", short, false); got != short {
		t.Fatal("a brief within the limit changed")
	}
	long := strings.Repeat("brief ", 2000)
	got := s.withCloseoutBrief(ctx, "server", long, false)
	m := pointerID.FindStringSubmatch(got)
	if m == nil || len([]rune(got)) > agentevent.DefaultBriefRunes {
		t.Fatalf("long brief: %d runes, pointer %v", len([]rune(got)), m != nil)
	}
	// A brief has no session yet: any Agent holding the id reads it.
	args, _ := json.Marshal(map[string]string{"id": m[1]})
	if full, err := s.toolShowEvent(ctx, "m9", "any", args); err != nil || full != long {
		t.Fatalf("brief read back: %v", err)
	}
}

func busy(_, _ string, oldest time.Duration) agentevent.Target { return agentevent.Busy(oldest) }
func idle(_, _ string, oldest time.Duration) agentevent.Target { return agentevent.Idle(oldest) }
func ended(string, string, time.Duration) agentevent.Target    { return agentevent.Gone() }

func TestQueuedEventsWaitForIdleAndGoAsOneBatch(t *testing.T) {
	s, f, st := newEventService(t)
	ctx := context.Background()
	for i, src := range []agentevent.Source{agentevent.SourceChildReport, agentevent.SourceTimer, agentevent.SourceInbox} {
		dup, err := s.deliverAgentEvent(ctx, agentEvent{Machine: "m1", Session: "lead", Source: src,
			Key: fmt.Sprintf("k%d", i), Body: fmt.Sprintf("event %d", i)})
		if err != nil || dup {
			t.Fatalf("deliver %d: dup=%v err=%v", i, dup, err)
		}
	}
	// The same key again is dropped, not queued twice.
	if dup, err := s.deliverAgentEvent(ctx, agentEvent{Machine: "m1", Session: "lead", Source: agentevent.SourceTimer,
		Key: "k1", Body: "event 1 again"}); err != nil || !dup {
		t.Fatalf("duplicate: dup=%v err=%v", dup, err)
	}
	if st.waiting() != 3 {
		t.Fatalf("waiting %d", st.waiting())
	}
	if more, err := s.flushAgentEventBatch(ctx, st, "m1", "lead", busy); err != nil || more {
		t.Fatalf("busy flush: more=%v err=%v", more, err)
	}
	if f.sent() != 0 || len(f.agentTexts()) != 0 {
		t.Fatal("a busy Agent got machine events")
	}
	if more, err := s.flushAgentEventBatch(ctx, st, "m1", "lead", idle); err != nil || more {
		t.Fatalf("idle flush: more=%v err=%v", more, err)
	}
	texts := f.agentTexts()
	if len(texts) != 1 {
		t.Fatalf("%d messages, want one batch", len(texts))
	}
	batch := texts[0]
	if !strings.Contains(batch, "3 new events") {
		t.Fatalf("header: %q", batch)
	}
	for i, src := range []string{"child_report", "timer", "inbox"} {
		if !strings.Contains(batch, " · "+src+" · ") || !strings.Contains(batch, fmt.Sprintf("event %d", i)) {
			t.Fatalf("event %d (%s) missing from %q", i, src, batch)
		}
	}
	if strings.Contains(batch, "again") {
		t.Fatal("the duplicate went out")
	}
	if st.waiting() != 0 {
		t.Fatal("delivered events still waiting")
	}
	// Nothing waits: another flush sends nothing.
	if _, err := s.flushAgentEventBatch(ctx, st, "m1", "lead", idle); err != nil || len(f.agentTexts()) != 1 {
		t.Fatal("an empty queue sent something")
	}
}

func TestBatchesAreCappedAndLongEventsSpilled(t *testing.T) {
	s, f, st := newEventService(t)
	ctx := context.Background()
	base := time.Now().UTC()
	for i := range 25 {
		body := fmt.Sprintf("event %02d", i)
		if i == 0 {
			body = strings.Repeat("long report ", 200)
		}
		st.rows = append(st.rows, db.AgentEvent{ID: fmt.Sprintf("ev_%024x", i), Machine: "m1", Session: "lead",
			Source: "child_report", IdemKey: fmt.Sprint(i), Body: body, CreatedAt: base.Add(time.Duration(i) * time.Second), Queued: true})
	}
	more, err := s.flushAgentEventBatch(ctx, st, "m1", "lead", idle)
	if err != nil || !more {
		t.Fatalf("first batch: more=%v err=%v", more, err)
	}
	first := f.agentTexts()[0]
	if !strings.Contains(first, "20 new events") || !strings.Contains(first, "More are waiting") ||
		!strings.Contains(first, "event 19") || strings.Contains(first, "event 20") {
		t.Fatalf("first batch: %q", first[:200])
	}
	if !strings.Contains(first, "show_event "+fmt.Sprintf("ev_%024x", 0)) || strings.Count(first, "long report") > 80 {
		t.Fatal("the long event was not spilled behind its own id")
	}
	if more, err = s.flushAgentEventBatch(ctx, st, "m1", "lead", idle); err != nil || more {
		t.Fatalf("second batch: more=%v err=%v", more, err)
	}
	if second := f.agentTexts()[1]; !strings.Contains(second, "5 new events") || !strings.Contains(second, "event 24") {
		t.Fatalf("second batch: %q", second)
	}
}

func TestEventsForAnEndedAgentAreDroppedNotSent(t *testing.T) {
	s, f, st := newEventService(t)
	ctx := context.Background()
	if _, err := s.deliverAgentEvent(ctx, agentEvent{Machine: "m1", Session: "gone", Source: agentevent.SourceTimer,
		Key: "k", Body: "tick"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.flushAgentEventBatch(ctx, st, "m1", "gone", ended); err != nil {
		t.Fatal(err)
	}
	if len(f.agentTexts()) != 0 || st.waiting() != 0 {
		t.Fatal("an ended Agent's events were sent or kept waiting")
	}
}

func TestNowEventsGoAtOnceAndOnlyOnce(t *testing.T) {
	s, f, st := newEventService(t)
	ctx := context.Background()
	ev := agentEvent{Machine: "m1", Session: "lead", Source: agentevent.SourceWatchdog, Key: "stall-nudge:x", Body: "nudge", Now: true}
	if _, err := s.deliverAgentEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if texts := f.agentTexts(); len(texts) != 1 || texts[0] != "nudge" {
		t.Fatalf("sent %q", texts)
	}
	if dup, err := s.deliverAgentEvent(ctx, ev); err != nil || !dup || len(f.agentTexts()) != 1 {
		t.Fatalf("second nudge of the same stretch: dup=%v err=%v", dup, err)
	}
	// A Now event whose send failed is not swallowed as a duplicate: the next attempt sends it, under the same id.
	failing := agentEvent{Machine: "m1", Session: "lead", Source: agentevent.SourceWatchdog, Key: "stall-nudge:y", Body: "nudge 2", Now: true}
	f.mu.Lock()
	f.failSendOnce = map[string]error{"m1/lead": errors.New("node away")}
	f.mu.Unlock()
	if _, err := s.deliverAgentEvent(ctx, failing); err == nil {
		t.Fatal("a failed send reported success")
	}
	f.mu.Lock()
	f.failSendOnce = nil
	f.mu.Unlock()
	if dup, err := s.deliverAgentEvent(ctx, failing); err != nil || dup {
		t.Fatalf("retry after a failed send: dup=%v err=%v", dup, err)
	}
	f.mu.Lock()
	last := f.sentOnce[len(f.sentOnce)-1]
	f.mu.Unlock()
	if texts := f.agentTexts(); len(texts) != 2 || texts[1] != "nudge 2" || !strings.HasPrefix(last["client_msg_id"].(string), "agent-event:ev_") {
		t.Fatalf("retried send: %q %v", texts, last["client_msg_id"])
	}
	if st.waiting() != 0 {
		t.Fatal("a Now event was queued")
	}
	if _, err := s.deliverAgentEvent(ctx, agentEvent{Machine: "m1", Session: "lead", Source: agentevent.Source{}, Key: "k", Body: "x"}); err == nil {
		t.Fatal("an unknown source was accepted")
	}
}

func TestRecoverRebuildsWaitingTargets(t *testing.T) {
	s, _, st := newEventService(t)
	st.rows = append(st.rows, db.AgentEvent{ID: "ev_000000000001", Machine: "m1", Session: "lead", Source: "timer",
		Body: "tick", CreatedAt: time.Now().UTC(), Queued: true})
	s.recoverAgentEvents(context.Background())
	s.agentDelivery.mu.Lock()
	defer s.agentDelivery.mu.Unlock()
	if !s.agentDelivery.waiting[[2]string{"m1", "lead"}] {
		t.Fatal("a restarted manager forgot the waiting target")
	}
}

func TestLeadStallNudgesThenTellsTheOwner(t *testing.T) {
	s, f, _ := newEventService(t)
	ctx := context.Background()
	lead := proto.Session{MachineID: "m1", SessionID: "lead", Title: "Lead", Agent: "claude"}
	task := Todo{ID: "todo_lead", Title: "Lead the work"}
	now := time.Now()
	g := superviseSignal{Todo: task.ID, Machine: "m1", Session: "lead", Kind: sigStalled, Key: "lead@1", Minutes: 25}
	s.stepLeadStall(ctx, task, lead, g, true, now)
	texts := f.agentTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "no progress for about 25 minutes") {
		t.Fatalf("nudge: %q", texts)
	}
	if len(f.pushed()) != 0 {
		t.Fatal("the owner was told at the first stall")
	}
	s.stepLeadStall(ctx, task, lead, g, true, now.Add(time.Minute)) // within the grace
	if len(f.pushed()) != 0 || len(f.agentTexts()) != 1 {
		t.Fatal("acted within the grace")
	}
	s.stepLeadStall(ctx, task, lead, superviseSignal{}, false, now.Add(5*time.Minute)) // it answered, no progress
	s.stepLeadStall(ctx, task, lead, g, true, now.Add(leadNudgeGrace))
	if p := f.pushed(); len(p) != 1 || !strings.Contains(p[0].Title, "stuck") {
		t.Fatalf("owner push: %+v", p)
	}
	if len(f.agentTexts()) != 1 {
		t.Fatal("nudged a second time instead of telling the owner")
	}
	s.stepLeadStall(ctx, task, lead, g, true, now.Add(2*leadNudgeGrace))
	if len(f.pushed()) != 1 {
		t.Fatal("told the owner twice")
	}
}

func TestAgentEventLimitSettingIsBounded(t *testing.T) {
	s, _, _ := newEventService(t)
	ctx := context.Background()
	set := s.agentEventLimitSetter(agentEventRunesKey)
	for _, bad := range []string{"10", "999999", `"x"`, "null"} {
		if _, err := set(ctx, json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	change, err := set(ctx, json.RawMessage("1500"))
	if err != nil || change.apply == nil {
		t.Fatalf("1500: %v", err)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.agentEventLimits(ctx).event; got != 1500 {
		t.Fatalf("limit %d", got)
	}
	v := 5
	if got := agentEventLimitsOf(Settings{AgentEventBatchMax: &v}).batch; got != 5 {
		t.Fatalf("batch %d", got)
	}
	huge := 1 << 20
	if got := agentEventLimitsOf(Settings{AgentBriefRunes: &huge}).brief; got != agentevent.MaxBriefRunes {
		t.Fatalf("a stored value out of bounds was not clamped: %d", got)
	}
}

func TestLeadStallRespectsTheSupervisionSwitch(t *testing.T) {
	s, f, _ := newEventService(t)
	ctx := context.Background()
	off := supervisionModeOff
	if _, err := s.updateSettings(ctx, func(v *Settings) error { v.AutoSupervisionMode = off; return nil }); err != nil {
		t.Fatal(err)
	}
	lead := proto.Session{MachineID: "m1", SessionID: "lead", Title: "Lead", Agent: "claude"}
	g := superviseSignal{Todo: "todo_lead", Machine: "m1", Session: "lead", Kind: sigStalled, Key: "lead@1", Minutes: 25}
	s.stepLeadStall(ctx, Todo{ID: "todo_lead"}, lead, g, true, time.Now())
	if len(f.agentTexts()) != 0 || len(f.pushed()) != 0 {
		t.Fatal("a stall was escalated with automatic supervision off")
	}
	if leadStallAllowed(off, g) || !leadStallAllowed(supervisionModeAll, g) {
		t.Fatal("leadStallAllowed")
	}
}

func TestLeadStallActsOnlyForAnActiveLeaderOfTheTask(t *testing.T) {
	s, _, _ := newEventService(t)
	c := proto.Session{MachineID: "m1", SessionID: "lead"}
	released := time.Now()
	active := Todo{ID: "t1", Agents: []TodoAgent{{MachineID: "m1", SessionID: "lead", Source: sourceLeader}}}
	gone := Todo{ID: "t1", Agents: []TodoAgent{{MachineID: "m1", SessionID: "lead", Source: sourceLeader, ReleasedAt: &released}}}
	worker := Todo{ID: "t1", Agents: []TodoAgent{{MachineID: "m1", SessionID: "lead", Source: sourceWorker}}}
	if !s.leadsTask(active, c) || s.leadsTask(gone, c) || s.leadsTask(worker, c) {
		t.Fatal("only an active leader row of this task leads it")
	}
	// The task is not open in this manager: a probe that finished after it closed acts on nothing.
	if s.leadStallStillDue(context.Background(), active, c, superviseSignal{Kind: sigStalled, Key: "lead@1"}) {
		t.Fatal("a stall of a task this manager no longer has was still due")
	}
}
