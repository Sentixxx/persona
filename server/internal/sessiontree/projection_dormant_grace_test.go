package sessiontree_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func graceNode(id, parent string, state proto.SessionTreeState, updated time.Time) proto.SessionTreeNode {
	n := proto.SessionTreeNode{
		MachineID: "devbox", SessionID: id,
		RootMachineID: "devbox", RootSessionID: id,
		Kind: proto.SessionTreeKindSession, State: state,
		Title: id, Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: updated,
	}
	if parent != "" {
		n.ParentMachineID, n.ParentSessionID = "devbox", parent
		n.RootSessionID = parent
		n.Depth = 1
	}
	return n
}

func TestIsDormantNodeAtGraceWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	offline := &proto.SessionTreeProjection{OwnStatus: proto.SessionStatusOffline}
	cases := []struct {
		name     string
		node     proto.SessionTreeNode
		proj     *proto.SessionTreeProjection
		inactive bool
		dormant  bool
	}{
		{"just completed", graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-time.Minute)), offline, true, false},
		{"completed 23h ago", graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-23*time.Hour)), offline, true, false},
		{"completed exactly 24h ago", graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-24*time.Hour)), offline, true, true},
		{"completed 3 days ago", graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-72*time.Hour)), offline, true, true},
		{"recent live activity keeps an old node", graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-72*time.Hour)),
			&proto.SessionTreeProjection{OwnStatus: proto.SessionStatusOffline, SortAt: now.Add(-time.Hour)}, true, false},
		{"archived just now", graceNode("a", "", proto.SessionTreeStateArchived, now), offline, true, true},
		{"archived live session", graceNode("a", "", proto.SessionTreeStateActive, now),
			&proto.SessionTreeProjection{OwnStatus: proto.SessionStatusOffline, Archived: true, SortAt: now}, true, true},
		{"hibernated recently", graceNode("a", "", proto.SessionTreeStateWaiting, now.Add(-2*time.Hour)),
			&proto.SessionTreeProjection{OwnStatus: proto.SessionStatusIdle, Hibernated: true}, true, false},
		{"hibernated long ago", graceNode("a", "", proto.SessionTreeStateWaiting, now.Add(-48*time.Hour)),
			&proto.SessionTreeProjection{OwnStatus: proto.SessionStatusIdle, Hibernated: true}, true, true},
		{"no timestamps", graceNode("a", "", proto.SessionTreeStateCompleted, time.Time{}), offline, true, true},
		{"idle live session", graceNode("a", "", proto.SessionTreeStateWaiting, now.Add(-72*time.Hour)),
			&proto.SessionTreeProjection{OwnStatus: proto.SessionStatusIdle}, false, false},
		{"project folder", proto.SessionTreeNode{MachineID: "devbox", SessionID: "p", Kind: proto.SessionTreeKindProject, State: proto.SessionTreeStateCompleted}, offline, false, false},
	}
	for _, st := range []proto.SessionProjectionStatus{proto.SessionStatusWorking, proto.SessionStatusNeedsYou, proto.SessionStatusError, proto.SessionStatusUnread} {
		cases = append(cases, struct {
			name     string
			node     proto.SessionTreeNode
			proj     *proto.SessionTreeProjection
			inactive bool
			dormant  bool
		}{"active status " + string(st), graceNode("a", "", proto.SessionTreeStateCompleted, now.Add(-72*time.Hour)),
			&proto.SessionTreeProjection{OwnStatus: st, Hibernated: true}, false, false})
	}
	for _, c := range cases {
		if got := sessiontree.IsInactiveNode(c.node, c.proj); got != c.inactive {
			t.Errorf("%s: IsInactiveNode = %v, want %v", c.name, got, c.inactive)
		}
		if got := sessiontree.IsDormantNodeAt(c.node, c.proj, now); got != c.dormant {
			t.Errorf("%s: IsDormantNodeAt = %v, want %v", c.name, got, c.dormant)
		}
	}
}

func TestProjectForestLiveKeepsRecentlyEndedSessions(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{
		graceNode("lead", "", proto.SessionTreeStateActive, now),
		graceNode("child-just-done", "lead", proto.SessionTreeStateCompleted, now.Add(-10*time.Minute)),
		graceNode("child-old-done", "lead", proto.SessionTreeStateCompleted, now.Add(-30*time.Hour)),
		graceNode("root-just-done", "", proto.SessionTreeStateCompleted, now.Add(-5*time.Minute)),
		graceNode("root-old-done", "", proto.SessionTreeStateCompleted, now.Add(-50*time.Hour)),
		graceNode("root-older-done", "", proto.SessionTreeStateCompleted, now.Add(-80*time.Hour)),
		graceNode("root-hibernated-old", "", proto.SessionTreeStateWaiting, now.Add(-40*time.Hour)),
	}
	persisted[6].Hibernated = true
	live := []proto.Session{
		{MachineID: "devbox", SessionID: "lead", Status: "working", State: "working", Title: "lead", UpdatedAt: now},
	}

	res := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	roots := map[string]proto.SessionTreeView{}
	for _, tv := range res.Trees {
		roots[tv.Node.SessionID] = tv
	}
	if _, ok := roots["root-just-done"]; !ok {
		t.Fatalf("a root that ended minutes ago must stay in scope=live, got %v", keysOf(res.Trees))
	}
	for _, gone := range []string{"root-old-done", "root-older-done", "root-hibernated-old"} {
		if _, ok := roots[gone]; ok {
			t.Fatalf("%s is dormant and must leave scope=live, got %v", gone, keysOf(res.Trees))
		}
	}
	if res.DormantRoots != 3 {
		t.Fatalf("dormant_roots = %d, want 3", res.DormantRoots)
	}
	lead := roots["lead"]
	if len(lead.Children) != 1 || lead.Children[0].Node.SessionID != "child-just-done" {
		t.Fatalf("lead should keep only the recently ended child, got %+v", lead.Children)
	}
	if lead.Projection == nil || lead.Projection.DormantChildren != 1 {
		t.Fatalf("lead dormant_children = %+v, want 1", lead.Projection)
	}
	// The main counts stay active-only: a recently ended root is history, never active.
	if res.Counts.Active != 2 { // lead + the hibernated root still projected idle
		t.Fatalf("counts.active = %d, want 2", res.Counts.Active)
	}
	if lead.Rollup.Working != 1 {
		t.Fatalf("lead rollup working = %d, want 1", lead.Rollup.Working)
	}
	if just := roots["root-just-done"]; just.Projection == nil || just.Projection.Live || just.Projection.Status != proto.SessionStatusOffline {
		t.Fatalf("recently ended root keeps its ended status, got %+v", just.Projection)
	}

	// Once the grace window passes, the same root folds away.
	t.Cleanup(sessiontree.SetProjectionClockForTest(now.Add(25 * time.Hour)))
	later := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	for _, tv := range later.Trees {
		if tv.Node.SessionID == "root-just-done" {
			t.Fatalf("root-just-done should be dormant after 25h")
		}
	}
	if later.DormantRoots != 4 {
		t.Fatalf("dormant_roots after 25h = %d, want 4", later.DormantRoots)
	}
}

func TestProjectForestDormantScopeListsHiddenRootsNewestFirst(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{
		graceNode("lead", "", proto.SessionTreeStateActive, now),
		graceNode("root-just-done", "", proto.SessionTreeStateCompleted, now.Add(-5*time.Minute)),
		graceNode("root-older-done", "", proto.SessionTreeStateCompleted, now.Add(-80*time.Hour)),
		graceNode("root-old-done", "", proto.SessionTreeStateCompleted, now.Add(-50*time.Hour)),
		graceNode("root-hibernated-old", "", proto.SessionTreeStateWaiting, now.Add(-40*time.Hour)),
		graceNode("old-child", "root-old-done", proto.SessionTreeStateCompleted, now.Add(-60*time.Hour)),
	}
	persisted[4].Hibernated = true
	live := []proto.Session{
		{MachineID: "devbox", SessionID: "lead", Status: "working", State: "working", Title: "lead", UpdatedAt: now},
	}
	res := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeDormant})
	got := keysOf(res.Trees)
	want := []string{"root-hibernated-old", "root-old-done", "root-older-done"}
	if len(got) != len(want) {
		t.Fatalf("scope=dormant roots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scope=dormant roots = %v, want %v (most recent activity first)", got, want)
		}
	}
	// scope=dormant includes the whole subtree by default.
	for _, tv := range res.Trees {
		if tv.Node.SessionID == "root-old-done" && len(tv.Children) != 1 {
			t.Fatalf("root-old-done should carry its dormant child, got %+v", tv.Children)
		}
	}
	limited := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeDormant, Limit: 1})
	if len(limited.Trees) != 1 || limited.Trees[0].Node.SessionID != "root-hibernated-old" {
		t.Fatalf("limit keeps the most recent dormant root, got %v", keysOf(limited.Trees))
	}
}

func TestProjectForestArchivedLiveSessionIsDormantAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{graceNode("put-away", "", proto.SessionTreeStateWaiting, now)}
	live := []proto.Session{{MachineID: "devbox", SessionID: "put-away", State: "idle", Archived: true, UpdatedAt: now}}
	res := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(res.Trees) != 0 || res.DormantRoots != 1 {
		t.Fatalf("an archived session leaves scope=live at once, got %v dormant_roots=%d", keysOf(res.Trees), res.DormantRoots)
	}
}

func TestProjectTodoMatchesRecentlyEndedIsNeitherActiveNorDormant(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{
		graceNode("lead", "", proto.SessionTreeStateActive, now),
		graceNode("run-working", "lead", proto.SessionTreeStateActive, now),
		graceNode("run-just-done", "lead", proto.SessionTreeStateCompleted, now.Add(-time.Hour)),
		graceNode("run-old-done", "lead", proto.SessionTreeStateCompleted, now.Add(-48*time.Hour)),
	}
	for i := 1; i < len(persisted); i++ {
		persisted[i].TodoID = "todo_7"
	}
	live := []proto.Session{{MachineID: "devbox", SessionID: "run-working", Status: "working", State: "working", UpdatedAt: now}}
	res := sessiontree.ProjectTodoMatchesWithOptions(persisted, live, "todo_7", false)
	got := map[string]bool{}
	for _, m := range res.Matches {
		got[m.Node.SessionID] = true
	}
	if !got["run-working"] || !got["run-just-done"] || got["run-old-done"] {
		t.Fatalf("default todo matches = %v, want the working and the recently ended run", got)
	}
	if res.ActiveCount != 1 || res.DormantCount != 1 {
		t.Fatalf("active=%d dormant=%d, want 1 and 1", res.ActiveCount, res.DormantCount)
	}
}

func keysOf(trees []proto.SessionTreeView) []string {
	out := make([]string, 0, len(trees))
	for _, tv := range trees {
		out = append(out, tv.Node.SessionID)
	}
	return out
}
