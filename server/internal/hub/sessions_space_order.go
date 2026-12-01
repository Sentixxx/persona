package hub

import (
	"cmp"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// The Agents list's space order (with_space_order=1, featureSessionsSpaceOrder; docs/protocol/agent-states.md "Space
// order"): each manager orders its computers' spaces by the iPhone's rule (assistant/spaceorder) and tells them with
// each computer's list (assistantwire.FleetSessions.Spaces), each with a key. The hub keeps every computer's last, and
// a page that asks gets the spaces of the computers it covers ordered by those keys, byte by byte: it merges the
// managers' order across computers and managers, and decides nothing of it (docs/server/architecture.md "The hub is
// only a communication center").

// spaceRef is one space of the order: its computer, and the group attribute (space_id, else workspace_id) that the
// list's space= filter and the catalog's spaces name it by, "" for the computer's Agents in no space.
type spaceRef struct {
	MachineID string `json:"machine_id"`
	ID        string `json:"id"`
}

// spaceOrderedPage is a page with the space order beside it, and its counts when with_counts=1 asked for them too.
type spaceOrderedPage struct {
	sessionlist.Page
	Counts     *sessionlist.Counts `json:"counts,omitempty"`
	SpaceOrder []spaceRef          `json:"space_order"`
}

// spaceOrderAsked says whether a page read asks for the space order: with_space_order once, 1 or true; 0, false and
// no key are no; the key repeated or another value is invalid_query.
func spaceOrderAsked(q url.Values) (bool, error) {
	values, asked := q["with_space_order"]
	if !asked {
		return false, nil
	}
	if len(values) != 1 {
		return false, errors.New("with_space_order must have exactly one value")
	}
	switch values[0] {
	case "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	}
	return false, errors.New("with_space_order must be true, false, 1, or 0")
}

// keepSpaces keeps machine's spaces as its manager told them with its list, and says whether they changed.
func (h *Hub) keepSpaces(machine string, spaces []assistantwire.FleetSpace) bool {
	f := &h.reported
	f.mu.Lock()
	defer f.mu.Unlock()
	changed := !slices.Equal(f.spaces[machine], spaces)
	if f.spaces == nil {
		f.spaces = map[string][]assistantwire.FleetSpace{}
	}
	f.spaces[machine] = spaces // none from an older manager, or when nothing there runs
	return changed
}

// listRevision is the paged list's revision now.
func (h *Hub) listRevision() string {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	return h.listCache.index.Revision()
}

// spaceOrderHint tells the list-mode apps that the space order changed while no row did: a sessions_list hint with
// "space_order": true, which an app that reads the order reads again on even at a revision it holds (a pin moves
// spaces without changing a row). An app that does not read the order holds the revision and reads nothing. A change
// that also changes rows needs none: its own hint, of a new revision, has the order read again.
func (h *Hub) spaceOrderHint() {
	hint := appendJSONID(append(make([]byte, 0, 96), `{"revision":`...), h.listRevision())
	hint = append(hint, `,"space_order":true,"type":"sessions_list"}`...)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.listMode {
			c.queue(hint)
		}
	}
}

// spaceOrder is the Agents list's spaces on the computers a page covers (its machine_id, its manager, an extension
// token's own computers when they are not all of them: limited), in the order of the keys their managers told; a
// computer the hub no longer has is none of them. Never nil.
func (h *Hub) spaceOrder(opts sessionlist.Options, own []string, limited bool) []spaceRef {
	type told struct {
		machine string
		space   assistantwire.FleetSpace
	}
	var all []told
	f := &h.reported
	f.mu.Lock()
	for mid, spaces := range f.spaces {
		for _, sp := range spaces {
			all = append(all, told{machine: mid, space: sp})
		}
	}
	f.mu.Unlock()
	covered := map[string]bool{}
	covers := func(mid string) bool {
		c, ok := covered[mid]
		if !ok {
			c = h.localMachine(mid) != nil && (opts.Machine == "" || mid == opts.Machine) &&
				(opts.Manager == "" || h.machineOwner(mid) == opts.Manager) && (!limited || slices.Contains(own, mid))
			covered[mid] = c
		}
		return c
	}
	all = slices.DeleteFunc(all, func(t told) bool { return !covers(t.machine) })
	slices.SortFunc(all, func(a, b told) int {
		return cmp.Or(strings.Compare(a.space.Key, b.space.Key), strings.Compare(a.machine, b.machine),
			strings.Compare(a.space.Group, b.space.Group))
	})
	out := make([]spaceRef, 0, len(all))
	for _, t := range all {
		out = append(out, spaceRef{MachineID: t.machine, ID: t.space.Group})
	}
	return out
}
