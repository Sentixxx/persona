package spaceorderadapt_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant/spaceorder/spaceorderadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var day = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func at(minute int) time.Time { return day.Add(time.Duration(minute) * time.Minute) }

// session is a row on machine in space with a view of phase and reason kind, updated at minute.
func session(machine, id, space string, phase agentviewwire.AgentPhase, kind agentviewwire.AgentReasonKind, minute int) proto.Session {
	s := proto.Session{MachineID: machine, SessionID: id, SpaceID: space, State: proto.StateIdle, UpdatedAt: at(minute)}
	s.SetView(&agentviewwire.AgentView{Phase: phase, Reason: &agentviewwire.AgentReason{Kind: kind}})
	return s
}

func with(s proto.Session, f func(*proto.Session)) proto.Session { f(&s); return s }

// noPins are the hub's pins when the owner pinned nothing.
var noPins = assistantwire.Pins{Spaces: []string{}, Sessions: []string{}}

func groups(spaces []assistantwire.FleetSpace) string {
	var out []string
	for _, s := range spaces {
		out = append(out, cmpOr(s.Group, "-"))
	}
	return strings.Join(out, " ")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// The order of one computer's spaces, read off each row's view, and keys that sort the same way byte by byte.
func TestFleetSpacesReadTheViews(t *testing.T) {
	const (
		needs  = agentviewwire.AgentPhaseNeedsYou
		work   = agentviewwire.AgentPhaseWorking
		done   = agentviewwire.AgentPhaseDone
		failed = agentviewwire.AgentPhaseError
		idle   = agentviewwire.AgentPhaseIdle
	)
	list := []proto.Session{
		session("mac", "s1", "seen", idle, agentviewwire.AgentReasonSeen, 90),
		session("mac", "s2", "err", failed, agentviewwire.AgentReasonModel, 95),
		session("mac", "s3", "work", work, agentviewwire.AgentReasonTurn, 10),
		session("mac", "s4", "unread", done, agentviewwire.AgentReasonUnseen, 5),
		session("mac", "s5", "asks", done, agentviewwire.AgentReasonAsks, 80), // seen: with the others
		with(session("mac", "s6", "asked", done, agentviewwire.AgentReasonAsks, 4), func(s *proto.Session) {
			s.View().Reason.Unseen = true // not seen: unseen
		}),
		session("mac", "s7", "needs", needs, agentviewwire.AgentReasonCards, 1),
		with(session("mac", "s8", "wait", work, agentviewwire.AgentReasonBackground, 99), func(s *proto.Session) {
			s.View().Reason.Waiting = true // only waits in the background: with the others, by its state_since
			s.StateSince = at(2)
		}),
		session("mac", "s9", "", idle, agentviewwire.AgentReasonHostUnknown, 99),
	}
	got := spaceorderadapt.FleetSpaces("mac", list, noPins)
	if want := "needs unread asked work err seen asks wait -"; groups(got) != want {
		t.Fatalf("order %q, want %q", groups(got), want)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Key >= got[i].Key {
			t.Errorf("key %q does not sort ahead of %q", got[i-1].Key, got[i].Key)
		}
	}
	if want := fmt.Sprintf("00%020dmac/needs", ^uint64(0)-(uint64(at(1).UnixNano())^1<<63)); got[0].Key != want {
		t.Errorf("key %q, want %q", got[0].Key, want)
	}
	if !strings.HasSuffix(got[len(got)-1].Key, "mac/-") || got[len(got)-1].Group != "" {
		t.Errorf("no space: %+v", got[len(got)-1])
	}
}

// Muting changes nothing: a muted row's view keeps its phase and reason (only its rank moves), and the space goes by
// them as on the iPhone. A row folded under a running row of its computer speaks through it, a tab's worker does not
// fold, a stopped (offline) row is left out whatever its view says, and the rows the list does not show change nothing.
func TestFleetSpacesWhichRowsCount(t *testing.T) {
	muted := session("mac", "m", "muted", agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonUnseen, 1)
	muted.View().Rank = 39
	list := []proto.Session{
		muted,
		session("mac", "p", "plain", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 50),
		// A parent that runs, its subtask that needs nobody (folded) and its worker at work (a row).
		session("mac", "lead", "tab", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 2),
		with(session("mac", "sub", "plain", agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonUnseen, 60), func(s *proto.Session) {
			s.SetFold("lead", "", "", nil)
		}),
		with(session("mac", "worker", "tab", agentviewwire.AgentPhaseWorking, agentviewwire.AgentReasonTurn, 3), func(s *proto.Session) {
			s.SetFold("lead", proto.FoldedAsWorker, "", nil)
		}),
		// Folded under a parent that does not run: a row of its own.
		with(session("mac", "gone", "", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonNotRunning, 0), func(s *proto.Session) {
			s.State = proto.StateOffline
		}),
		with(session("mac", "orphan", "orphaned", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 4), func(s *proto.Session) {
			s.SetFold("gone", "", "", nil)
		}),
		// Stopped with a card: left out.
		with(session("mac", "stopped", "stopped", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 70), func(s *proto.Session) {
			s.State = proto.StateOffline
		}),
		with(session("mac", "chat", "chat", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 70), func(s *proto.Session) {
			s.Assistant = true
		}),
		with(session("mac", "old", "archived", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 70), func(s *proto.Session) {
			s.Archived = true
		}),
		with(session("mac", "hidden", "hidden", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 70), func(s *proto.Session) {
			s.SetHiddenByDirectory(true)
		}),
		// No view, no session id: left out.
		{MachineID: "mac", SessionID: "noview", SpaceID: "noview", State: proto.StateWorking, UpdatedAt: at(70)},
		with(session("mac", "", "noid", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 70), func(*proto.Session) {}),
	}
	if got, want := groups(spaceorderadapt.FleetSpaces("mac", list, noPins)), "orphaned muted tab plain"; got != want {
		t.Fatalf("order %q, want %q", got, want)
	}
	// A workspace stands in for a missing space id, as the list's group filter has it.
	ws := with(session("mac", "w", "", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 1), func(s *proto.Session) {
		s.WorkspaceID = "ws-1"
	})
	if got := spaceorderadapt.FleetSpaces("mac", []proto.Session{ws}, noPins); len(got) != 1 || got[0].Group != "ws-1" {
		t.Errorf("workspace group: %+v", got)
	}
	if got := spaceorderadapt.FleetSpaces("", list, noPins); got != nil {
		t.Errorf("no machine: %+v", got)
	}
	if got := spaceorderadapt.FleetSpaces("mac", nil, noPins); got != nil {
		t.Errorf("no rows: %+v", got)
	}
	// A time the kit cannot hold is unknown, not a crash (the wire's decoding lets it through).
	odd := with(session("mac", "x", "odd", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 0), func(s *proto.Session) {
		s.UpdatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	})
	if got := spaceorderadapt.FleetSpaces("mac", []proto.Session{odd, list[1]}, noPins); groups(got) != "plain odd" {
		t.Errorf("an odd time: %q", groups(got))
	}
	// One Orders for list after list orders each as new arrays would: nothing of a list, its folds included, is left
	// for the next.
	var o spaceorderadapt.Orders
	somePins := assistantwire.Pins{Sessions: []string{"mac/m", "pc/p"}}
	for i, l := range [][]proto.Session{list, {odd, list[1]}, list[2:5], nil, list, {list[4]}, list} {
		pins := noPins
		if i%2 == 0 {
			pins = somePins
		}
		if got, want := o.FleetSpaces("mac", l, pins), spaceorderadapt.FleetSpaces("mac", l, pins); !slices.Equal(got, want) {
			t.Errorf("reused arrays, list %d: %+v, want %+v", i, got, want)
		}
	}
}

// A session the hub's pins name ("<machine>/<session id>") counts for no space, as the iPhone builds its spaces from
// the unpinned rows (AgentListProjection's result.unpinned): pinned, the session that needs you does not lift its
// space; unpinned, it does. A pinned space keeps its place (the client draws it first), and another computer's pin
// changes nothing here.
func TestFleetSpacesLeavePinnedSessionsOut(t *testing.T) {
	list := []proto.Session{
		session("mac", "urgent", "w", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 1),
		session("mac", "quiet", "w", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 2),
		session("mac", "other", "v", agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, 5),
		session("mac", "solo", "solo", agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, 9),
	}
	for _, tc := range []struct {
		name string
		pins assistantwire.Pins
		want string
	}{
		{"none pinned", noPins, "solo w v"},
		{"the urgent one pinned", assistantwire.Pins{Sessions: []string{"mac/urgent", "mac/solo"}}, "v w"},
		{"a space pinned", assistantwire.Pins{Spaces: []string{"mac/v"}, Sessions: []string{}}, "solo w v"},
		{"another computer's", assistantwire.Pins{Sessions: []string{"pc/urgent", "mac/", "mac"}}, "solo w v"},
	} {
		if got := groups(spaceorderadapt.FleetSpaces("mac", list, tc.pins)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The hub's merge of every computer's spaces by key is the iPhone's SpaceGroup.build over every computer's rows at
// once, written out here as the Swift has it (AgentView.legacyState, Session.countedState and sortDate,
// AgentState.priority, the unpinned rows): random fleets and pins, ties in time included.
func TestKeysMergeAsTheIPhoneOrders(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 15))
	machines := []string{"a", "a-b", "mac", "pc"}
	spaces := []string{"", "w1", "w2", "-x", "Z"}
	views := []struct {
		phase   agentviewwire.AgentPhase
		kind    agentviewwire.AgentReasonKind
		waiting bool
		unseen  bool
	}{
		{agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonCards, false, false},
		{agentviewwire.AgentPhaseNeedsYou, agentviewwire.AgentReasonTerminalDialog, false, false},
		{agentviewwire.AgentPhaseWorking, agentviewwire.AgentReasonTurn, false, false},
		{agentviewwire.AgentPhaseWorking, agentviewwire.AgentReasonBackground, false, false},
		{agentviewwire.AgentPhaseWorking, agentviewwire.AgentReasonBackground, true, false},
		{agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonUnseen, false, false},
		{agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonAsks, false, true},
		{agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonAsks, false, false},
		{agentviewwire.AgentPhaseDone, agentviewwire.AgentReasonJustFinished, false, false},
		{agentviewwire.AgentPhaseError, agentviewwire.AgentReasonUsageLimit, false, false},
		{agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonSeen, false, false},
		{agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonHostUnknown, false, false},
		{agentviewwire.AgentPhaseIdle, agentviewwire.AgentReasonNotRunning, false, false},
		{"paused", "", false, false}, // a phase from a newer manager
	}
	for round := range 300 {
		byMachine := map[string][]proto.Session{}
		var all []proto.Session
		pins := assistantwire.Pins{Spaces: []string{}, Sessions: []string{}}
		for n := range 1 + r.IntN(14) {
			m := machines[r.IntN(len(machines))]
			v := views[r.IntN(len(views))]
			s := proto.Session{MachineID: m, SessionID: fmt.Sprintf("s%d", n), SpaceID: spaces[r.IntN(len(spaces))],
				State: proto.StateIdle, UpdatedAt: at(r.IntN(4))}
			if r.IntN(5) == 0 {
				s.UpdatedAt = time.Time{}
			}
			if r.IntN(2) == 0 {
				s.StateSince = at(r.IntN(4))
			}
			if r.IntN(6) == 0 {
				s.State = proto.StateOffline
			}
			if r.IntN(4) == 0 {
				s.SetFold("", "", "", &proto.SessionChildren{Total: 1, Working: r.IntN(2), NeedsYou: r.IntN(2)})
			}
			s.SetView(&agentviewwire.AgentView{Phase: v.phase, Reason: &agentviewwire.AgentReason{Kind: v.kind, Waiting: v.waiting, Unseen: v.unseen}})
			byMachine[m] = append(byMachine[m], s)
			all = append(all, s)
			if r.IntN(5) == 0 {
				pins.Sessions = append(pins.Sessions, m+"/"+s.SessionID)
			}
			if r.IntN(5) == 0 {
				pins.Spaces = append(pins.Spaces, m+"/"+s.SpaceID)
			}
		}
		var merged []assistantwire.FleetSpace
		var owner []string
		for _, m := range machines {
			for _, sp := range spaceorderadapt.FleetSpaces(m, byMachine[m], pins) {
				merged = append(merged, sp)
				owner = append(owner, m+"/"+cmpOr(sp.Group, "-"))
			}
		}
		idx := make([]int, len(merged))
		for i := range idx {
			idx[i] = i
		}
		slices.SortFunc(idx, func(a, b int) int { return strings.Compare(merged[a].Key, merged[b].Key) })
		var got []string
		for _, i := range idx {
			got = append(got, owner[i])
		}
		if want := iphoneOrder(all, pins); !slices.Equal(got, want) {
			t.Fatalf("round %d:\n got %v\nwant %v", round, got, want)
		}
	}
}

// iphoneOrder is SpaceGroup.build(result.unpinned, byProject: true) (apple/Persona/Views/Chats/ChatsView.swift,
// AgentListProjection.swift) over rows of their own: the ids of the spaces in order. Pinned spaces change nothing.
func iphoneOrder(rows []proto.Session, pins assistantwire.Pins) []string {
	type group struct {
		id       string
		priority int
		sortDate time.Time
	}
	var order []*group
	byID := map[string]*group{}
	for i := range rows {
		s := &rows[i]
		if s.State == proto.StateOffline { // s.state.isLive
			continue
		}
		if slices.Contains(pins.Sessions, s.MachineID+"/"+s.SessionID) { // result.unpinned
			continue
		}
		id := s.MachineID + "/" + cmpOr(s.SpaceID, "-")
		g := byID[id]
		if g == nil {
			g = &group{id: id, priority: 99}
			byID[id] = g
			order = append(order, g)
		}
		g.priority = min(g.priority, priority(countedState(s)))
		if d := sortDate(s); d.After(g.sortDate) {
			g.sortDate = d
		}
	}
	slices.SortFunc(order, func(a, b *group) int {
		if a.priority != b.priority {
			return a.priority - b.priority
		}
		if !a.sortDate.Equal(b.sortDate) {
			return b.sortDate.Compare(a.sortDate)
		}
		return strings.Compare(a.id, b.id)
	})
	out := make([]string, 0, len(order))
	for _, g := range order {
		out = append(out, g.id)
	}
	return out
}

// countedState is Session.countedState: waitsInBackground ? .idle : agentView.legacyState.
func countedState(s *proto.Session) string {
	v := s.View()
	r := agentviewwire.AgentReason{}
	if v.Reason != nil {
		r = *v.Reason
	}
	c := s.Children()
	if r.Kind == agentviewwire.AgentReasonBackground && r.Waiting && c.Working == 0 && c.NeedsYou == 0 {
		return "idle"
	}
	switch v.Phase { // AgentView.legacyState
	case agentviewwire.AgentPhaseNeedsYou:
		return "needs_you"
	case agentviewwire.AgentPhaseWorking:
		return "working"
	case agentviewwire.AgentPhaseDone:
		if r.Kind == agentviewwire.AgentReasonUnseen || r.Kind == agentviewwire.AgentReasonAsks && r.Unseen {
			return "unread"
		}
		return "idle"
	case agentviewwire.AgentPhaseError:
		return "idle"
	case agentviewwire.AgentPhaseIdle:
		switch r.Kind {
		case agentviewwire.AgentReasonNotRunning:
			return "offline"
		case agentviewwire.AgentReasonHostUnknown:
			return "unknown"
		}
		return "idle"
	}
	return "unknown"
}

// priority is AgentState.priority.
func priority(state string) int {
	return map[string]int{"needs_you": 0, "unread": 1, "working": 2, "idle": 3, "unknown": 4, "offline": 5}[state]
}

// sortDate is Session.sortDate: a working one's state_since, else updated_at, else the distant past.
func sortDate(s *proto.Session) time.Time {
	if s.View().Phase == agentviewwire.AgentPhaseWorking && !s.StateSince.IsZero() {
		return s.StateSince
	}
	return s.UpdatedAt
}
