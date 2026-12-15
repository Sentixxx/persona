package references_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/references"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubHost struct {
	*platformtest.FakeBase
	graph           nodegraph.Port
	agentSurface    bool
	caller          sessiontree.NodeKey
	isProjectLeader func(context.Context, string, string) bool
}

func (h *stubHost) Graph() nodegraph.Port {
	if h.graph == nil {
		h.graph = nodegraph.NewMemGraph()
	}
	return h.graph
}

func (stubHost) ToolLanguage(context.Context) string { return "" }
func (h *stubHost) ToolCaller(context.Context) (string, string) {
	return h.caller.MachineID, h.caller.SessionID
}
func (h *stubHost) IsAgentToolSurface(context.Context) bool         { return h.agentSurface }
func (stubHost) Canonical(m string) string                          { return m }
func (stubHost) ReferenceMachine(m string) string                   { return m }
func (stubHost) PhysicalAliases(m string) []string                  { return []string{m} }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string) { return m, []string{m} }
func (stubHost) NodeSession(string, string) (proto.Session, bool)   { return proto.Session{}, false }
func (h *stubHost) IsProjectLeader(ctx context.Context, m, s string) bool {
	if h.isProjectLeader != nil {
		return h.isProjectLeader(ctx, m, s)
	}
	return false
}
func (stubHost) ResolveA2ARef(_ context.Context, m, s string) (string, string) { return m, s }
func (stubHost) RecheckRoutedQuestions(context.Context, time.Time)             {}

type countingReferenceGraph struct {
	nodegraph.Port
	lists int
}

func (g *countingReferenceGraph) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	g.lists++
	return g.Port.ListNodes(ctx, filter)
}

func TestModuleRegistrationPolicyAndAllowlist(t *testing.T) {
	ctx := context.Background()
	g := nodegraph.NewMemGraph()
	counted := &countingReferenceGraph{Port: g}
	host := &stubHost{FakeBase: platformtest.NewBase(t), graph: counted}
	comp := references.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(references.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	if len(p.Routes) != 1 || !p.Routes["PUT /api/v1/sessions/tree/references"] {
		t.Fatalf("unexpected routes: %+v", p.Routes)
	}

	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	childA, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root", MachineID: "box", SessionID: "a", Title: "A",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	childB, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root, childA}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root", MachineID: "box", SessionID: "b", Title: "B",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []proto.SessionTreeNode{root, childA, childB} {
		if err := platformtest.PutTreeNode(ctx, g, n, false); err != nil {
			t.Fatal(err)
		}
	}

	// Sibling read denied before allowlist.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "a"), nodegraphwire.SessionNodeID("box", "b"), nodegraphwire.ActionRead); err != nil || dec.Allowed {
		t.Fatalf("Can(ActionRead) before allowlist = (%+v, %v), want Allowed=false", dec, err)
	}
	// Non-parent report denied.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "a"), nodegraphwire.SessionNodeID("box", "b"), nodegraphwire.ActionReport); err != nil || dec.Allowed {
		t.Fatalf("Can(ActionReport) non-parent = (%+v, %v), want Allowed=false", dec, err)
	}
	// Parent grants sibling access via tree_allow_siblings.
	host.agentSurface = true
	host.caller = sessiontree.NodeKey{MachineID: "box", SessionID: "root"}
	counted.lists = 0
	if _, ok, err := reg.RunTool(ctx, "tree_allow_siblings", json.RawMessage(`{"machine_id":"box","session_id":"a","siblings":[{"machine_id":"box","session_id":"b"}]}`)); !ok || err != nil {
		t.Fatalf("tree_allow_siblings = (%v, %v)", ok, err)
	}
	// The request resolves actor, child and siblings together, then validates against a fresh listing before writing.
	if counted.lists != 2 {
		t.Fatalf("tree_allow_siblings made %d graph listings, want 2", counted.lists)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "a"), nodegraphwire.SessionNodeID("box", "b"), nodegraphwire.ActionRead); err != nil || !dec.Allowed {
		t.Fatalf("Can(ActionRead) after allowlist = (%+v, %v), want Allowed=true", dec, err)
	}

	// User @-mention event grants read/message access.
	g.Emit(ctx, nodegraphwire.Event{
		Kind: nodegraphwire.UserMentionsSubmitted,
		Payload: nodegraph.MarshalSessionMentionsPayload(assistantwire.SessionMentionSubmission{
			MachineID: "box",
			SessionID: "b",
			MessageID: wireids.ClientMsgID("msg-1"),
			Text:      `<persona-context kind="context" url="persona://session/box/a">note</persona-context>`,
		}),
	})
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "b"), nodegraphwire.SessionNodeID("box", "a"), nodegraphwire.ActionRead); err != nil || !dec.Allowed {
		t.Fatalf("Can(ActionRead) after mention = (%+v, %v), want Allowed=true", dec, err)
	}
	// Quote grant gives read-only access (ActionMessage remains denied).
	if err := comp.CheckReference(ctx, "box", "b", "box", "a", sessiontree.ReferenceMessage); err == nil {
		t.Fatal("CheckReference(Message) with only quote grant should fail")
	}
	if err := comp.CheckReference(ctx, "box", "b", "box", "a", sessiontree.ReferenceRead); err != nil {
		t.Fatalf("CheckReference(Read) with quote grant = %v", err)
	}
	// Parent report allowed via CheckTreeReportParent / ActionReport; child cannot spawn under sibling.
	if err := comp.CheckTreeReportParent(ctx, sessiontree.NodeKey{MachineID: "box", SessionID: "a"}, sessiontree.NodeKey{MachineID: "box", SessionID: "root"}); err != nil {
		t.Fatalf("CheckTreeReportParent(a->root) = %v", err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "a"), nodegraphwire.SessionNodeID("box", "b"), nodegraphwire.ActionSpawn); err != nil || dec.Allowed {
		t.Fatalf("Can(ActionSpawn) sibling = (%+v, %v), want Allowed=false", dec, err)
	}

	// Read-only caller denied on PUT /api/v1/sessions/tree/references.
	p.FullOK = false
	recRO := httptest.NewRecorder()
	p.Mux.ServeHTTP(recRO, httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/references", bytes.NewReader([]byte(`{}`))))
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("read-only PUT /references = %d, want 403", recRO.Code)
	}
}

func TestModuleDefectsOnZeroOrNil(t *testing.T) {
	assertDefect := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Errorf("%s: expected defect panic", name)
				return
			}
			if _, ok := r.(defect.Defect); !ok {
				t.Errorf("%s: panic was %T, want defect.Defect", name, r)
			}
		}()
		fn()
	}
	assertDefect("New(nil)", func() { references.New(nil) })
	assertDefect("NewModule(nil)", func() { references.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(references.Module{})
	})
}

func TestProjectLeaderReferenceAccessWithDriftedHandle(t *testing.T) {
	ctx := context.Background()
	g := nodegraph.NewMemGraph()
	host := &stubHost{
		FakeBase: platformtest.NewBase(t),
		graph:    g,
		isProjectLeader: func(_ context.Context, _, session string) bool {
			return session == "lead-by-host"
		},
	}
	comp := references.New(host)

	now := time.Now().UTC()
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "main"}, now)
	if err != nil {
		t.Fatal(err)
	}
	proj := proto.SessionTreeNode{
		MachineID:       "assistant",
		SessionID:       "pn_alpha",
		ParentMachineID: "box",
		ParentSessionID: "main",
		RootMachineID:   "box",
		RootSessionID:   "main",
		Depth:           1,
		Kind:            proto.SessionTreeKindProject,
		State:           proto.SessionTreeStateActive,
		RuntimeMachine:  "box",
		ResumeHandle:    "stale-leader",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	for _, n := range []proto.SessionTreeNode{root, proj} {
		if err := platformtest.PutTreeNode(ctx, g, n, n.SessionID == "main"); err != nil {
			t.Fatal(err)
		}
	}
	// ConnManages carries direction_id="lead-by-meta" even while Src and ResumeHandle point to "stale-leader".
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "stale-leader"),
		Dst:    nodegraphwire.SessionNodeID("assistant", "pn_alpha"),
		Kind:   nodegraphwire.ConnManages,
		Source: nodegraphwire.SourceExplicitBinding,
		Meta:   nodegraph.MarshalManagesMeta("alpha", "lead-by-meta"),
	}); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"lead-by-host", "lead-by-meta", "worker-child"} {
		child := proto.SessionTreeNode{
			MachineID:       "box",
			SessionID:       sid,
			ParentMachineID: "assistant",
			ParentSessionID: "pn_alpha",
			RootMachineID:   "box",
			RootSessionID:   "main",
			Depth:           2,
			Kind:            proto.SessionTreeKindSession,
			State:           proto.SessionTreeStateActive,
			Observed:        true,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := platformtest.PutTreeNode(ctx, g, child, false); err != nil {
			t.Fatal(err)
		}
	}

	for _, leader := range []string{"lead-by-host", "lead-by-meta"} {
		if err := comp.CheckReference(ctx, "box", leader, "box", "main", sessiontree.ReferenceMessage); err != nil {
			t.Fatalf("project leader %s denied messaging main: %v", leader, err)
		}
	}
	if err := comp.CheckReference(ctx, "box", "worker-child", "box", "main", sessiontree.ReferenceMessage); err == nil {
		t.Fatal("regular project worker unexpectedly allowed to message main")
	}
}
