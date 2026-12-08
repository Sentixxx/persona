// Package fleetstate projects live background work without changing foreground scheduling gates.
//
//persona:layer library
package fleetstate

import (
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

func BackgroundState(state string, sess proto.Session) string {
	if !BackgroundRunning(sess) {
		return state
	}
	switch state {
	case proto.StateUnread, proto.StateIdle, proto.StateUnknown:
		if BackgroundStalledShellOnly(sess) {
			return state
		}
		return proto.StateWorking
	}
	return state
}

func StalledAfterTurn(sess proto.Session) bool {
	switch sess.State {
	case proto.StateUnread, proto.StateIdle, proto.StateUnknown:
		return sess.Status != proto.StatusWorking && BackgroundStalledShellOnly(sess)
	}
	return false
}

func BackgroundStalledShellOnly(sess proto.Session) bool {
	if sess.BackgroundStalledSince == 0 || len(sess.Background) == 0 || BackgroundIsWork(sess) {
		return false
	}
	return !slices.ContainsFunc(sess.Background, func(t proto.BackgroundTask) bool { return t.Kind != proto.BackgroundTaskKindShell })
}

func StateWithBackground(host string, sess proto.Session) (string, bool) {
	state := BackgroundState(host, sess)
	return state, state == proto.StateWorking && host != proto.StateWorking
}

func BackgroundWaiting(sess proto.Session) bool {
	return sess.BackgroundWorking && sess.BackgroundWaiting && !BackgroundIsWork(sess)
}

func BackgroundIsWork(sess proto.Session) bool {
	for _, a := range sess.Subagents {
		if a.Running {
			return true
		}
	}
	for _, w := range sess.Workflows {
		if w.Running {
			return true
		}
	}
	return slices.ContainsFunc(sess.Background, func(t proto.BackgroundTask) bool {
		return t.Kind == proto.BackgroundTaskKindAgent || t.Kind == proto.BackgroundTaskKindWorkflow
	})
}

func BackgroundRunning(sess proto.Session) bool {
	if len(sess.Background) > 0 {
		return true
	}
	for _, a := range sess.Subagents {
		if a.Running {
			return true
		}
	}
	for _, w := range sess.Workflows { // a running one is in Background too; not from every source
		if w.Running {
			return true
		}
	}
	return false
}

func AgentState(sess proto.Session, seenAt time.Time) string {
	if sess.PendingInteractions > 0 || sess.Status == proto.StatusBlocked {
		return proto.StateNeedsYou
	}
	switch sess.Status {
	case proto.StatusWorking:
		return proto.StateWorking
	case proto.StatusDone:
		// Archived sessions are at least read: never surface an archived turn as unread.
		// The transcript stops changing when the turn ends, so updated_at is when it finished.
		if sess.Archived || !seenAt.IsZero() && !seenAt.Before(sess.UpdatedAt.Add(-2*time.Second)) {
			return proto.StateIdle
		}
		return proto.StateUnread
	case proto.StatusIdle:
		return proto.StateIdle
	case proto.StatusOffline:
		return proto.StateOffline
	}
	return proto.StateUnknown
}
