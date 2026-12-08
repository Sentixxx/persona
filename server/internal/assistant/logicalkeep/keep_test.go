package logicalkeep

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
)

func makeRef(machine, session string) assistantwire.SessionRef {
	var ref assistantwire.SessionRef
	ref.MachineID = machine
	ref.SessionID = session
	return ref
}

func makeSeg(id string, ordinal int, machine, session, state string) conversationlog.Segment {
	var s conversationlog.Segment
	s.ID = id
	s.Ordinal = ordinal
	s.MachineID = machine
	s.SessionID = session
	s.State = state
	return s
}

func TestResolveKeepPreservesPlainRefsWithoutLogicalRows(t *testing.T) {
	base := []assistantwire.SessionRef{
		makeRef("m1", "main-1"),
		makeRef("m2", "lead-1"),
	}
	got := ResolveKeep(base, nil, nil, nil, nil)
	if len(got) != 2 || got[0] != base[0] || got[1] != base[1] {
		t.Fatalf("got %+v, want %+v", got, base)
	}
}

func TestResolveKeepMapsLogicalRootsToActivePhysicalSegmentsAndSkipsDeletedOrArchived(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	base := []assistantwire.SessionRef{
		makeRef("hub-root", "main-logical"),
		makeRef("hub-root", "lead-logical"),
		makeRef("hub-root", "deleted-logical"),
		makeRef("m1", "plain-task"),
	}
	logical := []db.LogicalConversation{
		{
			MachineID: "hub-root",
			SessionID: "main-logical",
			Epoch:     3,

			Segments: []conversationlog.Segment{
				makeSeg("s1", 1, "hub-root", "main-logical", "retired"),
				makeSeg("s2", 2, "worker-alias", "agy-main-active", "active"),
			},
		},
		{
			MachineID: "hub-root",
			SessionID: "lead-logical",
			Epoch:     2,

			Segments: []conversationlog.Segment{
				makeSeg("l1", 1, "hub-root", "lead-logical", "retired"),
				makeSeg("l2", 2, "hub-root", "agy-lead-active", "active"),
			},
		},
		{
			MachineID: "hub-root",
			SessionID: "deleted-logical",
			Deleted:   true,

			Segments: []conversationlog.Segment{
				makeSeg("d1", 1, "hub-root", "agy-deleted-active", "active"),
			},
		},
		{
			MachineID: "hub-root",
			SessionID: "archived-extra",

			Segments: []conversationlog.Segment{
				makeSeg("a1", 1, "hub-root", "agy-archived-extra", "active"),
			},
		},
		{
			MachineID: "hub-root",
			SessionID: "active-extra-older",

			Segments: []conversationlog.Segment{
				makeSeg("e1", 1, "hub-root", "agy-extra-older", "active"),
			},
		},
		{
			MachineID: "hub-root",
			SessionID: "active-extra-newer",

			Segments: []conversationlog.Segment{
				makeSeg("e2", 1, "worker-alias", "agy-extra-newer", "active"),
			},
		},
	}

	canonical := func(m string) string {
		if m == "worker-alias" {
			return "worker-1"
		}
		return m
	}
	archived := func(id string) bool { return id == "archived-extra" }

	times := map[string]time.Time{"agy-extra-older": now.Add(-3 * time.Hour), "agy-extra-newer": now.Add(-10 * time.Minute)}
	got := ResolveKeep(base, logical, archived, canonical, func(_, id string) time.Time { return times[id] })
	want := []assistantwire.SessionRef{
		makeRef("worker-1", "agy-main-active"),
		makeRef("hub-root", "agy-lead-active"),
		makeRef("m1", "plain-task"),
		makeRef("worker-1", "agy-extra-newer"),
		makeRef("hub-root", "agy-extra-older"),
	}
	if len(got) != len(want) {
		t.Fatalf("got %d refs (%+v), want %d (%+v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ref[%d] = %+v, want %+v (all=%+v)", i, got[i], want[i], got)
		}
	}
}

func TestResolveKeepBoundsExtraLogicalConversations(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	base := []assistantwire.SessionRef{makeRef("m1", "main-logical")}
	times := map[string]time.Time{}
	logical := make([]db.LogicalConversation, 0, MaxExtraLogicalKeep+25)
	logical = append(logical, db.LogicalConversation{
		MachineID: "m1",
		SessionID: "main-logical",

		Segments: []conversationlog.Segment{
			makeSeg("m", 2, "m1", "agy-main-seg", "active"),
		},
	})
	for i := range MaxExtraLogicalKeep + 20 {
		times[fmt.Sprintf("agy-extra-%03d", i)] = now.Add(-time.Duration(i) * time.Minute)
		logical = append(logical, db.LogicalConversation{
			MachineID: "m1",
			SessionID: fmt.Sprintf("extra-%03d", i),

			Segments: []conversationlog.Segment{
				makeSeg(fmt.Sprintf("s-%03d", i), 1, "m1", fmt.Sprintf("agy-extra-%03d", i), "active"),
			},
		})
	}

	got := ResolveKeep(base, logical, nil, nil, func(_, id string) time.Time { return times[id] })
	if len(got) != 1+MaxExtraLogicalKeep {
		t.Fatalf("got %d kept refs, want %d", len(got), 1+MaxExtraLogicalKeep)
	}
	if got[0] != makeRef("m1", "agy-main-seg") {
		t.Fatalf("main ref = %+v, want agy-main-seg", got[0])
	}
	if got[1] != makeRef("m1", "agy-extra-000") || got[len(got)-1] != makeRef("m1", fmt.Sprintf("agy-extra-%03d", MaxExtraLogicalKeep-1)) {
		t.Fatalf("unexpected extra bounds: first=%+v last=%+v", got[1], got[len(got)-1])
	}
}
