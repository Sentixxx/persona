package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestTeamConversationTurnsAndRoutes(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	c, err := d.EnsureMainTeamConversation(ctx, TeamConversation{ID: "team-a", MachineID: "m1", Title: "Persona"})
	if err != nil || c == nil || c.ID != "team-a" || c.TurnState != "idle" || string(c.Policy) != "{}" {
		t.Fatalf("ensure = %+v, %v", c, err)
	}
	// A second creation keeps the first front.
	again, err := d.EnsureMainTeamConversation(ctx, TeamConversation{ID: "team-b", MachineID: "m1"})
	if err != nil || again.ID != "team-a" {
		t.Fatalf("second ensure = %+v, %v", again, err)
	}
	seq, err := d.BeginTeamTurn(ctx, "team-a", "user", false)
	if err != nil || seq != 1 {
		t.Fatalf("begin = %d, %v", seq, err)
	}
	if _, err := d.BeginTeamTurn(ctx, "team-a", "digest", true); !errors.Is(err, ErrTeamTurnBusy) {
		t.Fatalf("a second running turn = %v, want ErrTeamTurnBusy", err)
	}
	if cut, err := d.InterruptedTeamTurns(ctx, []string{"team-a"}); err != nil || len(cut) != 0 {
		t.Fatalf("a turn this process runs was ended: %v, %v", cut, err)
	}
	cut, err := d.InterruptedTeamTurns(ctx, nil)
	if err != nil || cut["team-a"] != 1 {
		t.Fatalf("interrupted = %v, %v", cut, err)
	}
	seq, err = d.BeginTeamTurn(ctx, "team-a", "digest", true)
	if err != nil || seq != 2 {
		t.Fatalf("begin after restart = %d, %v", seq, err)
	}
	if err := d.EndTeamTurn(ctx, "team-a", 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.TeamConversation(ctx, "team-a"); got.TurnState != "running" || got.AutoHops != 1 {
		t.Fatalf("ending a stale turn changed the running one: %+v", got)
	}
	if err := d.EndTeamTurn(ctx, "team-a", 2); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.TeamConversation(ctx, "team-a"); got.TurnState != "idle" {
		t.Fatalf("turn state = %q", got.TurnState)
	}
	if err := d.PutTeamSummary(ctx, "team-a", "newer", 10); err != nil {
		t.Fatal(err)
	}
	if err := d.PutTeamSummary(ctx, "team-a", "older", 4); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.TeamConversation(ctx, "team-a"); got.Summary != "newer" || got.SummaryThroughSeq != 10 {
		t.Fatalf("summary = %q through %d", got.Summary, got.SummaryThroughSeq)
	}

	r, err := d.EnsureTeamRoute(ctx, TeamRoute{ID: "r1", Conversation: "team-a", RouteKey: "main", Kind: "symbolic_main", ExecSession: "@main"})
	if err != nil || r.ID != "r1" || r.State != "idle" {
		t.Fatalf("route = %+v, %v", r, err)
	}
	r2, err := d.EnsureTeamRoute(ctx, TeamRoute{ID: "r2", Conversation: "team-a", RouteKey: "main", Kind: "symbolic_main"})
	if err != nil || r2.ID != "r1" {
		t.Fatalf("the same key made another route: %+v, %v", r2, err)
	}
	fresh, err := d.MarkTeamRouteDigested(ctx, "r1", "m1", "s1", 7)
	if err != nil || !fresh {
		t.Fatalf("first digest = %v, %v", fresh, err)
	}
	if fresh, _ = d.MarkTeamRouteDigested(ctx, "r1", "m1", "s1", 7); fresh {
		t.Fatal("the same reply was digested twice")
	}
	if fresh, _ = d.MarkTeamRouteDigested(ctx, "r1", "m1", "s2", 1); !fresh {
		t.Fatal("a new main conversation's first reply was skipped")
	}
	routes, err := d.TeamRoutes(ctx, "team-a")
	if err != nil || len(routes) != 1 || routes[0].LastDigestSession != "s2" {
		t.Fatalf("routes = %+v, %v", routes, err)
	}
	// A closed route frees its key for another route.
	if err := d.CloseTeamRoute(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if routes, _ := d.TeamRoutes(ctx, "team-a"); len(routes) != 0 {
		t.Fatalf("a closed route is listed: %+v", routes)
	}
	if r3, err := d.EnsureTeamRoute(ctx, TeamRoute{ID: "r3", Conversation: "team-a", RouteKey: "main", Kind: "symbolic_main"}); err != nil || r3.ID != "r3" {
		t.Fatalf("route after close = %+v, %v", r3, err)
	}
}

func TestTeamDirectiveLedger(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	if _, err := d.EnsureMainTeamConversation(ctx, TeamConversation{ID: "team-a", MachineID: "m1"}); err != nil {
		t.Fatal(err)
	}
	payload := json.RawMessage(`{"id":"d1","op":"delegate","route":"main","brief":"look"}`)
	kept, fresh, err := d.ProposeTeamDirective(ctx, TeamDirective{Conversation: "team-a", TurnSeq: 3, DirectiveID: "d1", Op: "delegate",
		Payload: payload, OnceID: "teamdir:team-a:3:d1"})
	if err != nil || !fresh || kept.State != "proposed" {
		t.Fatalf("propose = %+v, %v, %v", kept, fresh, err)
	}
	if _, fresh, _ = d.ProposeTeamDirective(ctx, TeamDirective{Conversation: "team-a", TurnSeq: 3, DirectiveID: "d1", Op: "delegate",
		Payload: payload, OnceID: "teamdir:team-a:3:d1"}); fresh {
		t.Fatal("the same directive was recorded twice")
	}
	if err := d.MoveTeamDirective(ctx, "teamdir:team-a:3:d1", TeamDirectiveUpdate{From: []string{"proposed"}, To: "dispatching",
		Decision: json.RawMessage(`{"kind":"reuse"}`), RouteID: "r1", ResolvedMachine: "m1", ResolvedSession: "s1"}); err != nil {
		t.Fatal(err)
	}
	open, err := d.OpenTeamDirectives(ctx)
	if err != nil || len(open) != 1 || open[0].State != "dispatching" || open[0].ResolvedSession != "s1" || string(open[0].Decision) != `{"kind": "reuse"}` {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if err := d.MoveTeamDirective(ctx, "teamdir:team-a:3:d1", TeamDirectiveUpdate{From: []string{"proposed"}, To: "dispatching"}); !errors.Is(err, ErrTeamDirectiveState) {
		t.Fatalf("a move from the wrong state = %v", err)
	}
	if err := d.MoveTeamDirective(ctx, "teamdir:team-a:3:d1", TeamDirectiveUpdate{From: []string{"dispatching"}, To: "dispatched", Dispatched: true}); err != nil {
		t.Fatal(err)
	}
	if open, _ = d.OpenTeamDirectives(ctx); len(open) != 0 {
		t.Fatalf("a dispatched directive is still open: %+v", open)
	}
	list, err := d.TeamDirectivesOf(ctx, "team-a", 10)
	if err != nil || len(list) != 1 || list[0].DispatchedAt == nil || list[0].RouteID != "r1" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := d.SettleTeamDirectives(ctx, "team-a", "other"); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.TeamDirectivesOf(ctx, "team-a", 10); list[0].State != "dispatched" {
		t.Fatalf("another session's report settled it: %s", list[0].State)
	}
	if err := d.SettleTeamDirectives(ctx, "team-a", "s1"); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.TeamDirectivesOf(ctx, "team-a", 10); list[0].State != "settled" {
		t.Fatalf("state = %s", list[0].State)
	}
}
