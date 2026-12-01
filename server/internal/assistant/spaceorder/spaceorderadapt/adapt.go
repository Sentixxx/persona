package spaceorderadapt

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant/spaceorder"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

// FleetSpaces is Orders.FleetSpaces with arrays of its own.
func FleetSpaces(machine string, list []proto.Session, pins assistantwire.Pins) []assistantwire.FleetSpace {
	var o Orders
	return o.FleetSpaces(machine, list, pins)
}

// Orders orders the spaces of one list after another, keeping its arrays from one list to the next: the manager orders
// a list of thousands of sessions on every change of one. A caller keeps one and uses it from one goroutine at a time.
// The zero Orders is ready.
type Orders struct {
	members []spaceorder.Member
	running map[string]bool // the sessions that run, of a list with a folded row only
	pinned  map[string]bool // the sessions the owner pinned, of a machine with a pinned one only
}

// FleetSpaces is the order of the Agents list's spaces on machine (spaceorder.Order over its list), as fleet.sessions
// tells it the hub: each space's group and the key it goes by among every computer's spaces. Each row is read off its
// five-phase view (Session.view, attached before): a row without a session id or a view is left out, and so is every
// row when machine is empty. pins are the hub's (fleet.pins): a session pinned there ("<machine>/<session id>") counts
// for no space; a pinned space changes nothing here. Nil when no Agent there runs. Nothing of list or pins is kept.
func (o *Orders) FleetSpaces(machine string, list []proto.Session, pins assistantwire.Pins) []assistantwire.FleetSpace {
	if machine == "" {
		return nil
	}
	running, pinned := o.runningOf(list), o.pinnedOf(machine, pins)
	members := o.members[:0]
	for i := range list {
		s := &list[i]
		view := s.View()
		if s.SessionID == "" || view == nil {
			continue
		}
		space, failed := outcome.Unpack(spaceorder.ParseSpace(machine, cmpOr(s.SpaceID, s.WorkspaceID)))
		if failed != nil {
			continue
		}
		m, failed := outcome.Unpack(spaceorder.NewMemberBuilder().
			In(space).
			Listed(listing(machine, s, running), presence(s), pinning(s, pinned)).
			Turn(turn(view), children(s)).
			Times(wireTime(s.StateSince), wireTime(s.UpdatedAt)).
			Build())
		if failed == nil {
			members = append(members, m)
		}
	}
	var w spacesWire
	spaceorder.Order(spaceorder.NewMembers(members)).Accept(&w)
	clear(members) // no row's text is kept to the next list
	clear(o.running)
	clear(o.pinned)
	o.members = members[:0]
	return w.out
}

// pinnedOf is the session ids on machine that pins name ("<machine>/<session id>"); nil (and nothing made) when they
// name none there.
func (o *Orders) pinnedOf(machine string, pins assistantwire.Pins) map[string]bool {
	prefix := machine + "/"
	for _, key := range pins.Sessions {
		if id, ok := strings.CutPrefix(key, prefix); ok && id != "" {
			if o.pinned == nil {
				o.pinned = map[string]bool{}
			}
			o.pinned[id] = true
		}
	}
	if len(o.pinned) == 0 {
		return nil
	}
	return o.pinned
}

// pinning is whether the owner pinned the row (the iPhone's settings.pinned(session key)).
func pinning(s *proto.Session, pinned map[string]bool) spaceorder.Pinning {
	if pinned[s.SessionID] {
		return spaceorder.PinningPinned()
	}
	return spaceorder.PinningUnpinned()
}

// runningOf is the sessions of list that run, the ones a folded row may be folded under; nil (and nothing made) for a
// list with no folded row, most of them.
func (o *Orders) runningOf(list []proto.Session) map[string]bool {
	folded := false
	for i := range list {
		if list[i].FoldedUnder() != "" {
			folded = true
			break
		}
	}
	if !folded {
		return nil
	}
	if o.running == nil {
		o.running = map[string]bool{}
	}
	for i := range list {
		if list[i].State != proto.StateOffline {
			o.running[list[i].SessionID] = true
		}
	}
	return o.running
}

// cmpOr is a, else b: a row's group attribute is its space_id, else its workspace_id (the list's group filter).
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// listing is how the Agents list shows the row: apart when it does not show it at all (an assistant conversation, one
// its directory hides, an archived or deleted one); folded when the row it is folded under is on its computer and
// runs, unless it is that tab's worker (the iPhone folds subtasks under a parent it draws, and side sessions into
// their parent's chat, and keeps a tab's workers as rows); a row of its own otherwise.
func listing(machine string, s *proto.Session, running map[string]bool) spaceorder.Listing {
	if s.Assistant || s.Archived || s.IsDeleted() || s.HiddenByDirectory() {
		return spaceorder.ListingApart()
	}
	under, at := s.FoldedUnder(), s.FoldedUnderMachineID()
	if under != "" && (at == "" || at == machine) && s.FoldedAs() != proto.FoldedAsWorker && running[under] {
		return spaceorder.ListingFolded()
	}
	return spaceorder.ListingRow()
}

// presence is whether the row runs: its state is not offline (the iPhone's AgentState.isLive, read off the state the
// list keeps for older apps: a stopped session's view may be an error or a card, and it is still left out).
func presence(s *proto.Session) spaceorder.Presence {
	if s.State == proto.StateOffline {
		return spaceorder.PresenceStopped()
	}
	return spaceorder.PresenceRunning()
}

// turn is where the row's view says its turn stands, in spaceorder's words (the iPhone's AgentView.legacyState and
// waitsInBackground); a phase this side does not know is a host that does not say (D-B).
func turn(v *agentviewwire.AgentView) spaceorder.Turn {
	var reason agentviewwire.AgentReason
	if v.Reason != nil {
		reason = *v.Reason
	}
	switch v.Phase {
	case agentviewwire.AgentPhaseNeedsYou:
		return spaceorder.TurnNeedsYou()
	case agentviewwire.AgentPhaseWorking:
		if reason.Kind == agentviewwire.AgentReasonBackground && reason.Waiting {
			return spaceorder.TurnWaiting()
		}
		return spaceorder.TurnWorking()
	case agentviewwire.AgentPhaseDone:
		if reason.Kind == agentviewwire.AgentReasonUnseen || reason.Kind == agentviewwire.AgentReasonAsks && reason.Unseen {
			return spaceorder.TurnUnseen()
		}
		return spaceorder.TurnRead()
	case agentviewwire.AgentPhaseError:
		return spaceorder.TurnError()
	case agentviewwire.AgentPhaseIdle:
		switch reason.Kind {
		case agentviewwire.AgentReasonNotRunning:
			return spaceorder.TurnNotRunning()
		case agentviewwire.AgentReasonHostUnknown:
			return spaceorder.TurnHostUnknown()
		}
		return spaceorder.TurnSeen()
	}
	return spaceorder.TurnHostUnknown()
}

// children is whether a session folded under the row works or needs the owner (its children rollup).
func children(s *proto.Session) spaceorder.Children {
	if c := s.Children(); c.Working > 0 || c.NeedsYou > 0 {
		return spaceorder.ChildrenBusy()
	}
	return spaceorder.ChildrenQuiet()
}

// wireTime is a time the wire carries as an instant: unknown for the zero time, and for one the kit cannot hold
// (outside the years 1678 to 2262), which the wire's decoding lets through.
func wireTime(t time.Time) instant.Instant {
	if t.IsZero() || !time.Unix(0, t.UnixNano()).Equal(t) {
		var unknown instant.Instant
		return unknown
	}
	return instant.At(t)
}

// spacesWire writes the spaces Order tells it as the wire's.
type spacesWire struct {
	out            []assistantwire.FleetSpace
	machine, group string
}

func (w *spacesWire) VisitPlace(s spaceorder.Space, u spaceorder.Urgency, at instant.Instant) {
	s.Accept(w)
	w.out = append(w.out, assistantwire.FleetSpace{Group: w.group, Key: key(u, at, w.machine, w.group)})
}

func (w *spacesWire) VisitSpace(m spaceorder.Machine, g spaceorder.Group) {
	w.machine, w.group = m.Wire(), g.Wire()
}

// keyTimeDigits is how many digits a key's time takes: the largest uint64's.
const keyTimeDigits = 20

// key is where a space goes among every computer's spaces, text that sorts byte by byte as spaceorder.Order does: the
// urgency in two digits, lower first; the time it sorts by, latest first (twenty digits counting down from the latest
// time there is; an unknown time after every known one); then "<machine>/<group>", "-" for no group.
func key(u spaceorder.Urgency, at instant.Instant, machine, group string) string {
	down := uint64(math.MaxUint64) // unknown: after every known time
	if at.Known() {
		down = math.MaxUint64 - (uint64(at.Wire()) ^ 1<<63) // nanoseconds in order as unsigned, then counted down
	}
	if group == "" {
		group = "-"
	}
	b := make([]byte, 0, 2+keyTimeDigits+len(machine)+1+len(group))
	if u.Wire() < 10 {
		b = append(b, '0')
	}
	b = strconv.AppendInt(b, int64(u.Wire()), 10)
	digits := strconv.FormatUint(down, 10)
	for range keyTimeDigits - len(digits) {
		b = append(b, '0')
	}
	b = append(b, digits...)
	b = append(b, machine...)
	b = append(b, '/')
	b = append(b, group...)
	return string(b)
}
