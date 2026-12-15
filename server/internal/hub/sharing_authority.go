package hub

import (
	"context"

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
