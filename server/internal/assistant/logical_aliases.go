package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
)

// Physical equivalence comes from authenticated device configuration, never
// node-supplied logical identities or the public transport projection.
func (s *Service) physicalSameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	machineA, _ := s.resolvePhysicalMachine(a)
	machineB, _ := s.resolvePhysicalMachine(b)
	return machineA == machineB
}

func (s *Service) physicalAliases(machine string) []string {
	_, aliases := s.resolvePhysicalMachine(machine)
	return aliases
}

func (s *Service) resolvePhysicalMachine(machine string) (string, []string) {
	out := []string{machine}
	canonical := machine
	if d := s.physicalDevices(); d != nil {
		if fleet, ok := d.(interface {
			ResolvePhysicalMachine(string) (string, []string)
		}); ok {
			return fleet.ResolvePhysicalMachine(machine)
		}
		canonical = d.Canonical(machine)
		out = append(out, canonical)
		if aliases, ok := d.(interface{ PhysicalAliases(string) []string }); ok {
			out = append(out, aliases.PhysicalAliases(canonical)...)
		}
	}
	slices.Sort(out)
	return canonical, slices.Compact(out)
}

// Read every physical alias authoritatively. Even an exact match must not hide
// a conflicting root after devices were absorbed. Ambiguity fails closed.
func (s *Service) physicalLogicalConversation(ctx context.Context, st logicalConversationStore, machine, session string) (*db.LogicalConversation, error) {
	var found *db.LogicalConversation
	for _, alias := range s.physicalAliases(machine) {
		c, err := st.LogicalConversation(ctx, alias, session)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if c.Deleted {
			return nil, db.ErrConversationDeleted
		}
		if found != nil && (found.MachineID != c.MachineID || found.SessionID != c.SessionID) {
			return nil, db.ErrConversationEpoch
		}
		found = c
	}
	return found, nil
}

func (s *Service) physicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	var found *db.LogicalConversation
	for _, alias := range s.physicalAliases(machine) {
		c := index[[2]string{alias, session}]
		if c == nil {
			continue
		}
		if found != nil && (found.MachineID != c.MachineID || found.SessionID != c.SessionID) {
			return nil, db.ErrConversationEpoch
		}
		found = c
	}
	return found, nil
}
