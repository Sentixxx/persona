package nodegraph

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

// The checks every graph implementation runs before it stores a Node, Connection or Signal. They hold the grammar of
// the open vocabularies (nodegraphwire.ValidName) and nothing else: a kind, state, source or permission passes for
// being well formed, whether or not any component has named it before. Each failure wraps ErrInvalid.

// CheckNode reports whether n can be stored: it has an ID of a well-formed kind, and its Kind and State are well
// formed or left empty for the implementation to fill.
func CheckNode(n nodegraphwire.Node) error {
	if n.ID.IsZero() {
		return fmt.Errorf("%w: node id is required", ErrInvalid)
	}
	if !n.ID.Kind.Valid() {
		return fmt.Errorf("%w: node id kind %q", ErrInvalid, n.ID.Kind)
	}
	if n.Kind != "" && !n.Kind.Valid() {
		return fmt.Errorf("%w: node kind %q", ErrInvalid, n.Kind)
	}
	if n.State != "" && !n.State.Valid() {
		return fmt.Errorf("%w: node state %q", ErrInvalid, n.State)
	}
	return nil
}

// CheckConnection reports whether c can be stored: it joins two Nodes of well-formed kinds, its own Kind and every
// permission it carries are well formed, and its Source is well formed or left empty.
func CheckConnection(c nodegraphwire.Connection) error {
	if c.Src.IsZero() || c.Dst.IsZero() || c.Kind == "" {
		return fmt.Errorf("%w: connection src, dst, and kind are required", ErrInvalid)
	}
	if !c.Src.Kind.Valid() {
		return fmt.Errorf("%w: connection src kind %q", ErrInvalid, c.Src.Kind)
	}
	if !c.Dst.Kind.Valid() {
		return fmt.Errorf("%w: connection dst kind %q", ErrInvalid, c.Dst.Kind)
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: connection kind %q", ErrInvalid, c.Kind)
	}
	if c.Source != "" && !c.Source.Valid() {
		return fmt.Errorf("%w: connection source %q", ErrInvalid, c.Source)
	}
	for _, p := range c.Perms {
		if !p.Valid() {
			return fmt.Errorf("%w: connection permission %q", ErrInvalid, p)
		}
	}
	return nil
}

// CheckSignal reports whether s can be enqueued: it has a well-formed Kind, a non-zero Dst of a well-formed kind, an
// idempotency key, and (when set) a Src of a well-formed kind.
func CheckSignal(s nodegraphwire.Signal) error {
	if s.Kind == "" || s.IdempotencyKey == "" {
		return fmt.Errorf("%w: signal kind and idempotency key are required", ErrInvalid)
	}
	if !s.Kind.Valid() {
		return fmt.Errorf("%w: signal kind %q", ErrInvalid, s.Kind)
	}
	if s.Dst.IsZero() {
		return fmt.Errorf("%w: signal dst is required", ErrInvalid)
	}
	if !s.Dst.Kind.Valid() {
		return fmt.Errorf("%w: signal dst kind %q", ErrInvalid, s.Dst.Kind)
	}
	if !s.Src.IsZero() && !s.Src.Kind.Valid() {
		return fmt.Errorf("%w: signal src kind %q", ErrInvalid, s.Src.Kind)
	}
	return nil
}
