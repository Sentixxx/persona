package outboundgate

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxWalk bounds the walk up the tree: deeper than any tree can be (sessiontree.HardMaxDepth is 16), so a corrupt
// parent chain ends in a refusal rather than a loop.
const maxWalk = 64

// Caller is the session an outbound write is made for: the machine and the session on it. It is comparable. The zero
// Caller is no session (the assistant's own write, a scheduled one, a user's): the policy part of the gate does not
// apply to it.
type Caller struct {
	machine string
	session string
}

// NewCaller is the session session on machine, trimmed; the zero Caller when either is empty.
func NewCaller(machine, session string) Caller {
	m, s := strings.TrimSpace(machine), strings.TrimSpace(session)
	if m == "" || s == "" {
		return Caller{}
	}
	return Caller{machine: m, session: s}
}

// Known reports whether c names a session.
func (c Caller) Known() bool { return c.machine != "" && c.session != "" }

// Machine is the machine c's session runs on ("" for the zero Caller).
func (c Caller) Machine() string { return c.machine }

// Session is c's session id ("" for the zero Caller).
func (c Caller) Session() string { return c.session }

// Lookup reads one session-tree node: nil and no error when the session is in no tree. Read-only.
type Lookup func(ctx context.Context, machineID, sessionID string) (*proto.SessionTreeNode, error)

// The reasons the gate refuses a write (Denial.Is* says which).
const (
	reasonPolicy     = iota + 1 // the session or one of its ancestors has allow_outbound off
	reasonUnverified            // in a tree, but the policy chain could not be read: the gate fails closed
	reasonSecret                // the payload carries a secret
	reasonExpired               // the authority or a delegation hop has expired
	reasonFenced                // the authority was revoked or a delegation epoch changed
)

// Denial is a refusal of the gate. Its Error text is English and names no secret value; Text gives it in a language.
type Denial struct {
	reason int
	// blocker is the node whose policy withholds outbound (policy) or whose chain could not be read (unverified).
	blocker Caller
	// secret is the kind of secret found (secret).
	secret SecretKind
	// action names what was refused, for the message.
	action string
	// code and detail preserve the graph's machine-readable code and refusal reason.
	code   string
	detail string
}

func (d *Denial) Error() string { return d.Text(i18n.En) }

// ErrDenied is what every Denial matches under errors.Is.
var ErrDenied = errors.New("outbound write denied")

// Is makes errors.Is(err, ErrDenied) true for every Denial.
func (d *Denial) Is(target error) bool { return target == ErrDenied }

// ByPolicy reports whether the session-tree policy refused the write.
func (d *Denial) ByPolicy() bool { return d.reason == reasonPolicy }

// Unverified reports whether the session-tree policy could not be read.
func (d *Denial) Unverified() bool { return d.reason == reasonUnverified }

// Expired reports whether the authority or one of its grants has expired.
func (d *Denial) Expired() bool { return d.reason == reasonExpired }

// Fenced reports whether the authority was revoked or superseded by a newer epoch.
func (d *Denial) Fenced() bool { return d.reason == reasonFenced }

// Code is the graph's refusal code, or the gate's code for an authority failure.
func (d *Denial) Code() string { return d.code }

// Reason is the graph's refusal reason, or the gate's explanation of an authority failure.
func (d *Denial) Reason() string { return d.detail }

// Secret is the kind of secret that refused the write, and whether a secret did.
func (d *Denial) Secret() (SecretKind, bool) { return d.secret, d.reason == reasonSecret }

// Blocker is the session whose policy refused the write (or whose chain could not be read).
func (d *Denial) Blocker() Caller { return d.blocker }

// AsDenial is err's Denial, if it is one.
func AsDenial(err error) (*Denial, bool) {
	var d *Denial
	ok := errors.As(err, &d)
	return d, ok
}

// verdict is what the policy part of the gate found for a caller.
type verdict struct {
	inTree  bool   // the caller is a node of a session tree
	allowed bool   // outbound is allowed: always outside a tree
	blocker Caller // the nearest node (the caller, else the closest ancestor) whose own policy withholds outbound
}

// effective resolves c's effective outbound policy: allowed only when c and every ancestor up to the root allow
// outbound. A caller that is unknown or in no tree is allowed. A store error, a parent that is missing, a cycle or a
// chain longer than any tree fails closed (a Denial that is Unverified).
func (g Gate) effective(ctx context.Context, c Caller) (verdict, error) {
	if !c.Known() || g.lookup == nil {
		return verdict{allowed: true}, nil
	}
	key := c
	node, err := g.lookup(ctx, key.machine, key.session)
	if err == nil && node == nil && g.lookupResume != nil {
		node, err = g.lookupResume(ctx, key.machine, key.session)
	}
	if err != nil {
		return verdict{}, &Denial{reason: reasonUnverified, blocker: key}
	}
	if node == nil {
		return verdict{allowed: true}, nil
	}
	if canonical := NewCaller(node.MachineID, node.SessionID); canonical.Known() {
		key = canonical
	}
	v := verdict{inTree: true, allowed: true}
	seen := map[Caller]bool{}
	for range maxWalk {
		if seen[key] {
			return verdict{inTree: true}, &Denial{reason: reasonUnverified, blocker: key}
		}
		seen[key] = true
		if !node.Policy.AllowOutbound && v.allowed {
			v.allowed, v.blocker = false, key
		}
		pm, ps := strings.TrimSpace(node.ParentMachineID), strings.TrimSpace(node.ParentSessionID)
		if pm == "" && ps == "" {
			return v, nil // the root
		}
		if pm == "" || ps == "" {
			return verdict{inTree: true}, &Denial{reason: reasonUnverified, blocker: key}
		}
		key = Caller{machine: pm, session: ps}
		node, err = g.lookup(ctx, pm, ps)
		if err != nil || node == nil {
			return verdict{inTree: true}, &Denial{reason: reasonUnverified, blocker: key}
		}
	}
	return verdict{inTree: true}, &Denial{reason: reasonUnverified, blocker: key}
}
