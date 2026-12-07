package availability

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSummarizeAvailability(t *testing.T) {
	day := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	ev := func(at time.Time, session, kind string, detail map[string]any) db.WorkEvent {
		b, _ := json.Marshal(detail) // as the store returns them
		var d map[string]any
		_ = json.Unmarshal(b, &d)
		return db.WorkEvent{At: at, MachineID: "server", SessionID: session, Kind: kind, Detail: d}
	}
	events := []db.WorkEvent{
		ev(day, "main", ReplyWaitEvent, map[string]any{"state": WaitIdle, "wait": 2.0, "main": true, "open_tasks": 3}),
		ev(day, "main", ReplyWaitEvent, map[string]any{"state": WaitIdle, "wait": 4.0, "main": true, "open_tasks": 12}),
		ev(day, "main", ReplyWaitEvent, map[string]any{"state": WaitBackground, "wait": 90.0, "main": true}),
		ev(day.Add(24*time.Hour), "main", ReplyWaitEvent, map[string]any{"state": WaitIdle, "wait": 1800.0, "main": true, "unanswered": true}),
		ev(day, "side", ReplyWaitEvent, map[string]any{"state": WaitOwnerRound, "wait": 7.0, "main": false}),
		ev(day, "main", RoundEvent, map[string]any{"source": RoundOwner, "seconds": 30.0, "main": true}),
		ev(day, "main", RoundEvent, map[string]any{"source": proto.SourceSupervision, "seconds": 60.0, "main": true}),
		ev(day, "main", RoundEvent, map[string]any{"source": proto.SourceSupervision, "seconds": 30.0, "main": true}),
		ev(day, "main", RoundEvent, map[string]any{"source": RoundOther, "seconds": 600.0, "main": true}),
		ev(day, "side", RoundEvent, map[string]any{"source": RoundOwner, "seconds": 5.0, "main": false}),
		ev(day, "main", QueueWaitEvent, map[string]any{"kind": proto.SourceSupervision, "wait": 600.0, "depth": 3, "main": true}),
		ev(day, "side", QueueWaitEvent, map[string]any{"kind": proto.SourceSupervision, "wait": 900.0, "depth": 4, "main": false}),
		ev(day, "main", QueueWaitEvent, map[string]any{"kind": roundNotice, "wait": 20.0, "depth": 1, "main": true}),
	}
	got := SummarizeAvailability(48, day.Add(-time.Hour), events, time.UTC, nil, []QueuedNow{{Conversation: "main", Main: true, Depth: 1, OldestSeconds: 5}})
	if w := got.ReplyWait.Main[WaitIdle]; w.N != 3 || w.Median != 4 || w.P90 != 1800 || w.Unanswered != 1 {
		t.Fatalf("main idle %+v", w)
	}
	if w := got.ReplyWait.Main[WaitBackground]; w.N != 1 || w.P90 != 90 {
		t.Fatalf("main background %+v", w)
	}
	if _, ok := got.ReplyWait.Main[WaitOwnerRound]; ok || got.ReplyWait.All[WaitOwnerRound].N != 1 {
		t.Fatalf("another conversation's wait: %+v", got.ReplyWait)
	}
	if d := got.ReplyWait.MainDays; len(d) != 2 || d[0].Day != "2026-03-03" || d[0].Unanswered != 1 || d[1].N != 3 || d[1].P90 != 90 ||
		d[0].OpenTasks != nil || d[1].OpenTasks == nil || *d[1].OpenTasks != 12 {
		t.Fatalf("main days %+v", d)
	}
	if len(got.BackgroundShare) != 2 {
		t.Fatalf("background share %+v", got.BackgroundShare)
	}
	main, side := got.BackgroundShare[0], got.BackgroundShare[1]
	if main.Conversation != "main" || !main.Main || main.Seconds[proto.SourceSupervision] != 90 || main.Rounds[proto.SourceSupervision] != 2 ||
		main.Rounds[RoundOwner] != 1 || main.Seconds[RoundOther] != 600 || main.BackgroundShare != 0.75 { // "other" is on neither side

		t.Fatalf("main rounds %+v", main)
	}
	if side.Conversation != "side" || side.Main || side.BackgroundShare != 0 {
		t.Fatalf("side rounds %+v", side)
	}
	if q := got.QueueWait.ByKind[proto.SourceSupervision]; q.N != 2 || q.MaxSeconds != 900 || q.MaxDepth != 4 {
		t.Fatalf("queue wait %+v", q)
	}
	if q := got.QueueWait.MainByKind[proto.SourceSupervision]; q.N != 1 || q.P90 != 600 || q.MaxSeconds != 600 || q.MaxDepth != 3 {
		t.Fatalf("the main conversation's queue wait %+v", q)
	}
	if len(got.QueueWait.QueuedNow) != 1 || got.QueueWait.ByKind[roundNotice].MaxDepth != 1 {
		t.Fatalf("queue %+v", got.QueueWait)
	}
	empty, err := json.Marshal(SummarizeAvailability(24, time.Time{}, nil, time.UTC, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"hours":24,"reply_wait":{"all":{},"main":{},"main_days":[]},"background_share":[],"queue_wait":{"by_kind":{},"main_by_kind":{},"queued_now":[]},"ask_outcome":{},"supervision":{"by_model":[],"days":[]}}`; string(empty) != want {
		t.Fatalf("no events:\n%s\nwant\n%s", empty, want)
	}
}

func TestSummarizeSupervision(t *testing.T) {
	const reviewRework = "rework"
	day := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	since := day.Add(-time.Hour)
	now := since.Add(48 * time.Hour)
	ev := func(at time.Time, session, kind string, detail map[string]any) db.WorkEvent {
		b, _ := json.Marshal(detail) // as the store returns them
		var d map[string]any
		_ = json.Unmarshal(b, &d)
		machine := "server"
		if kind != RoundEvent {
			machine, session = "", ""
		}
		return db.WorkEvent{At: at, MachineID: machine, SessionID: session, Kind: kind, Detail: d}
	}
	reviewed := func(at time.Time, by, role, todo, verdict string, rounds int, model, effort string) db.WorkEvent {
		return ev(at, "", TaskReviewedEvent, map[string]any{"todo": todo, "verdict": verdict, "round": rounds + 5, "rework_rounds": rounds,
			"conversation": by, "role": role, "model": model, "effort": effort})
	}
	round := func(at time.Time, session string, tokens int, model, effort string) db.WorkEvent {
		d := map[string]any{"source": proto.SourceSupervision, "seconds": 10.0, "main": false, "model": model, "effort": effort}
		if tokens > 0 {
			d["output_tokens"] = tokens
		}
		return ev(at, session, RoundEvent, d)
	}
	events := []db.WorkEvent{
		// Before the window: only what the first difference is taken from; its acceptance is not counted.
		round(since.Add(-2*time.Hour), "bg", 1000, "small", "medium"),
		reviewed(since.Add(-2*time.Hour), "bg", SupervisorBackground, "old", reviewAccepted, 0, "small", "medium"),
		round(day, "bg", 1500, "small", "medium"),
		reviewed(day, "bg", SupervisorBackground, "t1", reviewRework, 1, "small", "medium"),
		reviewed(day.Add(time.Minute), "bg", SupervisorBackground, "t1", reviewAccepted, 1, "small", "medium"),
		reviewed(day.Add(2*time.Minute), "bg", SupervisorBackground, "t2", reviewAccepted, 2, "small", "medium"),
		round(day.Add(3*time.Minute), "bg", 1800, "small", "medium"),
		// t1 is reopened, twice: its acceptance counts as reopened once. A reopen of a task nobody accepted counts nothing.
		ev(day.Add(time.Hour), "", todoReopenedEvent, map[string]any{"todo": "t1"}),
		ev(day.Add(2*time.Hour), "", todoReopenedEvent, map[string]any{"todo": "t1"}),
		ev(day.Add(2*time.Hour), "", todoReopenedEvent, map[string]any{"todo": "t9"}),
		// Accepted again after one more round: a second acceptance, charged that round alone (the event's own count,
		// not the ledger's running one).
		reviewed(day.Add(3*time.Hour), "bg", SupervisorBackground, "t1", reviewAccepted, 1, "small", "medium"),
		// A reopen more than a day after the acceptance is not held against it.
		reviewed(day.Add(4*time.Minute), "bg", SupervisorBackground, "t5", reviewAccepted, 0, "small", "medium"),
		ev(day.Add(30*time.Hour), "", todoReopenedEvent, map[string]any{"todo": "t5"}),
		// A task leader's agent: a row by its model, no day of its own.
		reviewed(day.Add(5*time.Minute), "lead-agent", SupervisorTaskLeader, "w1", reviewRework, 1, "top", "medium"),
		reviewed(day.Add(6*time.Minute), "lead-agent", SupervisorTaskLeader, "w1", reviewAccepted, 1, "top", "medium"),
		// The next day it runs a stronger model: a new transcript counts from zero, and a round with no count adds nothing.
		round(day.Add(24*time.Hour), "bg", 400, "big", "high"),
		round(day.Add(24*time.Hour+time.Minute), "bg", 0, "big", "high"),
		// Its acceptance is less than a day old at the read: not settled, and its reopen waits with it.
		reviewed(day.Add(24*time.Hour+2*time.Minute), "bg", SupervisorBackground, "t3", reviewAccepted, 0, "big", "high"),
		ev(day.Add(25*time.Hour), "", todoReopenedEvent, map[string]any{"todo": "t3"}),
		// The main conversation accepted one on a model its node did not name; a conversation that reviewed nothing has no row.
		round(day, "main", 5000, "", ""),
		round(day.Add(time.Minute), "main", 9000, "", ""),
		ev(day.Add(2*time.Minute), "", TaskReviewedEvent, map[string]any{"todo": "t4", "verdict": reviewAccepted, "round": 0, "rework_rounds": 0, "conversation": "main", "role": SupervisorMain}),
		round(day, "side", 100, "small", "medium"),
		round(day.Add(time.Minute), "side", 300, "small", "medium"),
	}
	slices.SortStableFunc(events, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) }) // oldest first, as the store gives them
	got := SummarizeSupervision(since, now, events, time.UTC)
	want := SupervisionStats{
		ByModel: []SupervisorModel{
			{Model: "small", Effort: "medium", Accepted: 4, Settled: 4, Reopened: 1, ReworkRounds: 4, ReworkRoundsPerTask: 1},
			{Model: "", Effort: "", Accepted: 1, Settled: 1},
			{Model: "big", Effort: "high", Accepted: 1},
			{Model: "top", Effort: "medium", Accepted: 1, Settled: 1, ReworkRounds: 1, ReworkRoundsPerTask: 1},
		},
		Days: []SupervisorDay{
			{Day: "2026-03-03", Conversation: "bg", Role: SupervisorBackground, Model: "big", Effort: "high", Accepted: 1, OutputTokens: 400},
			{Day: "2026-03-02", Conversation: "bg", Role: SupervisorBackground, Model: "small", Effort: "medium", Accepted: 4, OutputTokens: 800},
			{Day: "2026-03-02", Conversation: "main", Role: SupervisorMain, Accepted: 1, OutputTokens: 4000},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("supervision\n got %+v\nwant %+v", got, want)
	}
	if all := SummarizeAvailability(48, since, events, time.UTC, nil, nil); !reflect.DeepEqual(all.Supervision, want) {
		t.Fatalf("the availability read's supervision: %+v", all.Supervision)
	}
}
