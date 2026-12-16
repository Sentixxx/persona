package hub

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type shareRoutingStore interface {
	ShareRouting(context.Context, string, string, string) (db.ShareRoute, error)
	RetireShareMachine(context.Context, string, string) error
	ShareManagerByHandle(context.Context, []byte) (string, error)
	VerifyShareAuthority(context.Context, string, devicewire.ShareAuthority) error
}

type managerShareHandleStore interface {
	EnsureManagerShareHandle(context.Context, string) ([]byte, error)
}

type managerOwnerStore interface {
	AdmitManagerOwner(context.Context, db.ManagerOwnerBinding) (func(), error)
	ManagerOwnerBindings(context.Context, string) ([]db.ManagerOwnerBinding, error)
	ManagerOwnerBindingByID(context.Context, string, string) (*db.ManagerOwnerBinding, error)
	ManagerOwnerWasUnbound(context.Context, string, string, string) (bool, error)
	VerifyManagerOwnerBinding(context.Context, string, string, string) (int64, bool, error)
	BindManagerOwner(context.Context, string, string, string, string, string, int64) (db.ManagerOwnerBinding, error)
	UnbindManagerOwner(context.Context, string, string, string, string, int64) (db.ManagerOwnerBinding, error)
	OwnerSubjectActiveCredentials(context.Context, string, string) ([]string, error)
}

type managerOwnerAutoBindStore interface {
	EnsureSingleOwnerBuiltinManagerBinding(context.Context, string, string, db.OwnerBinding) (*db.ManagerOwnerBinding, error)
}

// shareBoundRoutingStore issues authority for a machine whose id stands for a verified path (db.ShareRoutingBound).
type shareBoundRoutingStore interface {
	ShareRoutingBound(context.Context, string, string, string, string) (db.ShareRoute, error)
}

// errMeshShareUntrusted: a mesh member's computer this hub cannot vouch for, so it issues no sharing authority.
var errMeshShareUntrusted = errors.New("mesh machine has no trusted sharing path")

// meshShareBinding is the path a mesh member's computer stands for when this hub (the center) may issue sharing
// authority for it, and false otherwise. Only the carrier reports such a computer (ownership.go), so the hub trusts
// its id only while every way to it is through a member that names that computer in its current record; the binding
// names those ways, so the id reassigned to another computer starts a new authority generation.
func (h *Hub) meshShareBinding(mid string) (string, bool) {
	if mid == "" || h.isMember() || h.knownEntry(mid) != nil || h.machineUntrusted(mid) {
		return "", false
	}
	carrier := h.devicesOwner()
	if h.machineOwner(mid) != carrier {
		return "", false
	}
	m := h.localMachine(mid)
	if m == nil {
		return "", false
	}
	m.mu.Lock()
	derived, owner, paths := m.derived, m.owner, slices.Clone(m.paths)
	m.mu.Unlock()
	if !derived || owner != carrier || len(paths) == 0 {
		return "", false
	}
	members := map[string]*hubRecord{}
	for _, r := range h.memberRecords() {
		members[r.HubID] = r
	}
	keys := make([]string, 0, len(paths))
	for _, p := range paths {
		r := members[p.HubID]
		if p.Via != viaHub || p.ID == "" || r == nil || !slices.ContainsFunc(r.Machines, func(rm recMachine) bool { return rm.ID == p.ID }) {
			return "", false
		}
		keys = append(keys, "hub:"+p.HubID+"/"+p.ID)
	}
	slices.Sort(keys)
	return strings.Join(slices.Compact(keys), "\n"), true
}

// shareRoute is machine's sharing route for manager: the roster's for any machine but a mesh member's, which gets one
// only while meshShareBinding vouches for it, bound to its path.
func (h *Hub) shareRoute(ctx context.Context, store shareRoutingStore, machine, manager string) (db.ShareRoute, error) {
	if m := h.localMachine(machine); m == nil || !m.isDerivedMachine() || h.knownEntry(machine) != nil {
		return store.ShareRouting(ctx, h.hubID(), machine, manager)
	}
	binding, ok := h.meshShareBinding(machine)
	bound, can := store.(shareBoundRoutingStore)
	if !ok || !can {
		return db.ShareRoute{}, errMeshShareUntrusted
	}
	return bound.ShareRoutingBound(ctx, h.hubID(), machine, manager, binding)
}

// meshShareFingerprint names the mesh members' computers the hub vouches for and their paths: when it changes, the
// carrier's hand-over (its share authorities) changes too.
func (h *Hub) meshShareFingerprint() string {
	var out []string
	for _, m := range h.machinesNow() {
		if !m.isDerivedMachine() {
			continue
		}
		if binding, ok := h.meshShareBinding(m.cfg.ID); ok {
			out = append(out, m.cfg.ID+"="+binding)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func (h *Hub) shareRoutingStore() shareRoutingStore { s, _ := h.store.(shareRoutingStore); return s }
func (h *Hub) managerShareHandleStore() managerShareHandleStore {
	s, _ := h.store.(managerShareHandleStore)
	return s
}
func (h *Hub) managerOwnerStore() managerOwnerStore { s, _ := h.store.(managerOwnerStore); return s }

func (h *Hub) assistantReceiptAuthority(ctx context.Context, manager string, caller devicewire.Caller) *devicewire.AssistantShareAuthority {
	store, ok := h.store.(interface {
		AssistantReceiptAuthority(context.Context, string, devicewire.Caller) (*devicewire.AssistantShareAuthority, error)
	})
	if !ok || h.isMember() || h.sharingOrigin() == "" || h.cfg.Sharing == nil || !h.cfg.Sharing.Assistant || caller.Issuer != h.hubID() {
		return nil
	}
	auth, err := store.AssistantReceiptAuthority(ctx, manager, caller)
	if err != nil {
		return nil
	}
	return auth
}

func (h *Hub) verifyAssistantBinding(ctx context.Context, conn *busConn, auth devicewire.AssistantShareAuthority) (bool, error) {
	store := h.managerOwnerStore()
	if store == nil || h.isMember() || h.sharingOrigin() == "" || h.cfg.Sharing == nil || !h.cfg.Sharing.Assistant ||
		conn == nil || conn.ident.ID != string(auth.Manager) || string(auth.Issuer) != h.hubID() || auth.BindingRevision < 1 {
		return false, nil
	}
	revision, verified, err := store.VerifyManagerOwnerBinding(ctx, h.hubID(), conn.ident.ID, string(auth.OwnerSubject))
	return verified && revision == auth.BindingRevision, err
}

func init() {
	handleTypedBus(devicewire.VerifyAssistantBindingMethod, "invalid assistant binding: ", (*Hub).verifyAssistantBinding)
}
func (h *Hub) retireShareMachine(ctx context.Context, id string) error {
	if s := h.shareRoutingStore(); s != nil {
		return s.RetireShareMachine(ctx, h.hubID(), id)
	}
	return nil
}
