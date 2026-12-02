package devices

import (
	"slices"
	"testing"
)

func TestPhysicalAliasesFollowCurrentFleetAbsorption(t *testing.T) {
	d := newTestDevices(t)
	owner := summaryMachine(d, "computer", "ssh", "", true)
	alias := summaryMachine(d, "former-entry", kindLink, "", false)
	d.addEntry(owner)
	d.addEntry(alias)
	d.fleet.mu.Lock()
	d.fleet.init()
	d.fleet.absorbed[alias] = owner
	d.fleet.mu.Unlock()
	for _, id := range []string{"computer", "former-entry"} {
		if got := d.PhysicalAliases(id); !slices.Equal(got, []string{"computer", "former-entry"}) {
			t.Fatalf("aliases(%s): %v", id, got)
		}
	}
	d.fleet.mu.Lock()
	delete(d.fleet.absorbed, alias)
	d.fleet.mu.Unlock()
	if got := d.PhysicalAliases("computer"); !slices.Equal(got, []string{"computer"}) {
		t.Fatalf("stale absorption: %v", got)
	}
	if got := d.PhysicalAliases("unknown"); !slices.Equal(got, []string{"unknown"}) {
		t.Fatalf("unknown machine: %v", got)
	}
}

func TestResolvePhysicalMachineKeepsRemovedAlias(t *testing.T) {
	d := newTestDevices(t)
	owner := summaryMachine(d, "computer", "ssh", "", true)
	d.addEntry(owner)
	d.fleet.mu.Lock()
	d.fleet.init()
	d.fleet.uids["cfg:computer"] = "known-computer"
	d.fleet.uids["cfg:former-entry"] = "known-computer"
	d.fleet.uids["cfg:another"] = "different-computer"
	d.fleet.mu.Unlock()
	for _, id := range []string{"computer", "former-entry"} {
		canonical, aliases := d.ResolvePhysicalMachine(id)
		if canonical != "computer" || !slices.Equal(aliases, []string{"computer", "former-entry"}) {
			t.Fatalf("resolve %q: %q %v", id, canonical, aliases)
		}
	}
	if canonical, aliases := d.ResolvePhysicalMachine("another"); canonical != "another" || !slices.Equal(aliases, []string{"another"}) {
		t.Fatalf("unrelated removed entry: %q %v", canonical, aliases)
	}
	// A new current entry using the same ID is separate until verified by fleet absorption.
	d.addEntry(summaryMachine(d, "former-entry", kindLink, "", false))
	if canonical, aliases := d.ResolvePhysicalMachine("former-entry"); canonical != "former-entry" || !slices.Equal(aliases, []string{"former-entry"}) {
		t.Fatalf("active unabsorbed entry: %q %v", canonical, aliases)
	}
}
