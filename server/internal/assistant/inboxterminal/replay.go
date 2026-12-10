// Package inboxterminal replays confirmed task-to-Inbox terminal transitions.
//
//persona:layer application
package inboxterminal

import (
	"context"
	"crypto/rand"
	"errors"
	"github.com/jackc/pgx/v5"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Host preserves the manager's existing filing API, caches and write locks.
type Host interface {
	ConfirmedTerminalLinks(context.Context) ([]db.TaskLinkRow, error)
	ArchiveTerminalItem(context.Context, string, string) error
	LogTerminalError(error)
}

// Replay is deterministic and idempotent; only the committed Inbox row owns a
// terminal receipt. A deferred or failed operation is reconsidered next time.
func Replay(ctx context.Context, h Host) error {
	rows, err := h.ConfirmedTerminalLinks(ctx)
	if err != nil {
		return err
	}
	slices.SortFunc(rows, func(a, b db.TaskLinkRow) int {
		if c := strings.Compare(a.TaskID, b.TaskID); c != 0 {
			return c
		}
		return strings.Compare(a.ExternalRef, b.ExternalRef)
	})
	seen := map[[2]string]bool{}
	var first error
	for _, row := range rows {
		if row.Kind != "inbox_item" || row.State != "confirmed" {
			continue
		}
		pair := [2]string{row.TaskID, row.ExternalRef}
		if seen[pair] {
			continue
		}
		seen[pair] = true
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.ArchiveTerminalItem(ctx, row.TaskID, row.ExternalRef); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Run replays immediately at startup, then retries missed/deferred transitions.
// No goroutine is detached from the manager's run context.
func Run(ctx context.Context, h Host) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := Replay(ctx, h); err != nil && ctx.Err() == nil {
			h.LogTerminalError(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func receipt(todo string) string { return "inbox-terminal:v1:" + todo }

// Settled keeps the terminal namespace independent of progress/source evidence.
func Settled(state *assistantwire.InboxTerminalState, todo string) bool {
	return state != nil && (state.OwnerUnarchived || state.Archived[receipt(todo)])
}
func clone(state *assistantwire.InboxTerminalState) *assistantwire.InboxTerminalState {
	next := &assistantwire.InboxTerminalState{}
	if state != nil {
		*next = *state
		next.Archived = maps.Clone(state.Archived)
	}
	return next
}

// Archived and Unarchived return detached state for an existing filing write;
// they never mutate the receipt snapshots retained for rollback.
func Archived(state *assistantwire.InboxTerminalState, todo string) *assistantwire.InboxTerminalState {
	next := clone(state)
	if next.Archived == nil {
		next.Archived = map[string]bool{}
	}
	next.Archived[receipt(todo)] = true
	return next
}
func Unarchived(state *assistantwire.InboxTerminalState) *assistantwire.InboxTerminalState {
	next := clone(state)
	next.OwnerUnarchived = true
	next.OwnerUnarchive = rand.Text()
	return next
}

// Restore removes a pending/failed filing's receipt from a later snapshot while
// retaining a newer explicit unarchive. Saved state objects are immutable.
func Restore(current, previous, applied *assistantwire.InboxTerminalState) *assistantwire.InboxTerminalState {
	if current == applied {
		return previous
	}
	if current == nil || applied == nil {
		return current
	}
	next := clone(current)
	if current.OwnerUnarchive == applied.OwnerUnarchive {
		next.OwnerUnarchived, next.OwnerUnarchive = false, ""
		if previous != nil {
			next.OwnerUnarchived, next.OwnerUnarchive = previous.OwnerUnarchived, previous.OwnerUnarchive
		}
	}
	for key, archived := range applied.Archived {
		if archived && (previous == nil || !previous.Archived[key]) {
			delete(next.Archived, key)
		}
	}
	if !next.OwnerUnarchived && len(next.Archived) == 0 {
		return nil
	}
	return next
}

// IncludeLegacy preserves pre-governance Inbox bindings as confirmed read facts
// only where no governed pair exists. Suggestions, tombstones and unreadable
// storage always win over a legacy pointer. No row is revived or written here.
func IncludeLegacy(ctx context.Context, rows []db.TaskLinkRow, legacy map[string]string, lookup func(context.Context, string, string) (db.TaskLinkRow, error)) ([]db.TaskLinkRow, error) {
	seen := map[[2]string]bool{}
	out := slices.Clone(rows)
	for _, row := range rows {
		seen[[2]string{row.TaskID, row.ExternalRef}] = true
	}
	for item, task := range legacy {
		if task == "" || seen[[2]string{task, item}] {
			continue
		}
		if lookup != nil {
			row, err := lookup(ctx, task, item)
			if err == nil {
				if row.State == "confirmed" {
					out = append(out, row)
				}
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		out = append(out, db.TaskLinkRow{TaskID: task, ExternalRef: item, Kind: "inbox_item", State: "confirmed"})
	}
	return out, nil
}
