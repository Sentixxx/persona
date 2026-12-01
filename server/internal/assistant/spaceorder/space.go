package spaceorder

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Machine is the computer a space is on. The zero Machine is no computer; ParseSpace never makes one.
type Machine struct{ machine string }

// Wire is the computer's id as the wire carries it. Adapters only.
func (m Machine) Wire() string { return m.machine }

// Group is a space's id on its computer: its Agents' space_id, else their workspace_id (the list's group attribute).
// The zero Group is no space, a real group: the computer's Agents in none.
type Group struct{ group string }

// Wire is the group as the wire carries it, "" for none. Adapters only.
func (g Group) Wire() string { return g.group }

// Space is one computer's space. It is comparable, so it keys maps. The zero Space is no space; ParseSpace never makes
// one, and every method raises a defect on it.
type Space struct {
	machine Machine
	group   Group
}

// SpaceVisitor is told a space's computer and group.
type SpaceVisitor interface {
	VisitSpace(machine Machine, group Group)
}

// ParseSpace is the space group names on machine, "" for the computer's Agents in no space; an empty machine is
// invalid.
func ParseSpace(machine, group string) (out outcome.Of[Space, Fail]) {
	var parts []fail.Invalid
	parts = wrong(parts, machine != "", "spaceorder.space.no_machine", "machine")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Space{machine: Machine{machine: machine}, group: Group{group: group}})
}

// Accept tells v the space; the zero Space is a defect.
func (s Space) Accept(v SpaceVisitor) {
	s.known("spaceorder.Space.Accept")
	v.VisitSpace(s.machine, s.group)
}

// known raises a defect on the zero Space.
func (s Space) known(op string) {
	if s.machine.machine == "" {
		defect.Raise(op, "the zero Space")
	}
}

// tie is what a space sorts by among spaces as urgent and as recent: "<machine>/<group>", "-" standing for no group,
// compared as text (the iPhone's SpaceGroup id).
func (s Space) tie() string {
	group := s.group.group
	if group == "" {
		group = "-"
	}
	return s.machine.machine + "/" + group
}
