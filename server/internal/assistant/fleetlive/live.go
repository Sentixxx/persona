//persona:layer application
package fleetlive

import (
	"cmp"
	"fmt"
	"math"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// fleetMaxItems is how many agents the Live Activity lists; fleetDetailMax, fleetTitleMax and fleetPlaceMax how long
// an item's line, title and place get (fleetview, which the needs-you rows are written with too).
const (
	fleetMaxItems  = fleetview.MaxItems
	fleetDetailMax = fleetview.DetailMax
	fleetTitleMax  = fleetview.TitleMax
	fleetPlaceMax  = fleetview.PlaceMax
)

// Round2 keeps two significant digits: 12345 → 12000, 987 → 990. The island shows "12k", so finer changes would
// only spend the push budget.
func Round2(n int64) int64 {
	if n < 100 {
		return n
	}
	p := int64(1)
	for n/p >= 100 {
		p *= 10
	}
	return (n + p/2) / p * p
}

// LoadPercent is a machine's load per core as the island's percent, rounded to the tenth of a core the apps print
// ("1.5 per core" is 150, #12519). In steps of 5, 1.46 per core went out as 145 and showed "1.4" beside a card's
// "1.5", and half the pushes for a 5-step change drew the same text.
func LoadPercent(perCore float64) int {
	return int(math.Round(perCore*10)) * 10
}

// Input is one agent as the fleet sees it. Session is read, never written: it points into a list the fleet's
// caller owns.
type Input struct {
	machine   string // display name
	session   *proto.Session
	muted     bool
	turnStart time.Time // zero: unknown
}

func NewInput(machine string, session *proto.Session, muted bool, start time.Time) Input {
	return Input{machine: machine, session: session, muted: muted, turnStart: start}
}

func (input Input) Session() *proto.Session { return input.session }
func (input Input) Muted() bool             { return input.muted }
func (input Input) Machine() string         { return input.machine }
func (input Input) TurnStart() time.Time    { return input.turnStart }

// BuildFleet sums agents up the way the Agents list does (docs/apple/ios.md): needs you first (oldest request first), then
// working (longest first), then finished unseen. Muted agents, idle / offline ones, and /loop agents waiting for
// their next tick are left out; the assistant only counts when it asks something. Which agents need you, and by which
// card, is fleetcount's (fleetcount.AgentsNeedsYou, the Live Activity's surface).
func BuildFleet(agents []Input, ixs []proto.Interaction) assistantwire.FleetState {
	return BuildFleetIn(i18n.Default, agents, ixs)
}

// agentKey is an agent's machine and session, what its cards name it by.
type agentKey = [2]string

func keyOf(sess *proto.Session) agentKey { return agentKey{sess.MachineID, sess.SessionID} }

// liveCounted says whether an agent is on the Live Activity at all, by fleetcount's rule (Agent.Counts): muted agents
// and subtasks are not (Codex sub-agents, and a runtime's session another one started, which its parent's row stands
// for until it needs the user), nor quiet tasks' and directory-hidden agents, which fleetInputsInto leaves out first.
// A session fleetcount refuses counts nowhere. A side session folded under its parent is not either: BuildFleetIn
// counts it under that row first (foldSidesIn, #7944). foldSidesIn asks it of the rows it folds; a round's own rows
// read it from what the round built (Round.onLive).
func liveCounted(a Input) bool {
	agent, failed := kitoutcome.Unpack(fleetcountadapt.Agent(a.session, a.muted, 0))
	return failed == nil && agent.Counts(fleetcount.SurfaceLiveActivity())
}

// Round is what the needs-you rows keep from one round to the next: each surface's agents and cards as the
// adapter holds them (their arrays reused, not the counting core's), the sessions the last Live Activity found waiting
// and Persona Link's cards in their order. liveLoop keeps one; the zero Round is a round over new arrays. logf,
// when set, says when the number of sessions and cards fleetcount refused changes: they are left out of the rows,
// never filled in.
type Round struct {
	live, link                fleetcountadapt.Fleet
	waiting                   []*proto.Session
	cards                     []proto.Interaction
	onLive                    []bool // by place in the last agents filled: fleetcount counts the agent on the Live Activity at all
	logf                      func(string, ...any)
	refused                   int
	hideAgentIntroducedUnread bool
}

// fill puts a round's agents and cards into f; told says which cards the owner was told of (nil: none). onLive
// records, for each agent, whether fleetcount counts it on the Live Activity at all (Agent.Counts), which the working
// and finished rows follow too.
func (r *Round) fill(f *fleetcountadapt.Fleet, agents []Input, ixs []proto.Interaction, told map[string]bool, quiet []Input) {
	f.Reset()
	r.onLive = r.onLive[:0]
	refused := 0
	var first fail.Fail
	var which string
	for i := range agents {
		a := &agents[i]
		agent, failed := kitoutcome.Unpack(f.Agent(a.machine, a.session, a.muted))
		r.onLive = append(r.onLive, failed == nil && agent.Counts(fleetcount.SurfaceLiveActivity()))
		if failed != nil {
			if refused++; first == nil {
				first, which = failed, "session "+a.session.MachineID+"/"+a.session.SessionID
			}
		}
	}
	for i := range quiet {
		a := &quiet[i]
		if _, failed := kitoutcome.Unpack(f.PersonaAgent(a.session, a.muted)); failed != nil {
			if refused++; first == nil {
				first, which = failed, "session "+a.session.MachineID+"/"+a.session.SessionID
			}
		}
	}
	for i := range ixs {
		ix := &ixs[i]
		if _, failed := kitoutcome.Unpack(f.Card(ix, told[ix.ID])); failed != nil {
			if refused++; first == nil {
				first, which = failed, "card "+ix.ID
			}
		}
	}
	if refused != r.refused && r.logf != nil {
		if first == nil {
			r.logf("fleet: every session and card is counted again")
		} else {
			r.logf("fleet: %d sessions and cards left out of Needs you, the first %s: %s", refused, which, fleetcountadapt.Log(first))
		}
	}
	r.refused = refused
}

// foldSidesIn counts each side session the Live Activity would count on its own, and each row folded through one
// (folded_as "side" or folded_side set, fleet_fold.go), under the row it folds under, as the lists do (#7944): that
// row is counted once, in the state it shows with them (needs you when one of them does or has a card, else working
// when one works unless the row has an unseen result or awaits the user's reply, else finished unseen when a side is
// and the row does not work itself, else its own), and the cards of those rows stand for it. A row folded under one the
// fleet does not have (a quiet task's agent) counts on its own. A muted or subtask row folded through a side counts
// nowhere, as it did. Agents and ixs are returned as they are when no row folds so; otherwise new slices, the rows
// counted for others left out and each such parent a copy of its own row in that state.
func foldSidesIn(agents []Input, ixs []proto.Interaction) ([]Input, []proto.Interaction) {
	throughSide := func(s *proto.Session) bool {
		return s.FoldedUnder() != "" && (s.FoldedAs() == proto.FoldedAsSide || s.FoldedSide() != "")
	}
	if !slices.ContainsFunc(agents, func(a Input) bool { return throughSide(a.session) }) {
		return agents, ixs // most fleets: built ten times a second, so nothing is allocated for them
	}
	var into map[agentKey]int // a row folded through a side: the index of the agent it folds under
	at := make(map[agentKey]int, len(agents))
	for i, a := range agents {
		at[keyOf(a.session)] = i
	}
	for _, a := range agents {
		if s := a.session; throughSide(s) {
			if j, ok := at[agentKey{s.MachineID, s.FoldedUnder()}]; ok {
				if into == nil {
					into = map[agentKey]int{}
				}
				into[keyOf(s)] = j
			}
		}
	}
	if into == nil {
		return agents, ixs
	}
	type merged struct {
		needs, working, unread bool
		since, updated         time.Time // the earliest working row's start, the latest unseen side's update
	}
	folded := map[int]*merged{}
	for i := range agents {
		a := &agents[i]
		j, ok := into[keyOf(a.session)]
		if !ok || !liveCounted(*a) {
			continue
		}
		m := folded[j]
		if m == nil {
			m = &merged{}
			folded[j] = m
		}
		switch s := a.session; s.State {
		case proto.StateNeedsYou:
			m.needs = true
		case proto.StateWorking:
			if t := workingSince(a); !m.working || t.Before(m.since) {
				m.since = t
			}
			m.working = true
		case proto.StateUnread:
			if s.FoldedAs() == proto.FoldedAsSide {
				m.unread = true
				if s.UpdatedAt.After(m.updated) {
					m.updated = s.UpdatedAt
				}
			}
		}
	}
	outIxs := make([]proto.Interaction, len(ixs))
	for i, ix := range ixs {
		k := agentKey{ix.MachineID, ix.SessionID}
		if j, ok := into[k]; ok && liveCounted(agents[at[k]]) {
			if _, has := folded[j]; !has {
				folded[j] = &merged{}
			}
			p := agents[j].session
			ix.MachineID, ix.SessionID = p.MachineID, p.SessionID // it stands for the row it folds under
		}
		outIxs[i] = ix
	}
	out := make([]Input, 0, len(agents)-len(into))
	for i, a := range agents {
		if _, gone := into[keyOf(a.session)]; gone {
			continue
		}
		if m := folded[i]; m != nil {
			s := *a.session // a copy of the row: the list it points into is not the fleet's to change
			switch {
			case s.State == proto.StateNeedsYou || m.needs:
				s.State = proto.StateNeedsYou
			case m.working && s.State != proto.StateUnread && !(s.State == proto.StateIdle && s.AwaitsReply):
				if s.State != proto.StateWorking {
					s.State, a.turnStart = proto.StateWorking, m.since
				}
			case m.unread && s.State != proto.StateWorking:
				if s.State != proto.StateUnread {
					s.State, s.UpdatedAt = proto.StateUnread, m.updated
				}
			}
			a.session = &s
		}
		out = append(out, a)
	}
	return out, outIxs
}

// shownAgent is a working or finished agent the Live Activity may list, and the time it is ordered by.
type shownAgent struct {
	agent *Input
	since float64
}

// BuildFleetIn is BuildFleet with the texts for people in l (the user's language), over arrays of its own.
func BuildFleetIn(l i18n.Lang, agents []Input, ixs []proto.Interaction) assistantwire.FleetState {
	var r Round
	return r.BuildFleet(l, agents, ixs)
}

// BuildFleet is BuildFleetIn over the arrays the last round kept. Every agent is counted, but only the items shown
// (fleetMaxItems) are written out: their titles, places and lines are most of what a fleet costs.
func (r *Round) BuildFleet(l i18n.Lang, agents []Input, ixs []proto.Interaction) assistantwire.FleetState {
	var st assistantwire.FleetState
	agents, ixs = foldSidesIn(agents, ixs)
	r.fill(&r.live, agents, ixs, nil, nil)
	r.waiting = r.waiting[:0]
	r.live.LiveActivity(string(l), &st, &r.waiting, SessionTitle)
	asked := make(map[agentKey]bool, len(r.waiting))
	for _, sess := range r.waiting {
		asked[keyOf(sess)] = true
	}
	clear(r.waiting) // they point into the round's lists
	var working, unread []shownAgent
	for i := range agents {
		a := &agents[i]
		sess := a.session
		if !r.onLive[i] || len(asked) > 0 && asked[keyOf(sess)] {
			continue
		}
		switch sess.State {
		case proto.StateWorking:
			if sess.Assistant {
				st.Assistant = true
				continue
			}
			working = append(working, shownAgent{a, fleetview.UnixSeconds(workingSince(a))})
		case proto.StateUnread:
			if sess.Assistant || sess.Loop != nil || (r.hideAgentIntroducedUnread && sess.IsAgentIntroduced()) {
				continue
			}
			unread = append(unread, shownAgent{a, fleetview.UnixSeconds(sess.UpdatedAt)})
		}
	}
	sort.SliceStable(working, func(i, j int) bool { return working[i].since < working[j].since })
	sort.SliceStable(unread, func(i, j int) bool { return unread[i].since > unread[j].since })
	st.Working, st.Unread = len(working), len(unread)
	switch {
	case st.NeedsYou > 0:
		st.Phase = "needsYou"
	case st.Working > 0:
		st.Phase = "working"
	case st.Unread > 0:
		st.Phase = "done"
	}
	if len(working) > 0 {
		st.WorkingSince = working[0].since
	}
	// The round's lists are let go until the next one.
	r.live.Reset()
	if st.Items == nil { // none needs you: LiveActivity made no room for its rows
		st.Items = make([]assistantwire.FleetItem, 0, min(fleetMaxItems, len(working)+len(unread)))
	}
	for _, w := range working[:min(len(working), fleetMaxItems-len(st.Items))] {
		st.Items = append(st.Items, workingItem(l, w))
	}
	for _, u := range unread[:min(len(unread), fleetMaxItems-len(st.Items))] {
		sess := u.agent.session
		st.Items = append(st.Items, assistantwire.FleetItem{ID: sess.MachineID + "/" + sess.SessionID, Title: fleetview.AgentTitle(SessionTitle(sess), fleetTitleMax),
			Place: fleetview.AgentPlace(u.agent.machine, sess, fleetPlaceMax), Kind: "unread",
			Detail: textfmt.Clip(textfmt.OneLine(textfmt.FirstLine(sess.LastText)), fleetDetailMax), Since: u.since})
	}
	return st
}

// workingSince is when a working agent started what it is doing: its turn, or its oldest running workflow while it
// works in the background; its last update when neither is known.
func workingSince(a *Input) time.Time {
	sess := a.session
	since := a.turnStart
	if sess.BackgroundWorking {
		var started time.Time
		for _, w := range sess.Workflows {
			if w.Running && !w.StartedAt.IsZero() && (started.IsZero() || w.StartedAt.Before(started)) {
				started = w.StartedAt
			}
		}
		if !started.IsZero() {
			since = started
		}
	}
	if since.IsZero() {
		since = sess.UpdatedAt
	}
	return since
}

// workingItem is the item of a working agent.
func workingItem(l i18n.Lang, w shownAgent) assistantwire.FleetItem {
	sess := w.agent.session
	it := assistantwire.FleetItem{ID: sess.MachineID + "/" + sess.SessionID, Title: fleetview.AgentTitle(SessionTitle(sess), fleetTitleMax),
		Place: fleetview.AgentPlace(w.agent.machine, sess, fleetPlaceMax), Kind: "working", Since: w.since}
	if sess.BackgroundWorking {
		it.Background, it.Detail = true, backgroundDetail(l, sess)
		it.Progress = backgroundProgress(sess)
	}
	return it
}

// SessionTitle is an agent's title for people before it is clipped (fleetview.AgentTitle): its session's, its
// project's folder when it has none.
func SessionTitle(sess *proto.Session) string {
	t := transcript.Title(sess.Title)
	if t == "" || t == "Claude Code" {
		t = path.Base(sess.Cwd)
	}
	return t
}

// shownWorkflow is the running workflow a background-working agent's item names: the first one (Workflows are newest
// first), as the web's workflow line picks it.
func shownWorkflow(sess *proto.Session) (proto.Workflow, bool) {
	for _, w := range sess.Workflows {
		if w.Running {
			return w, true
		}
	}
	return proto.Workflow{}, false
}

// backgroundDetail is what a background-working agent runs, in a line: its running workflow ("parity-audit · Verify ·
// 169/185"), else how many background tasks. A long name or phase is what gets clipped, never the counts at the end:
// they are what the bar shows (backgroundProgress), so the line changes whenever the bar does and the bar costs no
// push of its own (#3437).
func backgroundDetail(l i18n.Lang, sess *proto.Session) string {
	if w, ok := shownWorkflow(sess); ok {
		parts := []string{cmp.Or(w.Name, w.Summary, "workflow")}
		if w.Phase != "" {
			parts = append(parts, w.Phase.String())
		}
		counts := fmt.Sprintf(" · %d/%d", w.AgentsDone, w.AgentsStarted)
		return textfmt.Clip(strings.Join(parts, " · "), max(fleetDetailMax-utf8.RuneCountInString(counts), 0)) + counts
	}
	n := len(sess.Background)
	for _, a := range sess.Subagents {
		if a.Running {
			n++
		}
	}
	return textfmt.Clip(i18n.T(l, "hub-liveactivity.background", i18n.Args{"count": n}), fleetDetailMax)
}

// backgroundProgress is the bar under a background-working agent's item (#3437): the counts its detail prints (which
// clipping never cuts), of the same workflow, so the bar and the line beside it agree and the bar never changes the
// content by itself (the push budget, docs/live-activity.md). Nil without a running workflow, or before it started an
// agent.
func backgroundProgress(sess *proto.Session) *assistantwire.FleetProgress {
	w, ok := shownWorkflow(sess)
	if !ok || w.AgentsStarted <= 0 {
		return nil
	}
	return &assistantwire.FleetProgress{Done: min(max(w.AgentsDone, 0), w.AgentsStarted), Started: w.AgentsStarted}
}

func (round *Round) Configure(logf func(string, ...any), hideAgentIntroducedUnread bool) {
	round.logf = logf
	round.hideAgentIntroducedUnread = hideAgentIntroducedUnread
}
