package spaceorder

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// Members are the sessions Order reads, of one computer's list or of several. The zero Members is none.
type Members struct{ members []Member }

// NewMembers are members, in any order; a zero Member among them is a defect. members is read where it is, not
// copied (a list of thousands of sessions is ordered on every change of one): the caller leaves it as it is while it
// uses the Members.
func NewMembers(members []Member) Members {
	for _, m := range members {
		if m.space == (Space{}) {
			defect.Raise("spaceorder.NewMembers", "the zero Member")
		}
	}
	return Members{members: members}
}

// Spaces are spaces in the order Order decided. The zero Spaces is none.
type Spaces struct{ spaces []standing }

// standing is one space where it stands: its urgency and the time it sorts by.
type standing struct {
	space   Space
	urgency Urgency
	at      instant.Instant
}

// SpacesVisitor is told each space in order, with its urgency (the most urgent of its Agents') and the time it sorts
// by among spaces as urgent (the latest of its Agents', unknown when none says one).
type SpacesVisitor interface {
	VisitPlace(space Space, urgency Urgency, at instant.Instant)
}

// Accept tells v each space, first to last.
func (s Spaces) Accept(v SpacesVisitor) {
	for _, p := range s.spaces {
		v.VisitPlace(p.space, p.urgency, p.at)
	}
}

// Order is the spaces of members that are the Agents list's own running rows, in the Agents list's order (the
// iPhone's SpaceGroup.build): by urgency, the most urgent of each space's members, needs you first, then an unseen
// result, then work, then the others; among spaces as urgent the most recent first, by the latest time its members
// sort by (a working one's start of work, any other's last update); then by "<machine>/<group>" as text, "-" for no
// group. A pinned Agent counts for no space, as the iPhone draws it among the pinned Agents; a pinned space keeps its
// place, the client drawing it first. Muting changes nothing: a muted Agent's turn counts as any other's, as on the
// iPhone. A space whose members are all folded, apart, stopped or pinned is not one of them.
func Order(members Members) Spaces {
	var out []standing
	at := map[Space]int{}
	for _, m := range members.members {
		if !m.counts() {
			continue
		}
		i, ok := at[m.space]
		if !ok {
			i = len(out)
			at[m.space] = i
			out = append(out, standing{space: m.space, urgency: m.urgency(), at: m.at()})
			continue
		}
		if u := m.urgency(); u.urgency < out[i].urgency.urgency {
			out[i].urgency = u
		}
		if t := m.at(); later(t, out[i].at) {
			out[i].at = t
		}
	}
	slices.SortStableFunc(out, compare)
	return Spaces{spaces: out}
}

// compare is the order of two spaces: urgency, then the latest first, then their ties as text.
func compare(a, b standing) int {
	if c := cmp.Compare(a.urgency.urgency, b.urgency.urgency); c != 0 {
		return c
	}
	switch {
	case later(a.at, b.at):
		return -1
	case later(b.at, a.at):
		return 1
	}
	return strings.Compare(a.space.tie(), b.space.tie())
}

// later says whether a is after b, an unknown time being before every known one (the iPhone's distantPast).
func later(a, b instant.Instant) bool {
	switch {
	case !a.Known():
		return false
	case !b.Known():
		return true
	}
	return b.Before(a)
}
