package supervisionshadow_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionshadow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type snapshotStore struct {
	*platformtest.MemStore
	snapshot         db.SupervisorShadowSnapshot
	err              error
	started, release chan struct{}
	reads            atomic.Int64
}

func (s *snapshotStore) SupervisorShadowSnapshot(ctx context.Context, id string) (db.SupervisorShadowSnapshot, error) {
	s.reads.Add(1)
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return db.SupervisorShadowSnapshot{}, ctx.Err()
		}
	}
	return s.snapshot, s.err
}

func fixture() db.SupervisorShadowSnapshot {
	at := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	return db.SupervisorShadowSnapshot{
		Tasks: []db.SupervisorShadowTask{{ID: "task", Supervisor: "main", Source: "plan"}},
		Nodes: []proto.SessionTreeNode{
			{MachineID: "hub", SessionID: "main"},
			{MachineID: "assistant", SessionID: "pn_project", Kind: proto.SessionTreeKindProject, ParentMachineID: "hub", ParentSessionID: "main", RootMachineID: "hub", RuntimeMachine: "computer", ResumeHandle: "manager-handle"},
			{MachineID: "computer", SessionID: "work", ParentMachineID: "assistant", ParentSessionID: "pn_project", ResumeHandle: "work-handle"},
		},
		Links:    []db.TaskLinkRow{{ID: "binding", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/work", State: "confirmed", CreatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(`{"agent_history":"old annotation"}`)}}},
		Settings: map[string]json.RawMessage{"assistant": json.RawMessage(`{"machine_id":"hub","main":"main"}`)},
	}
}

func TestShadowReportClassesAndAliases(t *testing.T) {
	for _, tc := range []struct {
		source, stored, class string
		different             bool
	}{
		{"plan", "main", "a_dispatch_default", true},
		{"explicit", "elsewhere", "b_explicit_override", true},
		{"explicit_transfer", "elsewhere", "b_explicit_override", true},
		{"future_source", "main", "c_other", true},
		{"", "main", "c_other", true},
		{"plan", "computer/manager-handle", "a_dispatch_default", false},
		{"plan", "pn_project", "a_dispatch_default", false},
	} {
		t.Run(tc.source+"/"+tc.stored, func(t *testing.T) {
			s := fixture()
			s.Tasks[0].Source, s.Tasks[0].Supervisor = tc.source, tc.stored
			before, _ := json.Marshal(s)
			rows, err := supervisionshadow.Report(t.Context(), &snapshotStore{snapshot: s})
			if err != nil || len(rows) != 1 {
				t.Fatalf("report: %+v %v", rows, err)
			}
			got := rows[0]
			if got.Stored != tc.stored || got.Tree != "pn_project" || got.TreeMachine != "assistant" || got.Class != tc.class || got.Different != tc.different {
				t.Fatalf("report changed assignment or lost class/alias: %+v", got)
			}
			after, _ := json.Marshal(s)
			if string(before) != string(after) {
				t.Fatal("report mutated its snapshot")
			}
		})
	}
}

func TestExplicitTransferAndLegacyExplicitKeepTheSameStoredRead(t *testing.T) {
	host := platformtest.NewBase(t)
	o := supervisionshadow.NewObserver(time.Now)
	o.Stop()
	<-o.Done()
	for _, source := range []string{"explicit", "explicit_transfer"} {
		for _, supervisor := range []string{"lead", "box/task-leader", ""} {
			if got := o.Stored(t.Context(), host, "task", supervisor, source); got != supervisor {
				t.Fatalf("source %q changed routing identity %q to %q", source, supervisor, got)
			}
		}
	}
}

func TestShadowObserverCountsAndLogsOnce(t *testing.T) {
	host := platformtest.NewBase(t)
	store := &snapshotStore{snapshot: fixture()}
	clock := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	o := supervisionshadow.NewObserver(func() time.Time { return clock })
	t.Cleanup(func() { o.Stop(); <-o.Done() })
	for _, source := range []string{"plan", "explicit", "future_source"} {
		o.Compare(t.Context(), host, store, "task", "main", source)
		clock = clock.Add(time.Second)
	}
	stats := o.Metrics()
	if stats.Compared != 3 || stats.Different != 3 || stats.Defaults != 1 || stats.Overrides != 1 || stats.Other != 1 || len(host.Logs()) != 1 {
		t.Fatalf("metrics=%+v logs=%v", stats, host.Logs())
	}
	if log := host.Logs()[0]; !strings.Contains(log, `stored="main"`) || !strings.Contains(log, `tree="pn_project"`) || !strings.Contains(log, "class=a_dispatch_default") {
		t.Fatalf("incomplete shadow log: %s", log)
	}
	// A process rate limit suppresses another task's log without dropping its count.
	o.Compare(t.Context(), host, store, "another", "main", "plan")
	o.Compare(t.Context(), host, store, "third", "main", "plan")
	if o.Metrics().Different != 5 || len(host.Logs()) != 2 {
		t.Fatal("rate limit dropped telemetry or did not bound logging")
	}
	store.err = errors.New("unreadable")
	o.Compare(t.Context(), host, store, "task", "main", "plan")
	if o.Metrics().Errors != 1 {
		t.Fatal("read error was not counted")
	}
}

func TestShadowReportUsesGovernedBindingsAndLeaderIdentity(t *testing.T) {
	for _, mode := range []string{"active", "released", "dismissed", "rejected", "suggested", "reference", "leader"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture()
			switch mode {
			case "released":
				s.Links[0].MetaJSON = json.RawMessage(`{"released_at":"2020-01-03T00:00:00Z"}`)
			case "dismissed":
				s.Links[0].MetaJSON = json.RawMessage(`{"dismissed_at":"2020-01-03T00:00:00Z"}`)
			case "rejected", "suggested":
				s.Links[0].State = mode
			case "reference":
				s.Links[0].Role = db.TaskLinkReference()
			case "leader":
				s.Nodes = append(s.Nodes, proto.SessionTreeNode{MachineID: "computer", SessionID: "leader", ParentMachineID: "assistant", ParentSessionID: "pn_project"})
				s.Nodes[2].ParentMachineID, s.Nodes[2].ParentSessionID = "computer", "leader"
				s.Links = append(s.Links, db.TaskLinkRow{ID: "leader-binding", TaskID: "leader-task", Kind: "session_tree_node", ExternalRef: "computer/leader", State: "confirmed", TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), SourceKind: "binding", MetaJSON: json.RawMessage(`{"source":"leader"}`)}})
			}
			rows, err := supervisionshadow.Report(t.Context(), &snapshotStore{snapshot: s})
			if err != nil || len(rows) != 1 {
				t.Fatalf("report: %+v %v", rows, err)
			}
			want := ""
			switch mode {
			case "active":
				want = "pn_project"
			case "leader":
				want = "computer/leader"
			}
			if rows[0].Tree != want {
				t.Fatalf("governance or leader identity lost: %+v", rows[0])
			}
		})
	}
}

func TestShadowStoredNeverWaitsForOrChangesRouting(t *testing.T) {
	host := platformtest.NewBase(t)
	store := &snapshotStore{MemStore: &platformtest.MemStore{}, snapshot: fixture(), started: make(chan struct{}, 1), release: make(chan struct{})}
	host.SetStore(store)
	defer close(store.release)
	if got := supervisionshadow.Stored(t.Context(), host, "shadow-nonblocking", "unchanged/runtime", "explicit"); got != "unchanged/runtime" {
		t.Fatalf("shadow changed routing to %q", got)
	}
	select {
	case <-store.started:
	case <-time.After(5 * time.Second):
		t.Fatal("shadow read was not scheduled")
	}
	if len(host.Events()) != 0 || len(host.Pushes()) != 0 || host.Publishes() != 0 {
		t.Fatal("shadow published a business result")
	}
	// Repeated routing reads coalesce, while still returning their current raw value.
	if got := supervisionshadow.Stored(t.Context(), host, "shadow-nonblocking", "new-override", "explicit"); got != "new-override" {
		t.Fatal("cached shadow changed a new override")
	}
	if store.reads.Load() != 1 {
		t.Fatal("repeated read was not coalesced")
	}
	host.SetStore(nil)
	if got := supervisionshadow.Stored(t.Context(), host, "task", "original", ""); got != "original" {
		t.Fatal("storeless behavior changed")
	}
}

func TestFormerMainCompatibility(t *testing.T) {
	type former struct{ session string }
	rows := []former{{""}, {"old"}}
	for _, id := range []string{"", "old", "other"} {
		got := supervisionshadow.IsFormerMain(rows, id, func(v former) string { return v.session })
		if !reflect.DeepEqual(got, id == "old") {
			t.Fatal("legacy former-Main membership changed")
		}
	}
}

func TestExplicitTransferSourceCompatibility(t *testing.T) {
	for _, tc := range []struct {
		source   string
		explicit bool
	}{
		{"explicit", true}, {"explicit_transfer", true}, {"", false}, {"plan", false}, {"future_source", false},
	} {
		if got := supervisionshadow.IsExplicitTransfer(tc.source); got != tc.explicit {
			t.Errorf("source %q: explicit transfer = %v, want %v", tc.source, got, tc.explicit)
		}
	}
}
