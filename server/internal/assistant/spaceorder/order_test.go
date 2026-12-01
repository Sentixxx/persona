package spaceorder_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spaceorder"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// minute is the n-th minute of a fixed day: later minutes are more recent.
func minute(n int) instant.Instant {
	return instant.At(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute))
}

// in is one session's input, every part a real value unless a test changes it: a running row of its own, seen,
// updated at minute 0.
type in struct {
	machine, group string
	listing        spaceorder.Listing
	presence       spaceorder.Presence
	pinning        spaceorder.Pinning
	turn           spaceorder.Turn
	children       spaceorder.Children
	since, updated instant.Instant
}

func row(machine, group string, turn spaceorder.Turn, updated instant.Instant) in {
	return in{machine: machine, group: group, listing: spaceorder.ListingRow(), presence: spaceorder.PresenceRunning(),
		pinning: spaceorder.PinningUnpinned(), turn: turn, children: spaceorder.ChildrenQuiet(), updated: updated}
}

func (i in) with(f func(*in)) in { f(&i); return i }

func space(t *testing.T, machine, group string) spaceorder.Space {
	t.Helper()
	return domaintest.Ok(t, spaceorder.ParseSpace(machine, group))
}

func (i in) member(t *testing.T) spaceorder.Member {
	t.Helper()
	return domaintest.Ok(t, spaceorder.NewMemberBuilder().
		In(space(t, i.machine, i.group)).
		Listed(i.listing, i.presence, i.pinning).
		Turn(i.turn, i.children).
		Times(i.since, i.updated).
		Build())
}

// placed is one space as Order told it.
type placed struct {
	space   spaceorder.Space
	urgency spaceorder.Urgency
	at      instant.Instant
}

type placesOf struct{ out []placed }

func (p *placesOf) VisitPlace(s spaceorder.Space, u spaceorder.Urgency, at instant.Instant) {
	p.out = append(p.out, placed{space: s, urgency: u, at: at})
}

func order(t *testing.T, ins ...in) []placed {
	t.Helper()
	members := make([]spaceorder.Member, 0, len(ins))
	for _, i := range ins {
		members = append(members, i.member(t))
	}
	var p placesOf
	spaceorder.Order(spaceorder.NewMembers(members)).Accept(&p)
	return p.out
}

// want is a space by its "<machine>/<group>" and its urgency, as a test names them.
type want struct {
	machine, group string
	urgency        spaceorder.Urgency
}

func check(t *testing.T, name string, got []placed, wants ...want) {
	t.Helper()
	ok := len(got) == len(wants)
	for i := 0; ok && i < len(got); i++ {
		ok = got[i].space == space(t, wants[i].machine, wants[i].group) && got[i].urgency == wants[i].urgency
	}
	if ok {
		return
	}
	var lines []string
	for i, p := range got {
		line := fmt.Sprintf("#%d", i)
		for _, w := range wants {
			if p.space == space(t, w.machine, w.group) {
				line += " " + w.machine + "/" + w.group
			}
		}
		lines = append(lines, line)
	}
	t.Errorf("%s: got %d spaces (%s), want %v", name, len(got), strings.Join(lines, ", "), wants)
}

// A space goes by the most urgent of its Agents: needs you, then a result nobody has seen, then work, then the
// others, whatever their times; a host that does not say comes after those, one whose view says it does not run last.
func TestOrderByUrgency(t *testing.T) {
	needsYou, unseen, working, other := spaceorder.UrgencyNeedsYou(), spaceorder.UrgencyUnseen(), spaceorder.UrgencyWorking(), spaceorder.UrgencyOther()
	got := order(t,
		row("mac", "seen", spaceorder.TurnSeen(), minute(50)),
		row("mac", "unknown", spaceorder.TurnHostUnknown(), minute(60)),
		row("mac", "gone", spaceorder.TurnNotRunning(), minute(70)),
		row("mac", "work", spaceorder.TurnWorking(), minute(40)),
		row("mac", "unseen", spaceorder.TurnUnseen(), minute(30)),
		row("mac", "needs", spaceorder.TurnNeedsYou(), minute(10)),
	)
	check(t, "urgency", got, want{"mac", "needs", needsYou}, want{"mac", "unseen", unseen}, want{"mac", "work", working},
		want{"mac", "seen", other}, want{"mac", "unknown", spaceorder.UrgencyUnknown()}, want{"mac", "gone", spaceorder.UrgencyNotRunning()})
}

// Unseen goes ahead of working (the iPhone's order, not view.rank's): a finished result waits for the owner, work
// does not yet.
func TestUnseenBeforeWorking(t *testing.T) {
	unseen, working := spaceorder.UrgencyUnseen(), spaceorder.UrgencyWorking()
	got := order(t,
		row("mac", "work", spaceorder.TurnWorking(), minute(90)).with(func(i *in) { i.since = minute(90) }),
		row("mac", "done", spaceorder.TurnUnseen(), minute(1)),
	)
	check(t, "unseen first", got, want{"mac", "done", unseen}, want{"mac", "work", working})
}

// What counts with the others: waiting in the background (unless a session folded under it works or waits for the
// owner), a reply the owner has seen that asks them something, a just finished turn, an error, seen.
func TestWhatCountsAsOther(t *testing.T) {
	working, other := spaceorder.UrgencyWorking(), spaceorder.UrgencyOther()
	for _, tc := range []struct {
		name string
		turn spaceorder.Turn
		kids spaceorder.Children
		want spaceorder.Urgency
	}{
		{"waiting in the background", spaceorder.TurnWaiting(), spaceorder.ChildrenQuiet(), other},
		{"waiting with a child at work", spaceorder.TurnWaiting(), spaceorder.ChildrenBusy(), working},
		{"asks, seen", spaceorder.TurnRead(), spaceorder.ChildrenQuiet(), other},
		{"error", spaceorder.TurnError(), spaceorder.ChildrenQuiet(), other},
		{"seen", spaceorder.TurnSeen(), spaceorder.ChildrenBusy(), other},
		{"working, children quiet", spaceorder.TurnWorking(), spaceorder.ChildrenQuiet(), working},
	} {
		got := order(t, row("mac", "w", tc.turn, minute(1)).with(func(i *in) { i.children = tc.kids }))
		check(t, tc.name, got, want{"mac", "w", tc.want})
	}
}

// Among spaces as urgent the most recent goes first: by the latest time of any of its Agents (not only the urgent
// ones), a working Agent's being when it started working, not its last step. An unknown time is the oldest.
func TestTiesByTheMostRecent(t *testing.T) {
	needsYou, working, other := spaceorder.UrgencyNeedsYou(), spaceorder.UrgencyWorking(), spaceorder.UrgencyOther()
	var never instant.Instant // unknown
	got := order(t,
		row("mac", "older", spaceorder.TurnSeen(), minute(5)),
		row("mac", "newer", spaceorder.TurnSeen(), minute(8)),
		row("mac", "never", spaceorder.TurnSeen(), never),
	)
	check(t, "latest first", got, want{"mac", "newer", other}, want{"mac", "older", other}, want{"mac", "never", other})

	// Working: the one that started later goes first, whatever its steps.
	got = order(t,
		row("mac", "busy", spaceorder.TurnWorking(), minute(99)).with(func(i *in) { i.since = minute(1) }),
		row("mac", "fresh", spaceorder.TurnWorking(), minute(3)).with(func(i *in) { i.since = minute(2) }),
		// No state_since: its last update stands in.
		row("mac", "nosince", spaceorder.TurnWorking(), minute(4)),
	)
	check(t, "working by state_since", got, want{"mac", "nosince", working}, want{"mac", "fresh", working}, want{"mac", "busy", working})

	// Waiting in the background is working's phase: it sorts by state_since too.
	got = order(t,
		row("mac", "wait", spaceorder.TurnWaiting(), minute(99)).with(func(i *in) { i.since = minute(1) }),
		row("mac", "seen", spaceorder.TurnSeen(), minute(2)),
	)
	check(t, "waiting by state_since", got, want{"mac", "seen", other}, want{"mac", "wait", other})

	// A space's time is its latest Agent's, not its most urgent one's.
	got = order(t,
		row("mac", "a", spaceorder.TurnNeedsYou(), minute(1)),
		row("mac", "a", spaceorder.TurnSeen(), minute(9)),
		row("mac", "b", spaceorder.TurnNeedsYou(), minute(5)),
	)
	check(t, "a space's latest", got, want{"mac", "a", needsYou}, want{"mac", "b", needsYou})
}

// Then by "<machine>/<group>" as text, "-" standing for no group: the iPhone's SpaceGroup id, so "a-b/…" goes ahead of
// "a/…" ('-' sorts before '/').
func TestThenByID(t *testing.T) {
	other := spaceorder.UrgencyOther()
	got := order(t,
		row("a", "z", spaceorder.TurnSeen(), minute(1)),
		row("a-b", "x", spaceorder.TurnSeen(), minute(1)),
		row("a", "", spaceorder.TurnSeen(), minute(1)),
		row("a", "b", spaceorder.TurnSeen(), minute(1)),
	)
	check(t, "by id", got, want{"a-b", "x", other}, want{"a", "", other}, want{"a", "b", other}, want{"a", "z", other})
}

// Agents in no space make the computer's space-less group, which orders like any other; the same group id on two
// computers is two spaces.
func TestSpacesWithoutAnID(t *testing.T) {
	needsYou, unseen, other := spaceorder.UrgencyNeedsYou(), spaceorder.UrgencyUnseen(), spaceorder.UrgencyOther()
	got := order(t,
		row("mac", "", spaceorder.TurnUnseen(), minute(1)),
		row("mac", "", spaceorder.TurnSeen(), minute(7)),
		row("pc", "", spaceorder.TurnSeen(), minute(3)),
		row("pc", "w", spaceorder.TurnNeedsYou(), minute(2)),
		row("mac", "w", spaceorder.TurnSeen(), minute(4)),
	)
	check(t, "no space", got, want{"pc", "w", needsYou}, want{"mac", "", unseen}, want{"mac", "w", other}, want{"pc", "", other})
}

// Only the Agents list's own running rows speak for a space: a stopped (offline) session, one folded under a running
// session of its computer, and one the list does not show at all (an assistant conversation) change nothing, and a
// space with nothing else is not listed.
func TestOnlyRunningRows(t *testing.T) {
	other := spaceorder.UrgencyOther()
	stopped := func(i *in) { i.presence = spaceorder.PresenceStopped() }
	folded := func(i *in) { i.listing = spaceorder.ListingFolded() }
	apart := func(i *in) { i.listing = spaceorder.ListingApart() }
	got := order(t,
		row("mac", "w", spaceorder.TurnSeen(), minute(1)),
		row("mac", "w", spaceorder.TurnNeedsYou(), minute(9)).with(stopped),
		row("mac", "w", spaceorder.TurnUnseen(), minute(9)).with(folded),
		row("mac", "w", spaceorder.TurnWorking(), minute(9)).with(apart),
		row("mac", "offline", spaceorder.TurnNeedsYou(), minute(9)).with(stopped),
		row("mac", "chat", spaceorder.TurnNeedsYou(), minute(9)).with(apart),
		row("mac", "sub", spaceorder.TurnNeedsYou(), minute(9)).with(folded),
		row("mac", "v", spaceorder.TurnSeen(), minute(2)),
	)
	check(t, "running rows", got, want{"mac", "v", other}, want{"mac", "w", other})
	if got := order(t); len(got) != 0 {
		t.Errorf("no members: %d spaces", len(got))
	}
}

// A pinned Agent counts for no space, as the iPhone builds its spaces from the unpinned rows and draws the pinned
// Agents apart: a pinned session that needs you does not lift its space, its space goes by the others (and is not
// listed when it has no other), and unpinned it lifts the space again.
func TestPinnedAgentsCountForNoSpace(t *testing.T) {
	needsYou, other := spaceorder.UrgencyNeedsYou(), spaceorder.UrgencyOther()
	pinned := func(i *in) { i.pinning = spaceorder.PinningPinned() }
	urgent := row("mac", "w", spaceorder.TurnNeedsYou(), minute(9))
	rest := []in{
		row("mac", "w", spaceorder.TurnSeen(), minute(1)),
		row("mac", "v", spaceorder.TurnSeen(), minute(5)),
		row("mac", "alone", spaceorder.TurnNeedsYou(), minute(9)).with(pinned),
	}
	got := order(t, append([]in{urgent.with(pinned)}, rest...)...)
	check(t, "pinned", got, want{"mac", "v", other}, want{"mac", "w", other})
	got = order(t, append([]in{urgent}, rest...)...)
	check(t, "unpinned", got, want{"mac", "w", needsYou}, want{"mac", "v", other})
}

// The same members in any order give one order (every render the same).
func TestOneOrderWhateverTheInput(t *testing.T) {
	ins := []in{
		row("mac", "a", spaceorder.TurnSeen(), minute(1)),
		row("mac", "b", spaceorder.TurnSeen(), minute(1)),
		row("pc", "a", spaceorder.TurnSeen(), minute(1)),
		row("mac", "", spaceorder.TurnSeen(), minute(1)),
	}
	first := order(t, ins...)
	for range 20 {
		ins[0], ins[1], ins[2], ins[3] = ins[3], ins[0], ins[1], ins[2]
		again := order(t, ins...)
		for i := range first {
			if again[i].space != first[i].space {
				t.Fatalf("the order changed with the input's")
			}
		}
	}
}

// A space reports its urgency and the latest time it sorts by.
func TestPlaceCarriesItsStanding(t *testing.T) {
	got := order(t,
		row("mac", "w", spaceorder.TurnWorking(), minute(9)).with(func(i *in) { i.since = minute(3) }),
		row("mac", "w", spaceorder.TurnSeen(), minute(2)),
	)
	if len(got) != 1 || got[0].urgency != spaceorder.UrgencyWorking() || !got[0].at.Equal(minute(3)) {
		t.Errorf("standing: %+v", got)
	}
}

// Build names every part a skipped stage or a zero value leaves out; a space needs a computer; zero values are
// defects where they are handed in.
func TestZeroValues(t *testing.T) {
	var (
		b       spaceorder.MemberBuilder
		noSpace spaceorder.Space
		member  spaceorder.Member
	)
	got := domaintest.Fails(t, b.Build())
	for _, part := range []string{"space", "listing", "presence", "pinning", "turn", "children"} {
		if !strings.Contains(got, part) {
			t.Errorf("Build of the zero builder: %q names no %s", got, part)
		}
	}
	if got := domaintest.Fails(t, spaceorder.ParseSpace("", "w")); !strings.Contains(got, "machine") {
		t.Errorf("ParseSpace without a computer: %q", got)
	}
	for name, f := range map[string]func(){
		"NewMembers":   func() { spaceorder.NewMembers([]spaceorder.Member{member}) },
		"Space.Accept": func() { noSpace.Accept(&spaceWords{}) },
	} {
		func() {
			defer func() {
				if _, ok := recover().(defect.Defect); !ok {
					t.Errorf("%s on a zero value is no defect", name)
				}
			}()
			f()
		}()
	}
}

type spaceWords struct{}

func (*spaceWords) VisitSpace(spaceorder.Machine, spaceorder.Group) {}
