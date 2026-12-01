package spaceorder

// The turns, as Turn holds them.
const (
	turnNeedsYou uint8 = iota + 1
	turnWorking
	turnWaiting
	turnUnseen
	turnRead
	turnError
	turnSeen
	turnHostUnknown
	turnNotRunning
)

// Turn is where a session's turn stands, in the words of its five-phase view (docs/protocol/agent-states.md "Five
// phases") that the order reads. The zero Turn is no turn; Build refuses it.
type Turn struct{ turn uint8 }

// TurnNeedsYou is a view in phase needs_you, counted or not.
func TurnNeedsYou() Turn { return Turn{turn: turnNeedsYou} }

// TurnWorking is a view in phase working that is no wait in the background: a turn, background work, or a session
// whose every card its task's supervisor holds.
func TurnWorking() Turn { return Turn{turn: turnWorking} }

// TurnWaiting is a view in phase working whose background work only waits (reason background, waiting; #6045).
func TurnWaiting() Turn { return Turn{turn: turnWaiting} }

// TurnUnseen is a view in phase done whose result the owner has not seen: reason unseen, or asks not seen yet.
func TurnUnseen() Turn { return Turn{turn: turnUnseen} }

// TurnRead is a view in phase done the owner has seen: asks seen (Awaiting your reply), or just finished.
func TurnRead() Turn { return Turn{turn: turnRead} }

// TurnError is a view in phase error: a model error, a usage limit, a refused start, an interrupted session.
func TurnError() Turn { return Turn{turn: turnError} }

// TurnSeen is a view in phase idle, reason seen.
func TurnSeen() Turn { return Turn{turn: turnSeen} }

// TurnHostUnknown is a view in phase idle, reason host_unknown, and a phase this manager does not know (D-B).
func TurnHostUnknown() Turn { return Turn{turn: turnHostUnknown} }

// TurnNotRunning is a view in phase idle, reason not_running.
func TurnNotRunning() Turn { return Turn{turn: turnNotRunning} }

// Children is whether the sessions folded under a session are busy. The zero Children is none; Build refuses it.
type Children struct{ children uint8 }

// ChildrenQuiet is no session folded under it works or needs the owner (none folded under it included).
func ChildrenQuiet() Children { return Children{children: 1} }

// ChildrenBusy is a session folded under it works or needs the owner (Session.children's working or needs_you).
func ChildrenBusy() Children { return Children{children: 2} }

// Presence is whether a session runs, by the hub's state: one whose state is offline does not. The zero Presence is
// none; Build refuses it.
type Presence struct{ presence uint8 }

// PresenceRunning is a session whose state is anything but offline.
func PresenceRunning() Presence { return Presence{presence: 1} }

// PresenceStopped is a session whose state is offline.
func PresenceStopped() Presence { return Presence{presence: 2} }

// Pinning is whether the owner pinned a session. The zero Pinning is none; Build refuses it.
type Pinning struct{ pinning uint8 }

// PinningUnpinned is a session the owner did not pin.
func PinningUnpinned() Pinning { return Pinning{pinning: 1} }

// PinningPinned is a session the owner pinned ("<machine>/<session id>" among the hub's pins): the Agents list draws it
// among the pinned Agents, apart from its space.
func PinningPinned() Pinning { return Pinning{pinning: 2} }

// Listing is how the Agents list shows a session. The zero Listing is none; Build refuses it.
type Listing struct{ listing uint8 }

// ListingRow is a row of the Agents list of its own: a session folded under none, one folded under a session that
// does not run, a tab's worker, and a child folded under a session of another computer.
func ListingRow() Listing { return Listing{listing: 1} }

// ListingFolded is a session folded under a running session of its own computer, other than as its tab's worker (a
// subtask, a side session): the row it is folded under speaks for it.
func ListingFolded() Listing { return Listing{listing: 2} }

// ListingApart is a session the Agents list does not show: an assistant conversation, one hidden by its directory,
// an archived one, a deleted one.
func ListingApart() Listing { return Listing{listing: 3} }

// The urgencies, lower first, as Urgency holds them: the iPhone's AgentState.priority.
const (
	urgencyNeedsYou = iota
	urgencyUnseen
	urgencyWorking
	urgencyOther
	urgencyUnknown
	urgencyNotRunning
)

// Urgency is how soon a space needs the owner, lower first: the most urgent of its running Agents'.
// The zero Urgency is a space with an Agent that needs you, a real urgency.
type Urgency struct{ urgency int }

// UrgencyNeedsYou is a space with an Agent that needs you.
func UrgencyNeedsYou() Urgency { return Urgency{urgency: urgencyNeedsYou} }

// UrgencyUnseen is a space with a result nobody has seen, and none that needs you.
func UrgencyUnseen() Urgency { return Urgency{urgency: urgencyUnseen} }

// UrgencyWorking is a space with an Agent at work, and none more urgent.
func UrgencyWorking() Urgency { return Urgency{urgency: urgencyWorking} }

// UrgencyOther is a space whose Agents are seen, in error, or only wait in the background.
func UrgencyOther() Urgency { return Urgency{urgency: urgencyOther} }

// UrgencyUnknown is a space whose Agents' hosts do not say where they stand.
func UrgencyUnknown() Urgency { return Urgency{urgency: urgencyUnknown} }

// UrgencyNotRunning is a space whose running Agents' views say they do not run.
func UrgencyNotRunning() Urgency { return Urgency{urgency: urgencyNotRunning} }

// Wire is the urgency as the wire carries it, lower first (the iPhone's AgentState.priority). Adapters only.
func (u Urgency) Wire() int { return u.urgency }
