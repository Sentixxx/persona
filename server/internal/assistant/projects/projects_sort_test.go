package projects

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/observeddiscovery"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Hold the sorter at the queue so each push can be checked before it is drained.
func projectSortQueueForTest(h *memProjectHost) *Component {
	c := New(h)
	c.sorting.running = true
	return c
}

func checkProjectSortPush(t *testing.T, c *Component, machine string, rows []proto.Session, want ...string) {
	t.Helper()
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: machine, Sessions: rows})
	resolved, _ := c.host.ResolvePhysicalMachine(machine)
	var got []string
	for key, row := range c.sorting.pending {
		if row.MachineID != resolved || key != (projectSortKey{"session", runtimeListID(resolved, row.SessionID)}) {
			t.Fatalf("queued %v for %s/%s, want resolved machine %s", key, row.MachineID, row.SessionID, resolved)
		}
		got = append(got, row.SessionID)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("queued sessions = %v, want %v", got, want)
	}
	c.sorting.pending, c.sorting.discovery = nil, nil
}

func TestQueueProjectSessionsChanges(t *testing.T) {
	c := projectSortQueueForTest(newMemProjectHost(t))
	rows := []proto.Session{{SessionID: "one"}, {SessionID: "two"}}
	checkProjectSortPush(t, c, "box", rows, "one", "two")
	checkProjectSortPush(t, c, "box", rows)
	for _, change := range []struct {
		field string
		apply func(*proto.Session)
	}{
		{"Title", func(row *proto.Session) { row.Title = "Release notes" }},
		{"Cwd", func(row *proto.Session) { row.Cwd = "/checkout" }},
		{"WorkspaceCwd", func(row *proto.Session) { row.WorkspaceCwd = "/workspace" }},
		{"Branch", func(row *proto.Session) { row.Branch = "release" }},
		{"RepoRoot", func(row *proto.Session) { row.RepoRoot = "/repo" }},
		{"Assistant", func(row *proto.Session) { row.Assistant = true }},
		{"ParentSessionID", func(row *proto.Session) { row.ParentSessionID = "lead" }},
		{"Archived", func(row *proto.Session) { row.Archived = true }},
	} {
		t.Run(change.field, func(t *testing.T) {
			change.apply(&rows[0])
			checkProjectSortPush(t, c, "box", rows, "one")
			checkProjectSortPush(t, c, "box", rows)
		})
	}
	// Fields that change on most pushes without bearing on filing do not requeue a row.
	rows[0].UpdatedAt = time.Unix(100, 0)
	rows[1].ActivityAt = new(time.Unix(200, 0))
	rows[0].Status, rows[0].LastText, rows[0].ContextTokens, rows[0].Rev = proto.StatusWorking, "thinking", 1200, 7
	checkProjectSortPush(t, c, "box", rows)
}

func TestRequeueProjectSessionsQueuesRememberedRows(t *testing.T) {
	now := time.Unix(1000, 0)
	saved := projectSortNow
	projectSortNow = func() time.Time { return now }
	t.Cleanup(func() { projectSortNow = saved })
	h := newMemProjectHost(t)
	c := projectSortQueueForTest(h)
	rows := []proto.Session{{SessionID: "one"}, {SessionID: "two"}}
	checkProjectSortPush(t, c, "gone-box", rows[:1], "one")
	now = now.Add(projectSortListIdle / 2)
	checkProjectSortPush(t, c, "box", rows, "one", "two")
	checkProjectSortPush(t, c, "old-box", rows[:1], "one")
	checkProjectSortPush(t, c, "box", rows)
	// The timer queues every remembered row for sorting and discovery, pushes or not, and drops lists kept under an
	// absorbed alias or of a machine silent for projectSortListIdle.
	h.aliases["old-box"] = "box"
	now = now.Add(projectSortListIdle / 2)
	c.requeueProjectSessions()
	for name, queue := range map[string]map[projectSortKey]proto.Session{"pending": c.sorting.pending, "discovery": c.sorting.discovery} {
		var got []string
		for _, row := range queue {
			got = append(got, row.MachineID+"/"+row.SessionID)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"box/one", "box/two"}) {
			t.Fatalf("requeued %s %v, want the fleet's canonical rows only", name, got)
		}
	}
	for _, machine := range []string{"old-box", "gone-box"} {
		if _, kept := c.sorting.sessionLists[machine]; kept {
			t.Fatalf("list of %s kept", machine)
		}
	}
	// Rows of a dropped list still waiting from before are dropped with it.
	c.sorting.pending[projectSortKey{"session", runtimeListID("gone-box", "one")}] = proto.Session{SessionID: "one"}
	c.sorting.sessionLists["gone-box"] = projectSortSessionList{rows: map[projectSortKey]proto.Session{{"session", runtimeListID("gone-box", "one")}: {}}}
	c.requeueProjectSessions()
	if _, waiting := c.sorting.pending[projectSortKey{"session", runtimeListID("gone-box", "one")}]; waiting {
		t.Fatal("row of an evicted list still waits")
	}
	c.sorting.pending, c.sorting.discovery = nil, nil
	checkProjectSortPush(t, c, "box", rows)
}

// Two pushes before the sorter drains its queues must not write one machine's rows into another's kept snapshot.
func TestQueueProjectSessionsKeepsSnapshotsApart(t *testing.T) {
	c := projectSortQueueForTest(newMemProjectHost(t))
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "a", Sessions: []proto.Session{{SessionID: "x"}}})
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "b", Sessions: []proto.Session{{SessionID: "y"}}})
	if got := len(c.sorting.sessionLists["a"].rows); got != 1 {
		t.Fatalf("machine a snapshot has %d rows, want only its own", got)
	}
	c.sorting.pending, c.sorting.discovery = nil, nil
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "b", Sessions: []proto.Session{{SessionID: "z"}}})
	c.requeueProjectSessions()
	var got []string
	for _, row := range c.sorting.pending {
		got = append(got, row.MachineID+"/"+row.SessionID)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"a/x", "b/z"}) {
		t.Fatalf("requeued %v, want each machine's latest rows", got)
	}
}

func TestQueueProjectSessionsRequeuesAfterFailedBatch(t *testing.T) {
	c := projectSortQueueForTest(newMemProjectHost(t))
	rows := []proto.Session{{SessionID: "one"}, {SessionID: "two"}}
	checkProjectSortPush(t, c, "box", rows, "one", "two")
	c.forgetProjectSignatures(map[projectSortKey]proto.Session{{"session", runtimeListID("box", "one")}: {}})
	checkProjectSortPush(t, c, "box", rows, "one")
	checkProjectSortPush(t, c, "box", rows)
}

func TestQueueProjectSessionsForgetsMissingAndDeletedRows(t *testing.T) {
	h := newMemProjectHost(t)
	h.aliases["alias"] = "box"
	c := projectSortQueueForTest(h)
	rows := []proto.Session{{SessionID: "one"}, {SessionID: "two"}}
	checkProjectSortPush(t, c, "alias", rows, "one", "two")
	checkProjectSortPush(t, c, "box", rows)
	checkProjectSortPush(t, c, "other-box", rows, "one", "two")
	checkProjectSortPush(t, c, "alias", rows[1:])
	checkProjectSortPush(t, c, "other-box", rows)
	checkProjectSortPush(t, c, "box", rows, "one")
	rows[0].SetDeleted(true)
	checkProjectSortPush(t, c, "box", rows)
	rows[0].SetDeleted(false)
	checkProjectSortPush(t, c, "box", rows, "one")
	checkProjectSortPush(t, c, "alias", nil)
	checkProjectSortPush(t, c, "box", rows, "one", "two")
}

func TestQueueProjectSessionsKeepsRuleRescans(t *testing.T) {
	ctx := t.Context()
	c, _, store, _ := projectModelTestComp(t)
	d := assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{{SessionID: "release", Title: "Release notes"}}}
	c.QueueProjectSessions(d)
	waitCompSorterIdle(t, c)
	installRule(t, store, "home", "session", assistantwire.ProjectRuleConditions{Keywords: []string{"Release"}})
	c.QueueProjectSort(nil, false, true)
	waitCompSorterIdle(t, c)
	subject := testProjectSubject(t, "session", runtimeListID(d.MachineID, "release"))
	assignment, err := store.GetProjectAssignment(ctx, subject)
	if err != nil || assignment.ProjectID != "home" || assignment.Source != "rule" {
		t.Fatalf("assignment after rule rescan = %+v, %v, want home by rule", assignment, err)
	}
}

type projectSortDiscoveryHost struct {
	*memProjectHost
	links map[sessiontree.NodeKey]sessiontree.NodeKey
}

func (*projectSortDiscoveryHost) FleetMachineIDs() []string                                { return nil }
func (*projectSortDiscoveryHost) EnsureSubagentsChecked(context.Context, string, []string) {}
func (h *projectSortDiscoveryHost) SubagentParentLinks([]sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey {
	return h.links
}
func (*projectSortDiscoveryHost) ArchiveSessions(context.Context) ([]proto.Session, error) {
	return nil, nil
}
func (*projectSortDiscoveryHost) DirectionMachines(context.Context) map[string]string { return nil }
func (*projectSortDiscoveryHost) KnownRecordedSessions(context.Context) ([]proto.Session, error) {
	return nil, nil
}
func (*projectSortDiscoveryHost) TodoWorkerSupervisors(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	return nil, nil
}
func (*projectSortDiscoveryHost) ProjectLiveSessions(rows []proto.Session, _ bool) []proto.Session {
	return rows
}
func (*projectSortDiscoveryHost) BroadcastChanged(context.Context) {}

func TestQueueProjectSessionsDiscoveryRechecksUnchangedRows(t *testing.T) {
	ctx := t.Context()
	h := &projectSortDiscoveryHost{memProjectHost: newMemProjectHost(t)}
	c := New(h)
	ports := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(ports, ports, ports, ports)
	reg.Register(NewModule(c))
	reg.Register(observeddiscovery.NewModule(observeddiscovery.New(h)))
	reg.Seal()
	reg.BindGraph(h.graph)
	if err := c.InitializeProjectTree(ctx); err != nil {
		t.Fatal(err)
	}
	root, err := c.projectStore().ProjectTreeRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child := proto.Session{SessionID: "child", UpdatedAt: time.Unix(100, 0)}
	d := assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{child, {SessionID: "parent"}}}
	checkParent := func(want string) {
		t.Helper()
		node, err := getGraphTreeNode(ctx, h.graph, "box", child.SessionID)
		if err != nil || node == nil {
			t.Fatalf("get discovered child = %v, %v", node, err)
		}
		if node.ParentSessionID != want || !node.ObservedActivityAt.Equal(child.UpdatedAt) {
			t.Fatalf("discovered child parent and activity = %q, %v, want %q, %v",
				node.ParentSessionID, node.ObservedActivityAt, want, child.UpdatedAt)
		}
	}
	c.QueueProjectSessions(d)
	waitCompSorterIdle(t, c)
	checkParent(root.SessionID)

	// Launch provenance can become available between identical pushes.
	h.links = map[sessiontree.NodeKey]sessiontree.NodeKey{
		{MachineID: "box", SessionID: "child"}: {MachineID: "box", SessionID: "parent"},
	}
	c.QueueProjectSessions(d)
	waitCompSorterIdle(t, c)
	checkParent("parent")
}

// A full list that drops a row, or an empty one, takes it out of rows still waiting from an earlier queueing.
func TestQueueProjectSessionsDropsWaitingRowsGoneFromList(t *testing.T) {
	c := projectSortQueueForTest(newMemProjectHost(t))
	rows := []proto.Session{{SessionID: "one"}, {SessionID: "two"}}
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "box", Sessions: rows})
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "box", Sessions: rows[1:]})
	one := projectSortKey{"session", runtimeListID("box", "one")}
	if _, ok := c.sorting.pending[one]; ok {
		t.Fatal("row gone from the list still waits to be sorted")
	}
	if _, ok := c.sorting.discovery[one]; ok {
		t.Fatal("row gone from the list still waits for discovery")
	}
	c.QueueProjectSessions(assistantwire.DeviceSessions{MachineID: "box"})
	if len(c.sorting.pending) != 0 || len(c.sorting.discovery) != 0 {
		t.Fatalf("empty list left waiting rows: %v, %v", c.sorting.pending, c.sorting.discovery)
	}
}
