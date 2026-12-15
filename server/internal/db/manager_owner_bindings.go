package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Audit actions persisted in manager_owner_binding_audit.
const (
	ManagerBindingActionBound          = "bound"
	ManagerBindingActionRebound        = "rebound"
	ManagerBindingActionConfirmed      = "binding_confirmed"
	ManagerBindingActionUnbound        = "unbound"
	ManagerBindingActionManagerRemoved = "manager_removed"

	// BuiltinAssistantManagerID is the fixed bus identity of the built-in assistant manager.
	BuiltinAssistantManagerID = "assistant"

	// ManagerBindingActorAuto records automatic single-owner binding in manager_owner_bindings.bound_by
	// and manager_owner_binding_audit.administrator.
	ManagerBindingActorAuto = "system:auto"

	// ManagerBindingReasonAuto is recorded in manager_owner_binding_audit when the hub automatically
	// binds the built-in assistant manager on a single-owner hub.
	ManagerBindingReasonAuto = "Automatically bound built-in assistant to the sole sharing owner"
)

// ManagerOwnerBinding binds a registered manager (assistant) to one trusted
// sharing owner subject under its enrolling hub authority.
type ManagerOwnerBinding struct {
	ManagerID string    `json:"manager_id"`
	Issuer    string    `json:"-"`
	Subject   string    `json:"owner_subject"`
	Revision  int64     `json:"binding_revision"`
	BoundBy   string    `json:"bound_by,omitempty"`
	BoundAt   time.Time `json:"bound_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ManagerOwnerBindingAudit is one append-only administrator or roster lifecycle
// audit event for a manager owner binding.
type ManagerOwnerBindingAudit struct {
	AuditID       string    `json:"audit_id"`
	Issuer        string    `json:"issuer"`
	ManagerID     string    `json:"manager_id"`
	Subject       string    `json:"owner_subject"`
	Revision      int64     `json:"revision"`
	Action        string    `json:"action"`
	Administrator string    `json:"administrator"`
	Reason        string    `json:"reason"`
	CreatedAt     time.Time `json:"created_at"`
}

// ManagerOwnerBindings returns every live manager-to-owner binding for issuer.
func (d *DB) ManagerOwnerBindings(ctx context.Context, issuer string) ([]ManagerOwnerBinding, error) {
	if issuer == "" {
		return []ManagerOwnerBinding{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT m.manager_id, m.issuer, m.subject::text, m.revision, m.bound_by, m.bound_at, m.updated_at
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1
		 ORDER BY m.manager_id`, issuer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ManagerOwnerBinding, error) {
		var b ManagerOwnerBinding
		err := r.Scan(&b.ManagerID, &b.Issuer, &b.Subject, &b.Revision, &b.BoundBy, &b.BoundAt, &b.UpdatedAt)
		return b, err
	})
}

// ManagerOwnerBindingByID reads the live owner binding for one manager under issuer.
// Returns (nil, nil) when the manager has no active binding.
func (d *DB) ManagerOwnerBindingByID(ctx context.Context, issuer, managerID string) (*ManagerOwnerBinding, error) {
	if issuer == "" || managerID == "" {
		return nil, nil
	}
	var b ManagerOwnerBinding
	err := d.pool.QueryRow(ctx,
		`SELECT m.manager_id, m.issuer, m.subject::text, m.revision, m.bound_by, m.bound_at, m.updated_at
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1 AND m.manager_id = $2`, issuer, managerID).
		Scan(&b.ManagerID, &b.Issuer, &b.Subject, &b.Revision, &b.BoundBy, &b.BoundAt, &b.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// EnsureSingleOwnerBuiltinManagerBinding resolves managerID's active owner binding under issuer,
// automatically binding the built-in assistant manager when all of the following hold:
//   - managerID is the built-in assistant manager ("assistant") and has no existing binding;
//   - issuer has exactly one owner_subjects row;
//   - bus_identities has exactly one registered manager (role = 'manager'), which is "assistant";
//   - the device is enrolled to that owner and the manager has no binding history.
//
// Existing bindings are never altered. Eligibility checks and insertion run inside a locked
// transaction (SHARE locks on owner_subjects and bus_identities, serialized by an issuer advisory
// lock) so concurrent owner creation, manager registration, or admin bind/unbind cannot race.
// Returns (nil, nil) when managerID remains unbound.
func (d *DB) EnsureSingleOwnerBuiltinManagerBinding(ctx context.Context, issuer, managerID string, owner OwnerBinding) (*ManagerOwnerBinding, error) {
	if issuer == "" || managerID == "" || owner.Subject == nil || owner.Revoked || owner.Issuer != issuer || owner.Revision < 1 || owner.CredentialID == "" {
		return nil, nil
	}
	if managerID != BuiltinAssistantManagerID {
		return nil, nil
	}

	var resolved *ManagerOwnerBinding
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		// Lock order: owner_subjects (SHARE) -> bus_identities (SHARE) -> advisory lock -> manager_owner_bindings.
		// SHARE blocks concurrent CreateOwnerSubject / SaveBusIdentity / RedeemManagerInstallCode /
		// DeleteBusIdentity (ROW EXCLUSIVE) while staying compatible with BindManagerOwner's FOR SHARE reads.
		if _, err := tx.Exec(ctx, `LOCK TABLE owner_subjects IN SHARE MODE`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `LOCK TABLE bus_identities IN SHARE MODE`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('persona_manager_owner_autobind'), hashtext($1))`, issuer); err != nil {
			return err
		}

		var role, kind string
		err := tx.QueryRow(ctx, `SELECT t.role,t.kind FROM device_tokens t JOIN owner_bindings b ON b.credential_id=t.id
			WHERE t.id=$1 AND t.revoked_at IS NULL AND b.retired_at IS NULL AND b.issuer=$2
			AND b.subject::text=$3 AND b.revision=$4 FOR SHARE OF b,t`, owner.CredentialID, issuer, *owner.Subject, owner.Revision).Scan(&role, &kind)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !OrdinaryOwnerCredential(role, kind) {
			return nil
		}
		if err != nil {
			return err
		}
		var existing ManagerOwnerBinding
		err = tx.QueryRow(ctx,
			`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
			 FROM manager_owner_bindings WHERE manager_id = $1 FOR SHARE`, managerID).
			Scan(&existing.ManagerID, &existing.Issuer, &existing.Subject, &existing.Revision, &existing.BoundBy, &existing.BoundAt, &existing.UpdatedAt)
		if err == nil {
			if existing.Issuer == issuer && existing.Subject == *owner.Subject {
				b := existing
				resolved = &b
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Re-check sole owner subject under SHARE lock.
		ownerRows, err := tx.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer = $1 LIMIT 2`, issuer)
		if err != nil {
			return err
		}
		owners, err := pgx.CollectRows(ownerRows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(owners) != 1 || owners[0] != *owner.Subject {
			return nil
		}
		soleOwner := owners[0]

		// Re-check sole registered manager is the built-in assistant under SHARE lock.
		mgrRows, err := tx.Query(ctx, `SELECT id FROM bus_identities WHERE role = 'manager' LIMIT 2`)
		if err != nil {
			return err
		}
		managers, err := pgx.CollectRows(mgrRows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(managers) != 1 || managers[0] != BuiltinAssistantManagerID {
			return nil
		}

		// Respect any prior explicit administrator unbind in the append-only audit log.
		var previouslyUnbound bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(
				SELECT 1 FROM manager_owner_binding_audit
				WHERE manager_id = $1
			)`, managerID).Scan(&previouslyUnbound); err != nil {
			return err
		}
		if previouslyUnbound {
			return nil
		}

		// Insert atomically; if a concurrent BindManagerOwner committed first, read and return it
		// without writing a duplicate audit row.
		var inserted ManagerOwnerBinding
		err = tx.QueryRow(ctx,
			`INSERT INTO manager_owner_bindings (manager_id, issuer, subject, bound_by)
			 VALUES ($1, $2, $3::uuid, $4)
			 ON CONFLICT (manager_id) DO NOTHING
			 RETURNING manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at`,
			managerID, issuer, soleOwner, ManagerBindingActorAuto).
			Scan(&inserted.ManagerID, &inserted.Issuer, &inserted.Subject, &inserted.Revision, &inserted.BoundBy, &inserted.BoundAt, &inserted.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			var winner ManagerOwnerBinding
			rerr := tx.QueryRow(ctx,
				`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
				 FROM manager_owner_bindings WHERE issuer = $1 AND manager_id = $2`, issuer, managerID).
				Scan(&winner.ManagerID, &winner.Issuer, &winner.Subject, &winner.Revision, &winner.BoundBy, &winner.BoundAt, &winner.UpdatedAt)
			if errors.Is(rerr, pgx.ErrNoRows) {
				return nil
			}
			if rerr != nil {
				return rerr
			}
			if winner.Subject == *owner.Subject {
				resolved = &winner
			}
			return nil
		}
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx,
			`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
			 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
			issuer, managerID, soleOwner, inserted.Revision, ManagerBindingActionBound, ManagerBindingActorAuto, ManagerBindingReasonAuto); err != nil {
			return err
		}
		resolved = &inserted
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resolved, nil
}

func (d *DB) AdmitManagerOwner(ctx context.Context, binding ManagerOwnerBinding) (func(), error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	release := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}
	var revision int64
	err = tx.QueryRow(ctx, `SELECT m.revision FROM manager_owner_bindings m
		JOIN bus_identities b ON b.id=m.manager_id AND b.role='manager'
		WHERE m.issuer=$1 AND m.manager_id=$2 AND m.subject::text=$3 FOR SHARE OF b,m`,
		binding.Issuer, binding.ManagerID, binding.Subject).Scan(&revision)
	if err != nil || revision != binding.Revision || revision < 1 {
		release()
		return nil, ErrOwnerAdmission
	}
	return release, nil
}

func (d *DB) AssistantReceiptAuthority(ctx context.Context, manager string, caller devicewire.Caller) (*devicewire.AssistantShareAuthority, error) {
	if caller.Kind != "device" || caller.Issuer == "" || caller.OwnerSubject == "" || caller.BindingRevision < 1 ||
		caller.CredentialID == "" || caller.AdmissionID == "" || manager == "" {
		return nil, ErrOwnerAdmission
	}
	var role, kind string
	var revision int64
	err := d.pool.QueryRow(ctx, `SELECT t.role,t.kind,m.revision FROM device_tokens t
		JOIN owner_bindings b ON b.credential_id=t.id AND b.retired_at IS NULL
		JOIN manager_owner_bindings m ON m.issuer=b.issuer AND m.subject=b.subject
		JOIN bus_identities i ON i.id=m.manager_id AND i.role='manager'
		WHERE t.id=$1 AND t.revoked_at IS NULL AND b.issuer=$2 AND b.subject::text=$3 AND b.revision=$4 AND m.manager_id=$5`,
		caller.CredentialID, caller.Issuer, caller.OwnerSubject, caller.BindingRevision, manager).Scan(&role, &kind, &revision)
	if err != nil || revision < 1 || !OrdinaryOwnerCredential(role, kind) {
		return nil, ErrOwnerAdmission
	}
	return &devicewire.AssistantShareAuthority{
		Issuer: wireids.HubID(caller.Issuer), Manager: devicewire.ManagerShareID(manager),
		OwnerSubject: devicewire.OwnerSubjectID(caller.OwnerSubject), BindingRevision: revision,
	}, nil
}

// VerifyManagerOwnerBinding checks live that managerID is currently registered and
// bound to subject under issuer.
func (d *DB) VerifyManagerOwnerBinding(ctx context.Context, issuer, managerID, subject string) (int64, bool, error) {
	if issuer == "" || managerID == "" || subject == "" {
		return 0, false, nil
	}
	var revision int64
	err := d.pool.QueryRow(ctx,
		`SELECT m.revision
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1 AND m.manager_id = $2 AND m.subject::text = $3`, issuer, managerID, subject).
		Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return revision, true, nil
}

// BindManagerOwner binds or confirms a registered manager to subject with
// optimistic revision checking and an append-only audit entry.
func (d *DB) BindManagerOwner(ctx context.Context, issuer, managerID, subject, administrator, reason string, expectedRevision int64) (ManagerOwnerBinding, error) {
	var out ManagerOwnerBinding
	reason = strings.TrimSpace(reason)
	if issuer == "" || managerID == "" || subject == "" || administrator == "" || reason == "" || len(reason) > 1000 || expectedRevision < 0 {
		return out, ErrEnrollmentConflict
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM bus_identities WHERE id = $1 AND role = 'manager' FOR UPDATE`, managerID).Scan(&locked); err != nil {
			return err
		}
		var subjectExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM owner_subjects WHERE issuer = $1 AND subject::text = $2)`, issuer, subject).Scan(&subjectExists); err != nil {
			return err
		}
		if !subjectExists {
			return ErrEnrollmentConflict
		}
		var current ManagerOwnerBinding
		err := tx.QueryRow(ctx,
			`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
			 FROM manager_owner_bindings WHERE manager_id = $1 FOR UPDATE`, managerID).
			Scan(&current.ManagerID, &current.Issuer, &current.Subject, &current.Revision, &current.BoundBy, &current.BoundAt, &current.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			if expectedRevision != 0 {
				return ErrEnrollmentConflict
			}
			var nextRevision int64
			var differentOwner bool
			if err := tx.QueryRow(ctx,
				`SELECT COALESCE(MAX(revision), 0)+1, COALESCE(bool_or(issuer <> $2 OR subject <> $3::uuid),false)
				 FROM manager_owner_binding_audit WHERE manager_id=$1`, managerID, issuer, subject).Scan(&nextRevision, &differentOwner); err != nil {
				return err
			}
			if differentOwner {
				return ErrEnrollmentConflict
			}
			if err := tx.QueryRow(ctx,
				`INSERT INTO manager_owner_bindings (manager_id, issuer, subject, bound_by, revision)
				 VALUES ($1, $2, $3::uuid, $4, $5)
				 RETURNING manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at`,
				managerID, issuer, subject, administrator, nextRevision).
				Scan(&out.ManagerID, &out.Issuer, &out.Subject, &out.Revision, &out.BoundBy, &out.BoundAt, &out.UpdatedAt); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
				 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
				issuer, managerID, subject, out.Revision, ManagerBindingActionBound, administrator, reason)
			return err
		}
		if err != nil {
			return err
		}
		if current.Issuer != issuer || current.Revision != expectedRevision {
			return ErrEnrollmentConflict
		}
		if current.Subject == subject {
			out = current
			if current.BoundBy == ManagerBindingActorAuto {
				if err := tx.QueryRow(ctx,
					`UPDATE manager_owner_bindings
					 SET bound_by = $3, updated_at = now()
					 WHERE manager_id = $1 AND issuer = $2
					 RETURNING manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at`,
					managerID, issuer, administrator).
					Scan(&out.ManagerID, &out.Issuer, &out.Subject, &out.Revision, &out.BoundBy, &out.BoundAt, &out.UpdatedAt); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
				 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
				issuer, managerID, subject, out.Revision, ManagerBindingActionConfirmed, administrator, reason)
			return err
		}
		return ErrEnrollmentConflict
	})
	return out, err
}

// UnbindManagerOwner removes the active owner binding for managerID with optimistic
// revision checking and writes an append-only audit entry.
func (d *DB) UnbindManagerOwner(ctx context.Context, issuer, managerID, administrator, reason string, expectedRevision int64) (ManagerOwnerBinding, error) {
	var prior ManagerOwnerBinding
	reason = strings.TrimSpace(reason)
	if issuer == "" || managerID == "" || administrator == "" || reason == "" || len(reason) > 1000 || expectedRevision < 1 {
		return prior, ErrEnrollmentConflict
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
			 FROM manager_owner_bindings WHERE manager_id = $1 AND issuer = $2 FOR UPDATE`,
			managerID, issuer).
			Scan(&prior.ManagerID, &prior.Issuer, &prior.Subject, &prior.Revision, &prior.BoundBy, &prior.BoundAt, &prior.UpdatedAt); err != nil {
			return err
		}
		if prior.Revision != expectedRevision {
			return ErrEnrollmentConflict
		}
		if _, err := tx.Exec(ctx, `DELETE FROM manager_owner_bindings WHERE manager_id = $1 AND issuer = $2`, managerID, issuer); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
			 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
			issuer, managerID, prior.Subject, prior.Revision+1, ManagerBindingActionUnbound, administrator, reason)
		return err
	})
	return prior, err
}

func (d *DB) ManagerOwnerWasUnbound(ctx context.Context, issuer, managerID, subject string) (bool, error) {
	var unbound bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM manager_owner_binding_audit
		WHERE issuer=$1 AND manager_id=$2 AND subject::text=$3 AND action=$4
	)`, issuer, managerID, subject, ManagerBindingActionUnbound).Scan(&unbound)
	return unbound, err
}

// ManagerOwnerBindingAudits returns audit entries for one manager ordered newest first.
func (d *DB) ManagerOwnerBindingAudits(ctx context.Context, issuer, managerID string) ([]ManagerOwnerBindingAudit, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT audit_id::text, issuer, manager_id, subject::text, revision, action, administrator, reason, created_at
		 FROM manager_owner_binding_audit
		 WHERE issuer = $1 AND manager_id = $2
		 ORDER BY created_at DESC, revision DESC, audit_id DESC
		 LIMIT 200`, issuer, managerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ManagerOwnerBindingAudit, error) {
		var a ManagerOwnerBindingAudit
		err := r.Scan(&a.AuditID, &a.Issuer, &a.ManagerID, &a.Subject, &a.Revision, &a.Action, &a.Administrator, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// OwnerSubjectActiveCredentials returns live credential IDs currently enrolled
// under (issuer, subject) so security notifications target only the owner's devices.
func (d *DB) OwnerSubjectActiveCredentials(ctx context.Context, issuer, subject string) ([]string, error) {
	if issuer == "" || subject == "" {
		return []string{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT b.credential_id
		 FROM owner_bindings b
		 JOIN device_tokens t ON t.id = b.credential_id
		 WHERE b.issuer = $1 AND b.subject::text = $2
		   AND b.retired_at IS NULL AND t.revoked_at IS NULL
		 ORDER BY b.credential_id`, issuer, subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
