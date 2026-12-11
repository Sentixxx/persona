package nodegraph

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

func TestSortNodesByIDMatchesComparisonSort(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	var nodes []nodegraphwire.Node
	for i := range 500 {
		id := nodegraphwire.SessionNodeID(fmt.Sprintf("m%d", rng.IntN(7)), fmt.Sprintf("s%d-%d", rng.IntN(50), i))
		if i%5 == 0 {
			id = nodegraphwire.TodoNodeID(fmt.Sprintf("t%d", i))
		}
		nodes = append(nodes, nodegraphwire.Node{ID: id})
	}
	want := slices.Clone(nodes)
	slices.SortFunc(want, func(a, b nodegraphwire.Node) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	sortNodesByID(nodes)
	for i := range want {
		if nodes[i].ID != want[i].ID {
			t.Fatalf("position %d: %v, want %v", i, nodes[i].ID, want[i].ID)
		}
	}
}
