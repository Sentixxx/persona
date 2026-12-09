package linksstore

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// MembershipHost coordinates the assistant's compatibility routing projection.
// WithTodoMemberships holds the writing lock across persistence and projection.
type MembershipHost interface {
	WithTodoMemberships(context.Context, func() error) error
	ApplyTodoMemberships(map[string][]db.TodoAgentRow)
	TodoMembershipsChanged(context.Context, string)
	BindNodeTodo(context.Context, proto.SessionTreeNode)
	UnbindNodeTodo(context.Context, string, string, string)
}

// ChangeLink completes a generic edit only after its committed projection is applied.
func ChangeLink(ctx context.Context, host MembershipHost, st db.TaskLinkStore, taskID string, change func(db.TaskLinkStore) (db.TaskLinkRow, error)) (db.TaskLinkRow, error) {
	var row db.TaskLinkRow
	err := host.WithTodoMemberships(ctx, func() error {
		saved, agents, err := st.WithTodoAgents(ctx, taskID, change)
		if err != nil {
			return err
		}
		row = saved
		host.ApplyTodoMemberships(map[string][]db.TodoAgentRow{taskID: agents})
		return nil
	})
	return row, err
}

// UpdateNodeTodo reconciles all task projections of the persistent node before
// tree configuration can publish success. Persisted tree writes already bind in
// their transaction; callbacks must not issue a second bind/unbind by raw key.
func UpdateNodeTodo(ctx context.Context, host MembershipHost, st db.TaskLinkStore, persisted bool, previous string, write func() (proto.SessionTreeNode, error)) (proto.SessionTreeNode, error) {
	if !persisted {
		node, err := write()
		if err == nil && previous != node.TodoID {
			if previous != "" {
				host.UnbindNodeTodo(ctx, previous, node.MachineID, node.SessionID)
			}
			if node.TodoID != "" {
				host.BindNodeTodo(ctx, node)
			}
		}
		return node, err
	}
	var node proto.SessionTreeNode
	err := host.WithTodoMemberships(ctx, func() error {
		var err error
		node, err = write()
		if err != nil {
			return err
		}
		snapshot, err := st.NodeTodoMemberships(ctx, node.MachineID, node.SessionID, previous, node.TodoID)
		if err != nil {
			return err
		}
		host.ApplyTodoMemberships(snapshot)
		return nil
	})
	if err == nil {
		host.TodoMembershipsChanged(ctx, node.TodoID)
	}
	return node, err
}

// UnbindNodeTodo refreshes committed aliases; fallback stores retain their exact
// in-memory unbind callback. The transactional config path propagates errors.
func UnbindNodeTodo(ctx context.Context, host MembershipHost, st db.TaskLinkStore, persisted bool, id, machine, session string, fallback func(context.Context, string, string, string)) {
	if !persisted {
		fallback(ctx, id, machine, session)
		return
	}
	_, _ = UpdateNodeTodo(ctx, host, st, true, id, func() (proto.SessionTreeNode, error) {
		return proto.SessionTreeNode{MachineID: machine, SessionID: session}, nil
	})
}

// RefreshMemberships replaces the compatibility cache after an ordinary write.
// The caller already holds its writing lock; this helper acquires no new DB locks.
func RefreshMemberships(ctx context.Context, host MembershipHost, store func() (db.TaskLinkStore, bool), ids ...string) error {
	st, ok := store()
	if !ok {
		return nil
	}
	snapshot, err := st.TodoMemberships(ctx, ids...)
	if err == nil {
		host.ApplyTodoMemberships(snapshot)
	}
	return err
}

// RefreshNodeMemberships reads every affected task, including retired aliases.
func RefreshNodeMemberships(ctx context.Context, host MembershipHost, store func() (db.TaskLinkStore, bool), machine, session string) error {
	st, ok := store()
	if !ok {
		return nil
	}
	snapshot, err := st.NodeTodoMemberships(ctx, machine, session)
	if err == nil {
		host.ApplyTodoMemberships(snapshot)
	}
	return err
}

// AutomaticSessionGuard fails closed on quarantined execution identities and
// unreadable guard state. Storeless hosts keep their existing in-memory rules.
func AutomaticSessionGuard(ctx context.Context, store func() (db.TaskLinkStore, bool), machine, session string, aliases ...string) error {
	st, ok := store()
	if !ok {
		return nil
	}
	return st.TodoAgentAutomaticGuard(ctx, "", machine, session, aliases...)
}

// AutomaticTaskGuard covers other healthy Agents of a task whose malformed
// execution binding could not be represented in its public agent list.
func AutomaticTaskGuard(ctx context.Context, store func() (db.TaskLinkStore, bool), id string) error {
	st, ok := store()
	if !ok {
		return nil
	}
	return st.TodoAgentAutomaticGuard(ctx, id, "", "")
}
