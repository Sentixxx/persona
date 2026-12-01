package spaceorder

import (
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Member is one session of a computer's list as the order reads it: its space, how the Agents list shows it, whether
// it runs, whether the owner pinned it, where its turn stands, whether a session folded under it is busy, and its
// times. The zero Member is no session; only Build makes one, and NewMembers raises a defect on it.
type Member struct {
	space    Space
	listing  Listing
	presence Presence
	pinning  Pinning
	turn     Turn
	children Children
	since    instant.Instant // when it entered its state (state_since); unknown when the hub did not say
	updated  instant.Instant // its last update (updated_at); unknown when it has none
}

// MemberSpaceStep is the builder's first stage: the session's space. The zero MemberSpaceStep is the builder's start,
// as NewMemberBuilder gives it.
type MemberSpaceStep struct{ memberSpaceStep Member }

// MemberListingStep is the builder's second stage: how the list shows it, whether it runs and whether it is pinned.
// The zero MemberListingStep is a skipped stage, and Build refuses what it leaves out.
type MemberListingStep struct{ memberListingStep Member }

// MemberTurnStep is the builder's third stage: where its turn stands. The zero MemberTurnStep is a skipped stage, and
// Build refuses what it leaves out.
type MemberTurnStep struct{ memberTurnStep Member }

// MemberTimesStep is the builder's fourth stage: its times. The zero MemberTimesStep is a skipped stage, and Build
// refuses what it leaves out.
type MemberTimesStep struct{ memberTimesStep Member }

// MemberBuilder is the builder's last stage. The zero MemberBuilder is a skipped stage, and Build refuses what it
// leaves out.
type MemberBuilder struct{ memberBuilder Member }

// NewMemberBuilder starts a member.
func NewMemberBuilder() MemberSpaceStep { return MemberSpaceStep{} }

// In is the space the session is in.
func (s MemberSpaceStep) In(space Space) MemberListingStep {
	v := s.memberSpaceStep
	v.space = space
	return MemberListingStep{memberListingStep: v}
}

// Listed is how the Agents list shows the session, whether it runs, and whether the owner pinned it.
func (s MemberListingStep) Listed(listing Listing, presence Presence, pinning Pinning) MemberTurnStep {
	v := s.memberListingStep
	v.listing, v.presence, v.pinning = listing, presence, pinning
	return MemberTurnStep{memberTurnStep: v}
}

// Turn is where its turn stands, and whether a session folded under it works or needs the owner.
func (s MemberTurnStep) Turn(turn Turn, children Children) MemberTimesStep {
	v := s.memberTurnStep
	v.turn, v.children = turn, children
	return MemberTimesStep{memberTimesStep: v}
}

// Times are when it entered its state (state_since) and its last update (updated_at); either may be unknown.
func (s MemberTimesStep) Times(since, updated instant.Instant) MemberBuilder {
	v := s.memberTimesStep
	v.since, v.updated = since, updated
	return MemberBuilder{memberBuilder: v}
}

// Build is the member, or every part a skipped stage or a zero value left out, in order.
func (b MemberBuilder) Build() (out outcome.Of[Member, Fail]) {
	v := b.memberBuilder
	var parts []fail.Invalid
	parts = wrong(parts, v.space != (Space{}), "spaceorder.member.no_space", "space")
	parts = wrong(parts, v.listing != (Listing{}), "spaceorder.member.no_listing", "listing")
	parts = wrong(parts, v.presence != (Presence{}), "spaceorder.member.no_presence", "presence")
	parts = wrong(parts, v.pinning != (Pinning{}), "spaceorder.member.no_pinning", "pinning")
	parts = wrong(parts, v.turn != (Turn{}), "spaceorder.member.no_turn", "turn")
	parts = wrong(parts, v.children != (Children{}), "spaceorder.member.no_children", "children")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(v)
}

// counts says whether the member speaks for its space: a row of the Agents list of its own that runs and that the
// owner did not pin (the iPhone builds its spaces from the list's unpinned rows whose state is not offline, and draws
// the pinned Agents apart).
func (m Member) counts() bool {
	return m.listing == ListingRow() && m.presence == PresenceRunning() && m.pinning == PinningUnpinned()
}

// urgency is how soon the member needs the owner: its view's legacy state's priority on the iPhone
// (AgentView.legacyState through Session.countedState, AgentState.priority). Only waiting in the background, with no
// session folded under it at work or waiting for the owner, is counted with the quiet ones, not as work (#6045).
func (m Member) urgency() Urgency {
	switch m.turn.turn {
	case turnNeedsYou:
		return UrgencyNeedsYou()
	case turnUnseen:
		return UrgencyUnseen()
	case turnWorking:
		return UrgencyWorking()
	case turnWaiting:
		if m.children == ChildrenBusy() {
			return UrgencyWorking()
		}
		return UrgencyOther()
	case turnHostUnknown:
		return UrgencyUnknown()
	case turnNotRunning:
		return UrgencyNotRunning()
	}
	return UrgencyOther() // read (asks seen, just finished), an error, seen
}

// at is the time the member sorts by: a working one's when it started working, so a space does not move with each of
// its steps; any other's last update (the iPhone's Session.sortDate). Unknown when the hub says neither.
func (m Member) at() instant.Instant {
	if (m.turn.turn == turnWorking || m.turn.turn == turnWaiting) && m.since.Known() {
		return m.since
	}
	return m.updated
}
