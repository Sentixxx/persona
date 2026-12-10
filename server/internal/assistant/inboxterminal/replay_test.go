package inboxterminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/inboxterminal"
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"reflect"
	"testing"
	"time"
)

type host struct {
	links       []db.TaskLinkRow
	state       *assistantwire.InboxTerminalState
	calls       []string
	writes      int
	fail, reply bool
	applied     chan struct{}
}

func (h *host) ConfirmedTerminalLinks(context.Context) ([]db.TaskLinkRow, error) {
	return append([]db.TaskLinkRow{}, h.links...), nil
}
func (h *host) LogTerminalError(error) {}
func (h *host) ArchiveTerminalItem(_ context.Context, task, item string) error {
	h.calls = append(h.calls, task+"/"+item)
	f := projection.TerminalTask(true, false, false, false).WithItem(true, true, false, inboxterminal.Settled(h.state, task)).WithPending(h.reply, false, false)
	if !projection.DecideInboxTerminal(f).Archives() {
		return nil
	}
	if h.fail {
		return errors.New("save failed")
	}
	h.state = inboxterminal.Archived(h.state, task)
	h.writes++
	if h.applied != nil {
		select {
		case h.applied <- struct{}{}:
		default:
		}
	}
	return nil
}
func link(task, item, state string) db.TaskLinkRow {
	return db.TaskLinkRow{TaskID: task, ExternalRef: item, Kind: "inbox_item", State: state}
}

func TestStartupReplayIdempotentAndDeferredHasNoReceipt(t *testing.T) {
	h := &host{links: []db.TaskLinkRow{link("b", "two", "confirmed"), link("a", "one", "suggested"), link("a", "one", "confirmed"), link("a", "one", "confirmed"), link("x", "ignored", "rejected")}, reply: true}
	if err := inboxterminal.Replay(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if h.state != nil || h.writes != 0 {
		t.Fatal("deferred action recorded a receipt")
	}
	h.reply = false
	h.fail = true
	if err := inboxterminal.Replay(t.Context(), h); err == nil || h.state != nil {
		t.Fatal("failed save retained a receipt")
	}
	h.fail = false
	h.calls = nil
	if err := inboxterminal.Replay(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.calls, []string{"a/one", "b/two"}) || h.writes != 2 {
		t.Fatalf("order=%v writes=%d", h.calls, h.writes)
	}
	raw, _ := json.Marshal(h.state)
	next := &host{links: h.links}
	if err := json.Unmarshal(raw, &next.state); err != nil {
		t.Fatal(err)
	}
	if err := inboxterminal.Replay(t.Context(), next); err != nil || next.writes != 0 {
		t.Fatalf("restart wrote again: %d, %v", next.writes, err)
	}
	reopened := inboxterminal.Unarchived(next.state)
	if !inboxterminal.Settled(reopened, "new-task") || next.state.OwnerUnarchived {
		t.Fatal("unarchive was not sticky/detached")
	}
}

func TestRunReplaysAtStartupAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := &host{links: []db.TaskLinkRow{link("task", "item", "confirmed")}, applied: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); inboxterminal.Run(ctx, h) }()
	select {
	case <-h.applied:
	case <-time.After(time.Second):
		t.Fatal("no startup replay")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("terminal worker did not stop")
	}
	if h.writes != 1 {
		t.Fatalf("startup writes=%d", h.writes)
	}
}

func TestReceiptRollbackPreservesConcurrentOwnerUnarchive(t *testing.T) {
	pending := inboxterminal.Archived(nil, "task")
	owner := inboxterminal.Unarchived(pending)
	restored := inboxterminal.Restore(owner, nil, pending)
	if !restored.OwnerUnarchived || len(restored.Archived) != 0 {
		t.Fatalf("rollback retained a pending receipt: %+v", restored)
	}
	if len(pending.Archived) != 1 || len(owner.Archived) != 1 {
		t.Fatal("rollback mutated a saved snapshot")
	}
	if inboxterminal.Restore(pending, nil, pending) != nil {
		t.Fatal("failed filing retained its own receipt")
	}
}

func TestFailedUnarchivesRestoreBeforeTheWholePendingChain(t *testing.T) {
	first := inboxterminal.Unarchived(nil)
	second := inboxterminal.Unarchived(first)
	current := inboxterminal.Restore(second, nil, first)
	if !current.OwnerUnarchived {
		t.Fatal("older failure erased newer owner intent")
	}
	if current = inboxterminal.Restore(current, nil, second); current != nil {
		t.Fatalf("failed chain left an uncommitted owner intent: %+v", current)
	}
}

func TestLegacyBindingsNeverOverrideGovernedState(t *testing.T) {
	for _, mode := range []string{"confirmed", "suggested", "rejected", "unknown", "missing", "read error", "no governed store"} {
		t.Run(mode, func(t *testing.T) {
			lookup := func(context.Context, string, string) (db.TaskLinkRow, error) {
				switch mode {
				case "missing":
					return db.TaskLinkRow{}, pgx.ErrNoRows
				case "read error":
					return db.TaskLinkRow{}, errors.New("database unavailable")
				default:
					return link("task", "item", mode), nil
				}
			}
			if mode == "no governed store" {
				lookup = nil
			}
			rows, err := inboxterminal.IncludeLegacy(t.Context(), nil, map[string]string{"item": "task"}, lookup)
			if mode == "read error" {
				if err == nil {
					t.Fatal("unreadable governance authorized legacy binding")
				}
				return
			}
			want := 0
			if mode == "confirmed" || mode == "missing" || mode == "no governed store" {
				want = 1
			}
			if err != nil || len(rows) != want {
				t.Fatalf("legacy rows=%+v %v", rows, err)
			}
			if len(rows) > 0 && (rows[0].TaskID != "task" || rows[0].ExternalRef != "item" || rows[0].State != "confirmed") {
				t.Fatal("lost legacy identity or authority")
			}
		})
	}
	rows, err := inboxterminal.IncludeLegacy(t.Context(), []db.TaskLinkRow{link("task", "item", "confirmed")}, map[string]string{"item": "task"}, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal("duplicated confirmed pair", rows, err)
	}
}
