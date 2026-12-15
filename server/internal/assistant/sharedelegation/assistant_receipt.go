package sharedelegation

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AssistantReceiptStore persists write-once owner-typed text receipts for assistant sharing.
type AssistantReceiptStore interface {
	PutAssistantShareReceipt(ctx context.Context, r db.AssistantShareReceipt) error
}

// RecordAssistantOwnerText extracts sanitized owner-typed text before workspace or
// context wrapping and records it write-once into assistant_share_receipts.
// Pure forwards, empty messages, and messages with unclosed structural tags fail closed
// and write no receipt.
func RecordAssistantOwnerText(ctx context.Context, store any, machine, session, clientMsgID, rawText string, caller *devicewire.Caller, auth *devicewire.AssistantShareAuthority) bool {
	if caller == nil || auth == nil || caller.Kind != "device" || caller.CredentialID == "" || caller.AdmissionID == "" ||
		caller.BindingRevision < 1 || caller.Issuer == "" || caller.OwnerSubject == "" || auth.BindingRevision < 1 || auth.Manager == "" ||
		string(auth.OwnerSubject) != caller.OwnerSubject || string(auth.Issuer) != caller.Issuer {
		return false
	}
	if machine == "" || session == "" || clientMsgID == assistantshare.FirstTurnReceiptKey || strings.TrimSpace(rawText) == "" {
		return false
	}
	rs, ok := store.(AssistantReceiptStore)
	if !ok || rs == nil {
		return false
	}
	clean, _, ok := assistantshare.PrepareOwnerTypedReceipt(rawText)
	if !ok {
		return false
	}
	if clientMsgID == "" {
		clientMsgID = assistantshare.FirstTurnReceiptKey
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	receipt := db.AssistantShareReceipt{
		MachineID:      machine,
		SessionID:      session,
		ClientMsgID:    clientMsgID,
		OwnerTypedText: clean,
	}
	receipt.ContentDigest = receipt.OwnerDigest(*auth)
	return rs.PutAssistantShareReceipt(wctx, receipt) == nil
}

// HasOwnerMessageContent reports whether an app send carries non-empty text or images.
func HasOwnerMessageContent(text string, images any) bool {
	if strings.TrimSpace(text) != "" {
		return true
	}
	switch imgs := images.(type) {
	case []proto.Image:
		return len(imgs) > 0
	case []any:
		return len(imgs) > 0
	}
	return false
}
