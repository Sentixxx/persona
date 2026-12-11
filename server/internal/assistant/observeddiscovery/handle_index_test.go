package observeddiscovery

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// scanByHandle is the lookup before the handle index: the whole listing, newest update first, then session ID.
func scanByHandle(all map[sessiontree.NodeKey]proto.SessionTreeNode, machine, handle string) *proto.SessionTreeNode {
	if handle == "" {
		return nil
	}
	var latest *proto.SessionTreeNode
	for _, n := range all {
		if (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			cp := n
			latest = &cp
		}
	}
	return latest
}

func TestFindByHandleIndexMatchesScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	machines := []string{"a", "b", "c"}
	all := make(map[sessiontree.NodeKey]proto.SessionTreeNode)
	for i := range 400 {
		n := proto.SessionTreeNode{
			MachineID: machines[rng.IntN(3)],
			SessionID: fmt.Sprintf("s%03d", i),
			UpdatedAt: time.Unix(int64(rng.IntN(5)), 0), // many equal times exercise the session ID tie-break
		}
		if rng.IntN(4) > 0 {
			n.ResumeHandle = fmt.Sprintf("h%d", rng.IntN(40))
		}
		if rng.IntN(3) == 0 {
			n.RuntimeMachine = wireids.MachineID(machines[rng.IntN(3)])
		}
		all[sessiontree.KeyOf(n)] = n
	}
	idx := newGraphNodes(all)
	for _, machine := range append([]string{"", "z"}, machines...) {
		for h := range 42 {
			handle := fmt.Sprintf("h%d", h)
			want, got := scanByHandle(all, machine, handle), findByHandleInMap(idx, machine, handle)
			if (want == nil) != (got == nil) || want != nil && sessiontree.KeyOf(*want) != sessiontree.KeyOf(*got) {
				t.Fatalf("machine %q handle %s: indexed %+v, scan %+v", machine, handle, got, want)
			}
		}
	}
	if findByHandleInMap(idx, "a", "") != nil {
		t.Fatal("empty handle matched")
	}
}
