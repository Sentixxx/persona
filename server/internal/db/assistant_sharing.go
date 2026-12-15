package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Share target kinds persisted in agent_shares.target_kind and share_revocation_audit.target_kind.
const (
	ShareTargetAgent     = "agent"
	ShareTargetAssistant = "assistant"
)

func (d *DB) IsPhysicalShareSegment(ctx context.Context, machine, session string) (bool, error) {
	var segment bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM conversation_segments
		WHERE machine_id=$1 AND session_id=$2 AND (logical_machine<>$1 OR logical_session<>$2))`,
		machine, session).Scan(&segment)
	return segment, err
}

func (t *ShareTx) AssistantShareAvailable(machine, session string) error {
	var deleted bool
	err := t.tx.QueryRow(t.ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key=$1 AND value ? $2)`,
		ConversationDeletionsKey, conversationDeletionKey(machine, session)).Scan(&deleted)
	if deleted {
		return ErrConversationDeleted
	}
	return err
}

func (t *ShareTx) Setting(ctx context.Context, key string, out any) (bool, error) {
	return readSetting(ctx, t.tx, "settings", key, out)
}

func (t *ShareTx) AssistantShareConversation(machine, session string) (*LogicalConversation, error) {
	deleted, err := conversationDeletedID(t.ctx, t.tx, session)
	if err != nil {
		return nil, err
	}
	if deleted {
		return nil, ErrConversationDeleted
	}
	return readLogicalConversation(t.ctx, t.tx, machine, session)
}

func (t *ShareTx) ConsumeAssistantPreview(id, actor string) error {
	tag, err := t.tx.Exec(t.ctx, `DELETE FROM agent_share_objects WHERE id=$1 AND kind='preview'
		AND actor=$2 AND expires_at>statement_timestamp()`, id, actor)
	if err == nil && tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return err
}

// AssistantShareReceipt records the exact sanitized owner-typed text captured at
// message entry before workspace, snapshot, or relay wrapping.
type AssistantShareReceipt struct {
	MachineID      string
	SessionID      string
	ClientMsgID    string
	ItemID         string
	OwnerTypedText string
	ContentDigest  string
	CreatedAt      time.Time
}

func (r AssistantShareReceipt) OwnerDigest(auth devicewire.AssistantShareAuthority) string {
	if auth.Issuer == "" || auth.Manager == "" || auth.OwnerSubject == "" || auth.BindingRevision < 1 {
		return ""
	}
	data, _ := json.Marshal([]any{"assistant-owner-v1", auth, r.MachineID, r.SessionID, r.ClientMsgID, r.OwnerTypedText})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ShareRevocationAudit records one append-only administrator revocation event for
// either an Agent-session share or an assistant conversation share.
type ShareRevocationAudit struct {
	AuditID       string
	Issuer        string
	ShareID       string
	TargetKind    string
	OwnerSubject  string
	Revision      int64
	Administrator string
	Reason        string
	CreatedAt     time.Time
}

// ConversationShareItem is one persisted ledger row together with its exact raw
// payload bytes so per-segment cryptographic frontiers hash stored bytes verbatim.
type ConversationShareItem struct {
	ItemID      string
	Seq         int
	Position    int
	Complete    bool
	SourceBytes int
	RawPayload  []byte
	Item        proto.Item
}

func normalizeShareTargetKind(kind string) string {
	if kind == ShareTargetAssistant {
		return ShareTargetAssistant
	}
	return ShareTargetAgent
}

// PutAssistantShareReceipt persists an owner-typed text receipt write-once per
// (machine_id, session_id, client_msg_id). Duplicate deliveries leave the first
// recorded text untouched.
func (d *DB) PutAssistantShareReceipt(ctx context.Context, r AssistantShareReceipt) error {
	if r.MachineID == "" || r.SessionID == "" || r.ClientMsgID == "" || len(r.ContentDigest) != 64 {
		return errors.New("invalid assistant share receipt")
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, r.MachineID, r.SessionID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO assistant_share_receipts (machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (machine_id, session_id, client_msg_id) DO NOTHING`,
			r.MachineID, r.SessionID, r.ClientMsgID, r.ItemID, r.OwnerTypedText, r.ContentDigest)
		return err
	})
}

// AssistantShareReceipts returns recorded owner-typed text receipts for one
// conversation in creation order.
func (d *DB) AssistantShareReceipts(ctx context.Context, machine, session string) ([]AssistantShareReceipt, error) {
	if machine == "" || session == "" {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest, created_at
		 FROM assistant_share_receipts
		 WHERE machine_id = $1 AND session_id = $2
		 ORDER BY created_at, client_msg_id
		 LIMIT 10001`, machine, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantShareReceipt, error) {
		var rec AssistantShareReceipt
		err := r.Scan(&rec.MachineID, &rec.SessionID, &rec.ClientMsgID, &rec.ItemID, &rec.OwnerTypedText, &rec.ContentDigest, &rec.CreatedAt)
		return rec, err
	})
}

// RecordShareRevocationAudit appends an administrator share-revocation audit row
// inside the same transaction that revokes the share.
func (t *ShareTx) RecordShareRevocationAudit(issuer, shareID, targetKind, ownerSubject string, revision int64, administrator, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if issuer == "" || shareID == "" || ownerSubject == "" || revision < 1 || administrator == "" || reason == "" || len(reason) > 1000 {
		return "", errors.New("invalid share revocation audit")
	}
	var auditID string
	err := t.tx.QueryRow(t.ctx,
		`INSERT INTO share_revocation_audit (issuer, share_id, target_kind, owner_subject, revision, administrator, reason)
		 VALUES ($1, $2, $3, $4::uuid, $5, $6, $7)
		 RETURNING audit_id::text`,
		issuer, shareID, normalizeShareTargetKind(targetKind), ownerSubject, revision, administrator, reason).Scan(&auditID)
	return auditID, err
}

// ShareRevocationAudits returns revocation audit entries for one share ordered newest first.
func (d *DB) ShareRevocationAudits(ctx context.Context, issuer, shareID string) ([]ShareRevocationAudit, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT audit_id::text, issuer, share_id, target_kind, owner_subject::text, revision, administrator, reason, created_at
		 FROM share_revocation_audit
		 WHERE issuer = $1 AND share_id = $2
		 ORDER BY created_at DESC, revision DESC, audit_id DESC
		 LIMIT 100`, issuer, shareID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ShareRevocationAudit, error) {
		var a ShareRevocationAudit
		err := r.Scan(&a.AuditID, &a.Issuer, &a.ShareID, &a.TargetKind, &a.OwnerSubject, &a.Revision, &a.Administrator, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// ConversationItemsForShare reads all persisted items of one segment generation in
// (after, through] in canonical (seq, position, item_id) order together with exact
// raw payload bytes. A changed generation fails closed with ErrConversationHistoryChanged.
func (d *DB) ConversationItemsForShare(ctx context.Context, machine, session, history string, after, through int) ([]ConversationShareItem, error) {
	if through <= after {
		return []ConversationShareItem{}, nil
	}
	var out []ConversationShareItem
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var current string
		if err := tx.QueryRow(ctx, `SELECT history FROM conversation_histories WHERE machine_id = $1 AND session_id = $2`, machine, session).Scan(&current); err != nil {
			return err
		}
		if current != history {
			return ErrConversationHistoryChanged
		}
		rows, err := tx.Query(ctx,
			`SELECT item_id, seq, position, complete, source_bytes, payload
			 FROM conversation_items
			 WHERE machine_id = $1 AND session_id = $2 AND seq > $3 AND seq <= $4
			 ORDER BY seq, position, item_id
			 LIMIT 20001`, machine, session, after, through)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row ConversationShareItem
			if err := rows.Scan(&row.ItemID, &row.Seq, &row.Position, &row.Complete, &row.SourceBytes, &row.RawPayload); err != nil {
				return err
			}
			if err := json.Unmarshal(row.RawPayload, &row.Item); err != nil {
				return err
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	return out, err
}

func patchShareMetaJSON(raw json.RawMessage, mutate func(meta map[string]any)) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	meta, _ := doc["Meta"].(map[string]any)
	if meta == nil {
		return raw, nil
	}
	mutate(meta)
	doc["Meta"] = meta
	out, err := json.Marshal(doc)
	return out, err
}

func bumpJSONInt64(meta map[string]any, key string) {
	switch v := meta[key].(type) {
	case float64:
		meta[key] = int64(v) + 1
	case int64:
		meta[key] = v + 1
	default:
		meta[key] = int64(1)
	}
}

// revokeConversationSharesTx atomically revokes every active assistant share for
// (machine, session) inside an enclosing deletion transaction, using the same
// sharing advisory lock so concurrent share reads/writes serialize cleanly.
func revokeConversationSharesTx(ctx context.Context, tx pgx.Tx, machine, session string) (int, error) {
	if machine == "" || session == "" {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(35713604)`); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx,
		`SELECT id, header, body
		 FROM agent_shares
		 WHERE target_kind = $1 AND active AND machine = $2 AND session_id = $3
		 FOR UPDATE`, ShareTargetAssistant, machine, session)
	if err != nil {
		return 0, err
	}
	type pending struct {
		id           string
		header, body json.RawMessage
	}
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.header, &p.body); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(list) == 0 {
		return 0, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mutate := func(meta map[string]any) {
		meta["status"] = "revoked"
		meta["publication_status"] = "frozen"
		meta["include_future"] = false
		meta["pause_reason"] = nil
		bumpJSONInt64(meta, "revision")
		meta["updated_at"] = now
	}
	for _, p := range list {
		header, err := patchShareMetaJSON(p.header, mutate)
		if err != nil {
			return 0, err
		}
		body, err := patchShareMetaJSON(p.body, mutate)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx,
			`WITH revoked AS (
			 UPDATE agent_shares SET active = false, live = false, token_sealed = '', header = $2, body = $3 WHERE id = $1
			 RETURNING *)
			 INSERT INTO share_revocation_audit (issuer, share_id, target_kind, owner_subject, revision, administrator, reason)
			 SELECT issuer, id, target_kind, subject, (body #>> '{Meta,revision}')::bigint, 'system', 'conversation_deleted'
			 FROM revoked`,
			p.id, header, body); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// pauseConversationSharesTx pauses include_future publication on every live active
// assistant share for (machine, session) inside an enclosing transaction.
func pauseConversationSharesTx(ctx context.Context, tx pgx.Tx, machine, session, reason string) (int, error) {
	if machine == "" || session == "" || reason == "" {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(35713604)`); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx,
		`SELECT id, header, body
		 FROM agent_shares
		 WHERE target_kind = $1 AND active AND live AND machine = $2 AND session_id = $3
		 FOR UPDATE`, ShareTargetAssistant, machine, session)
	if err != nil {
		return 0, err
	}
	type pending struct {
		id           string
		header, body json.RawMessage
	}
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.header, &p.body); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(list) == 0 {
		return 0, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mutate := func(meta map[string]any) {
		meta["publication_status"] = "paused"
		meta["pause_reason"] = reason
		bumpJSONInt64(meta, "content_version")
		meta["updated_at"] = now
	}
	paused := 0
	for _, p := range list {
		header, err := patchShareMetaJSON(p.header, mutate)
		if err != nil {
			return 0, err
		}
		body, err := patchShareMetaJSON(p.body, mutate)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE agent_shares SET live = false, header = $2, body = $3 WHERE id = $1`,
			p.id, header, body); err != nil {
			return 0, err
		}
		paused++
	}
	return paused, nil
}

// PauseConversationShares pauses include_future publication on every live active
// assistant share for (machine, session), retaining all sealed history unchanged.
func (d *DB) PauseConversationShares(ctx context.Context, machine, session, reason string) (int, error) {
	if machine == "" || session == "" || reason == "" {
		return 0, nil
	}
	paused := 0
	err := d.ShareTransaction(ctx, func(t *ShareTx) error {
		var err error
		paused, err = pauseConversationSharesTx(t.ctx, t.tx, machine, session, reason)
		return err
	})
	return paused, err
}
