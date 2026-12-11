package db

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// One read for many roots gives each root exactly what SessionTreeListByRoot gives it, in the same order.
func TestSessionTreeListByRootsMatchesPerRoot(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	for _, root := range []struct{ machine, session string }{{"m1", "a"}, {"m1", "b"}, {"m2", "a"}, {"m2", "lonely"}} {
		if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: root.machine, SessionID: root.session}); err != nil {
			t.Fatal(err)
		}
	}
	spawn := func(machine, parent, session string) {
		t.Helper()
		if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: machine, ParentSessionID: parent, MachineID: machine, SessionID: session}); err != nil {
			t.Fatal(err)
		}
	}
	spawn("m1", "a", "a-1")
	spawn("m1", "a", "a-2")
	spawn("m1", "a-1", "a-1-1")
	spawn("m1", "b", "b-1")
	spawn("m2", "a", "m2-a-1")

	roots := []sessiontree.NodeKey{
		{MachineID: "m1", SessionID: "a"}, {MachineID: " m2 ", SessionID: "a"}, {MachineID: "m1", SessionID: "b"},
		{MachineID: "m2", SessionID: "lonely"}, {MachineID: "m9", SessionID: "missing"},
	}
	got, err := d.SessionTreeListByRoots(ctx, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roots {
		want, err := d.SessionTreeListByRoot(ctx, r.MachineID, r.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		k := sessiontree.NodeKey{MachineID: "m2", SessionID: "a"}
		if r.MachineID != " m2 " {
			k = r
		}
		if have := got[k]; !reflect.DeepEqual(have, want) {
			t.Fatalf("root %v: batched %+v, per root %+v", r, have, want)
		}
	}
	if len(got[sessiontree.NodeKey{MachineID: "m1", SessionID: "a"}]) != 4 {
		t.Fatalf("root m1/a nodes = %+v, want the root and its three descendants", got)
	}
	if _, ok := got[sessiontree.NodeKey{MachineID: "m9", SessionID: "missing"}]; ok {
		t.Fatal("a root without nodes has an entry")
	}
}
