package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The "Fleet" Live Activity's content (docs/apple/live-activity.md): one activity per phone, on the lock screen and in the
// Dynamic Island, summing up every agent that needs you, is working, or finished unseen. The manager works it out
// (FleetState) from the session lists and the pending interactions, with the island's numbers (FleetStats), and
// tells the hub when it changes (fleet.live); the hub pushes it to each device's activity token at the pace Apple
// allows and gives each device its own part (its island's sides, its lock screen details, its persona).

type (
	FleetState    = assistantwire.FleetState
	FleetStats    = assistantwire.FleetStats
	FleetLoad     = assistantwire.FleetLoad
	FleetItem     = assistantwire.FleetItem
	FleetProgress = assistantwire.FleetProgress
)

type fleetRound = fleetlive.Round
type fleetInput = fleetlive.Input

var sessionTitle = fleetlive.SessionTitle

// liveState is what was told the hub last, and the needs-you arrays fleetSnapshot and linkCovers reuse (liveLoop
// keeps its own).
type liveState struct {
	mu         sync.Mutex
	sent       string
	countsTold bool // the hub has the counts view liveLoop made last (counts_view.go)
	signal     chan struct{}

	roundMu sync.Mutex
	round   fleetRound
	counts  countsTeller // liveLoop's own
}

func (l *liveState) ch() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.signal == nil {
		l.signal = make(chan struct{}, 1)
	}
	return l.signal
}

// liveChanged: what the fleet is made of may have changed; force: tell the hub even when it did not (it may have
// restarted).
func (s *Service) liveChanged(force bool) {
	if !s.fleetOn() {
		return
	}
	if force {
		s.fleet.live.mu.Lock()
		s.fleet.live.sent, s.fleet.live.countsTold = "", false
		s.fleet.live.mu.Unlock()
	}
	select {
	case s.fleet.live.ch() <- struct{}{}:
	default:
	}
}

// liveLoop tells the hub the fleet when it changed, at most every 100 ms, and looks at the numbers every 15 s; the
// devices get Persona Link's summary of the same agents, and the hub this manager's counts view of them.
func (s *Service) liveLoop(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	sig := s.fleet.live.ch()
	// Each machine's list as the last round decorated it. While the fleet keeps changing, the next round copies the
	// rows over them instead of into new arrays: a copy of every machine's list up to ten times a second was half of
	// what the manager allocated under churn (#3197). The 15 s look takes new arrays and gives these back, so a
	// fleet gone quiet holds no second copy of its lists.
	var lists map[string][]proto.Session
	var quiet []fleetInput
	var round fleetRound
	for {
		select {
		case <-ctx.Done():
			return
		case <-sig:
			time.Sleep(100 * time.Millisecond)
			if lists == nil {
				lists = map[string][]proto.Session{}
			}
		case <-tick.C:
			lists = nil
		}
		l := s.lang(context.Background())
		agents, ixs, told := s.fleetInputsForRound(lists, &quiet)
		round.Configure(s.logf, s.hideAgentIntroducedUnread(context.Background()))
		s.tellLive(round.BuildFleet(l, agents, ixs))
		attention, counts := round.LinkAndCounts(l, agents, ixs, told, quiet, s.fleet.live.counts.todos.kept())
		clear(quiet)
		quiet = quiet[:0]
		s.devs.SetAttention(attention) // sent on only when it changed
		s.tellCounts(counts)
	}
}

func (s *Service) tellLive(st FleetState) {
	msg := assistantwire.FleetLive{State: st, Stats: s.fleetStats()}
	b, _ := json.Marshal(msg)
	l := &s.fleet.live
	l.mu.Lock()
	same := l.sent == string(b)
	l.mu.Unlock()
	if same {
		return
	}
	if s.hub.Tell(assistantwire.EventFleetLive, rpc.Marshaled(b)) == nil { // json.Marshal's bytes: into the line as they are
		l.mu.Lock()
		l.sent = string(b)
		l.mu.Unlock()
	}
}

// fleetSnapshot computes the fleet from every machine's sessions and the pending interactions.
func (s *Service) fleetSnapshot() FleetState {
	agents, ixs, _ := s.fleetInputs()
	l := s.lang(context.Background())
	s.fleet.live.roundMu.Lock()
	defer s.fleet.live.roundMu.Unlock()
	return s.fleet.live.round.BuildFleet(l, agents, ixs)
}

// fleetInputs is every machine's agents as the fleet sees them, the pending interactions (oldest first), and which of
// those are the user's (pendingCards). Each agent points into its machine's decorated list, a copy of its own that
// nothing else holds and the fleet only reads: liveLoop builds the fleet up to ten times a second, and a copy of every
// session per agent (1.5 KB each) was most of what that allocated.
func (s *Service) fleetInputs() ([]fleetInput, []proto.Interaction, map[string]bool) {
	return s.fleetInputsInto(nil)
}

// fleetInputsInto is fleetInputs with each machine's rows copied over the list kept for it in kept (liveLoop's own,
// from its last round), which then holds this round's lists; nil takes new arrays, as fleetInputs. Every round still
// copies and decorates every list whole, only into the arrays of the last one. The agents point into kept's lists
// until the next round: what the fleet makes of them (buildFleetIn, linkAttention) keeps strings and numbers, never a
// row or a pointer to one.
func (s *Service) fleetInputsInto(kept map[string][]proto.Session) ([]fleetInput, []proto.Interaction, map[string]bool) {
	return s.fleetInputsForRound(kept, nil)
}

// fleetInputsForRound also appends quiet tasks' agents to quiet when supplied, for Persona's card count. Keeping them
// outside agents preserves the Live Activity's side folds and the Agents badge's keys and held rows.
func (s *Service) fleetInputsForRound(kept map[string][]proto.Session, quiet *[]fleetInput) ([]fleetInput, []proto.Interaction, map[string]bool) {
	machines := s.fleetMachines()
	lists := make([][]proto.Session, len(machines))
	n := 0
	for i, m := range machines {
		// A machine listed twice would decorate into the same array twice: only its first list is kept.
		if kept == nil || slices.ContainsFunc(machines[:i], func(o fleetMachine) bool { return o.ID == m.ID }) {
			lists[i] = s.decorated(m.ID)
		} else {
			lists[i] = s.decoratedInto(m.ID, kept[m.ID])
			keepList(kept, m.ID, lists[i])
		}
		n += len(lists[i])
	}
	if len(kept) > 0 {
		maps.DeleteFunc(kept, func(id string, _ []proto.Session) bool { // the machines that went
			return !slices.ContainsFunc(machines, func(m fleetMachine) bool { return m.ID == id })
		})
	}
	s.pruneRemovedFoldMachines()
	agents := make([]fleetInput, 0, n)
	turns := s.turnsBook()
	for i, m := range machines {
		list := lists[i]
		for j := range list {
			sess := &list[j]
			visibility := fleetcountadapt.Visibility(sess)
			if visibility.LeftOut() {
				if quiet != nil && visibility == fleetcount.VisibilityQuiet() {
					*quiet = append(*quiet, fleetlive.NewInput("", sess, s.mutedAs(m.ID, sess.SessionID, sess.SpaceName), time.Time{}))
				}
				continue
			}
			agents = append(agents, fleetlive.NewInput(m.Name, sess, s.mutedAs(m.ID, sess.SessionID, sess.SpaceName), turns.startOf(m.ID+"/"+sess.SessionID)))
		}
	}
	ixs, told := s.visiblePendingCards()
	return agents, ixs, told
}

// keepList keeps list as the machine's for the next round. A list shorter than the last one is in the same array
// (it did not outgrow it): the rows it left behind are cleared, so they hold nothing of the node's older lists.
func keepList(kept map[string][]proto.Session, machine string, list []proto.Session) {
	if old := kept[machine]; len(list) < len(old) {
		clear(old[len(list):])
	}
	kept[machine] = list
}

// fleetStats turns the usage summary into the island's numbers.
func (s *Service) fleetStats() FleetStats {
	if s.devs == nil {
		return FleetStats{}
	}
	u := s.devs.Usage()
	st := FleetStats{TPM: fleetlive.Round2(u.TPM), Tokens: fleetlive.Round2(u.Tokens), Requests: int(fleetlive.Round2(int64(u.Requests)))}
	for _, m := range u.Machines {
		st.Loads = append(st.Loads, FleetLoad{ID: m.ID, Name: s.machineName(m.ID), Percent: fleetlive.LoadPercent(m.Load)})
	}
	return st
}
