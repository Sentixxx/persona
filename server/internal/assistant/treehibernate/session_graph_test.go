package treehibernate

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type countingPublicationGraph struct {
	nodegraph.Port
	lists, gets int
}

func (g *countingPublicationGraph) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	g.lists++
	return g.Port.ListNodes(ctx, filter)
}

func (g *countingPublicationGraph) GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	g.gets++
	return g.Port.GetNode(ctx, id)
}

type publicationTestHost struct {
	Host
	graph       *countingPublicationGraph
	live        map[sessiontree.NodeKey]proto.Session
	attachments []string
	reachable   bool
	broadcasts  int
}

func newPublicationTestHost() *publicationTestHost {
	return &publicationTestHost{
		graph: &countingPublicationGraph{Port: nodegraph.NewMemGraph()},
		live:  make(map[sessiontree.NodeKey]proto.Session),
	}
}

func (h *publicationTestHost) Graph() nodegraph.Port { return h.graph }

func (*publicationTestHost) ResolvePhysicalMachine(m string) (string, []string) {
	if m == "computer" || m == "former-computer" {
		return "computer", []string{"former-computer"}
	}
	return m, nil
}

func (h *publicationTestHost) LiveSession(_ context.Context, machine, session string) (proto.Session, bool) {
	live, ok := h.live[sessiontree.NodeKey{MachineID: machine, SessionID: session}]
	return live, ok
}

func (h *publicationTestHost) DeviceInfo(context.Context, string) (assistantwire.Device, bool) {
	return assistantwire.Device{Reachable: h.reachable}, h.reachable
}

func (h *publicationTestHost) AttachHandle(ctx context.Context, n proto.SessionTreeNode, handle string) (proto.SessionTreeNode, error) {
	n.ResumeHandle = handle
	if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	h.attachments = append(h.attachments, n.SessionID+"="+handle)
	return n, nil
}

func (*publicationTestHost) SyncFoldLink(proto.SessionTreeNode) {}
func (h *publicationTestHost) BroadcastChanged(context.Context) { h.broadcasts++ }

func putPublicationNodes(t *testing.T, h *publicationTestHost, nodes ...proto.SessionTreeNode) {
	t.Helper()
	for _, n := range nodes {
		if _, err := h.graph.UpsertNode(t.Context(), nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
			t.Fatal(err)
		}
	}
}

func publication(session string, aliases ...string) proto.Session {
	live := proto.Session{MachineID: "computer", SessionID: session, Status: proto.StatusIdle}
	live.SetAliases(aliases)
	return live
}

func TestReconcilePublicationsSharesHandleListing(t *testing.T) {
	for _, attach := range []bool{false, true} {
		t.Run(fmt.Sprintf("attach=%v", attach), func(t *testing.T) {
			h := newPublicationTestHost()
			putPublicationNodes(t, h, proto.SessionTreeNode{MachineID: "computer", SessionID: "durable", ResumeHandle: "old"})
			d := assistantwire.DeviceSessions{MachineID: "computer"}
			for i := range 96 {
				live := publication(fmt.Sprintf("missing-%d", i), "missing-alias", "another-missing-alias")
				h.live[sessiontree.NodeKey{MachineID: "computer", SessionID: live.SessionID}] = live
				d.Sessions = append(d.Sessions, live)
			}
			var want []string
			if attach {
				// Resolve the first alias via the host and the second from the publication itself.
				first := publication("new", "old")
				h.live[sessiontree.NodeKey{MachineID: "computer", SessionID: first.SessionID}] = first
				d.Sessions = append(d.Sessions, first, publication("newer", "new"), publication("stale", "old"))
				want = []string{"durable=new", "durable=newer"}
			}
			New(h).ReconcilePublications(t.Context(), d)
			if !slices.Equal(h.attachments, want) {
				t.Fatalf("attachments = %v, want %v", h.attachments, want)
			}
			if h.graph.lists != 1+len(want) || h.graph.gets < len(d.Sessions) {
				t.Fatalf("graph reads = %d lists, %d exact reads for %d sessions and %d attachments", h.graph.lists, h.graph.gets, len(d.Sessions), len(want))
			}
		})
	}
}

func TestGraphHandleSnapshotMatchesDirectLookup(t *testing.T) {
	ctx := t.Context()
	h := newPublicationTestHost()
	c := New(h)
	at := time.Unix(10, 0).UTC()
	live := publication("live", "missing", "former-handle", "tied")
	h.live[sessiontree.NodeKey{MachineID: "former-computer", SessionID: live.SessionID}] = live
	putPublicationNodes(t, h,
		proto.SessionTreeNode{MachineID: "former-computer", SessionID: "exact"},
		proto.SessionTreeNode{MachineID: "computer", SessionID: "other-exact", ResumeHandle: "exact"},
		proto.SessionTreeNode{MachineID: "computer", SessionID: "a-older", ResumeHandle: "tied", UpdatedAt: at},
		proto.SessionTreeNode{MachineID: "assistant", RootMachineID: "computer", SessionID: "pn_latest", ResumeHandle: "tied", UpdatedAt: at.Add(time.Second)},
		proto.SessionTreeNode{MachineID: "computer", SessionID: "z-latest", ResumeHandle: "tied", UpdatedAt: at.Add(time.Second)},
		proto.SessionTreeNode{MachineID: "unrelated", SessionID: "wildcard", ResumeHandle: "tied", UpdatedAt: at.Add(2 * time.Second)},
		proto.SessionTreeNode{MachineID: "former-computer", SessionID: "from-alias", ResumeHandle: "former-handle"},
	)
	snapshot := graphHandleSnapshot{graph: h.graph}
	lookup := func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return snapshot.lookup(ctx, key.MachineID, key.SessionID)
		}
		return getGraphTreeNode(ctx, h.graph, key.MachineID, key.SessionID)
	}
	for _, test := range []struct{ ref, id string }{
		{" exact ", "exact"}, {"tied", "pn_latest"}, {"live", "from-alias"},
	} {
		want, err := c.findNode(ctx, h.graph, " former-computer ", test.ref)
		if err != nil || want == nil || want.SessionID != test.id {
			t.Fatalf("direct lookup for %q = %+v, %v, want %q", test.ref, want, err, test.id)
		}
		got, err := c.findNodeWithLookup(ctx, " former-computer ", test.ref, lookup)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("snapshot lookup for %q = %+v, %v, want %+v", test.ref, got, err, want)
		}
	}
	want, err := c.findNodeByHandle(ctx, h.graph, "", "tied")
	if err != nil || want == nil || want.SessionID != "wildcard" {
		t.Fatalf("direct wildcard lookup = %+v, %v", want, err)
	}
	got, err := snapshot.lookup(ctx, "", "tied")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot wildcard lookup = %+v, %v, want %+v", got, err, want)
	}
	putPublicationNodes(t, h, proto.SessionTreeNode{MachineID: "computer", SessionID: "new-exact"})
	lists, gets := h.graph.lists, h.graph.gets
	got, err = c.findNodeWithLookup(ctx, "computer", "new-exact", lookup)
	if err != nil || got == nil || got.SessionID != "new-exact" || h.graph.lists != lists || h.graph.gets != gets+1 {
		t.Fatalf("fresh exact lookup = %+v, %v, with %d listings and %d exact reads", got, err, h.graph.lists-lists, h.graph.gets-gets)
	}
}

func TestReconcilePublicationsReloadsSettledHandleOrder(t *testing.T) {
	h := newPublicationTestHost()
	h.reachable = true
	h.live[sessiontree.NodeKey{MachineID: "computer", SessionID: "shared"}] = publication("shared")
	putPublicationNodes(t, h,
		proto.SessionTreeNode{MachineID: "computer", SessionID: "hibernated", ResumeHandle: "shared", Hibernated: true, UpdatedAt: time.Unix(1, 0)},
		proto.SessionTreeNode{MachineID: "computer", SessionID: "initial-winner", ResumeHandle: "shared", UpdatedAt: time.Unix(2, 0)},
	)
	New(h).ReconcilePublications(t.Context(), assistantwire.DeviceSessions{
		MachineID: "computer", Sessions: []proto.Session{publication("missing"), publication("hibernated"), publication("new", "shared")},
	})
	if !slices.Equal(h.attachments, []string{"hibernated=new"}) || h.graph.lists != 2 || h.broadcasts != 1 {
		t.Fatalf("attachments = %v, listings = %d, broadcasts = %d", h.attachments, h.graph.lists, h.broadcasts)
	}
}
