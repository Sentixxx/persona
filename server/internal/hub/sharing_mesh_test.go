package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// setMeshMember makes hub id a current member of h's group whose record names machines (memberRecords).
func setMeshMember(h *Hub, id string, machines ...string) {
	h.mesh.mu.Lock()
	defer h.mesh.mu.Unlock()
	h.mesh.running = true
	if h.mesh.records == nil {
		h.mesh.records = map[string]*hubRecord{}
	}
	if h.mesh.seenAt == nil {
		h.mesh.seenAt = map[string]time.Time{}
	}
	if h.mesh.peers == nil {
		h.mesh.peers = map[string]db.Peer{}
	}
	rec := &hubRecord{HubID: id, Center: h.hubID()}
	for _, mid := range machines {
		rec.Machines = append(rec.Machines, recMachine{ID: mid})
	}
	h.mesh.records[id] = rec
	h.mesh.seenAt[id] = time.Now()
	h.mesh.peers[id] = db.Peer{HubID: id}
}

func TestMeshShareBindingTrustsOnlyCarrierReportedMemberPaths(t *testing.T) {
	h, _, _ := adminTestHub(t)
	h.public.id = "00000000-0000-4000-8000-000000000051"
	const mid = "computer@member"
	m := &Machine{hub: h, cfg: MachineConfig{ID: mid, Kind: viaHub}, derived: true, owner: devicesOwner,
		paths: []pathInfo{{Via: viaHub, HubID: "member-a", ID: "computer"}}}
	h.machines = []*Machine{m}
	h.byID[mid] = m
	setMeshMember(h, "member-a", "computer")

	binding, ok := h.meshShareBinding(mid)
	if !ok || binding != "hub:member-a/computer" {
		t.Fatalf("trusted member path = %q %v", binding, ok)
	}
	before := h.meshShareFingerprint()

	cases := []struct {
		name   string
		change func()
		undo   func()
	}{
		{"reported by another manager", func() { m.owner = "other-manager" }, func() { m.owner = devicesOwner }},
		{"not derived", func() { m.derived = false }, func() { m.derived = true }},
		{"no path", func() { m.paths = nil }, func() { m.paths = []pathInfo{{Via: viaHub, HubID: "member-a", ID: "computer"}} }},
		{"a path not through a member", func() {
			m.paths = append(m.paths, pathInfo{Via: "ssh", HubID: h.hubID(), ID: "elsewhere"})
		}, func() { m.paths = m.paths[:1] }},
		{"a member that does not name it", func() { setMeshMember(h, "member-a", "other") }, func() { setMeshMember(h, "member-a", "computer") }},
		{"an unknown member", func() { m.paths = []pathInfo{{Via: viaHub, HubID: "member-b", ID: "computer"}} },
			func() { m.paths = []pathInfo{{Via: viaHub, HubID: "member-a", ID: "computer"}} }},
		{"in hub.json", func() { h.cfg.Machines = []MachineConfig{{ID: mid}} }, func() { h.cfg.Machines = nil }},
	}
	for _, tc := range cases {
		m.mu.Lock()
		tc.change()
		m.mu.Unlock()
		if b, ok := h.meshShareBinding(mid); ok {
			t.Errorf("%s: trusted with binding %q", tc.name, b)
		}
		m.mu.Lock()
		tc.undo()
		m.mu.Unlock()
	}

	// Another path to the same computer changes the binding, so the authority generation turns over.
	m.mu.Lock()
	m.paths = append(m.paths, pathInfo{Via: viaHub, HubID: "member-b", ID: "computer"})
	m.mu.Unlock()
	setMeshMember(h, "member-b", "computer")
	if binding, ok := h.meshShareBinding(mid); !ok || binding != "hub:member-a/computer\nhub:member-b/computer" {
		t.Fatalf("two member paths = %q %v", binding, ok)
	}
	if h.meshShareFingerprint() == before {
		t.Fatal("a new path left the fingerprint unchanged")
	}
}

func TestShareRouteRefusesUntrustedMeshMachines(t *testing.T) {
	h, _, _ := adminTestHub(t)
	h.public.id = "00000000-0000-4000-8000-000000000052"
	const mid = "computer@member"
	m := &Machine{hub: h, cfg: MachineConfig{ID: mid, Kind: viaHub}, derived: true, owner: devicesOwner,
		paths: []pathInfo{{Via: viaHub, HubID: "member-a", ID: "computer"}}}
	h.machines = []*Machine{m}
	h.byID[mid] = m
	authority := devicewire.ShareAuthority{Issuer: h.hubID(), Machine: mid, Generation: "gen"}
	store := &sharingErrorMemStore{adminOwnerMemStore: newAdminOwnerMemStore(), routes: map[string]db.ShareRoute{
		mid: {Manager: devicesOwner, Handle: []byte("0123456789abcdef"), Authority: authority},
	}}
	ctx := context.Background()

	if _, err := h.shareRoute(ctx, store, mid, devicesOwner); err != errMeshShareUntrusted {
		t.Fatalf("route without a member = %v, want errMeshShareUntrusted", err)
	}
	if len(store.bindings) != 0 {
		t.Fatalf("untrusted mesh machine asked for a bound route: %v", store.bindings)
	}
	setMeshMember(h, "member-a", "computer")
	route, err := h.shareRoute(ctx, store, mid, devicesOwner)
	if err != nil || route.Authority != authority || store.bindings[mid] != "hub:member-a/computer" {
		t.Fatalf("trusted route = %+v %v bindings=%v", route, err, store.bindings)
	}
	// The carrier's hand-over carries it; any other manager's does not.
	if got := h.devicesConfigFor("other-manager").ShareAuthorities[mid]; got != (devicewire.ShareAuthority{}) {
		t.Fatalf("another manager was handed mesh authority %+v", got)
	}
}
