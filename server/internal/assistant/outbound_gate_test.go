package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type outboundCallerExtension struct {
	sourcePermissionExtension
	gate outboundgate.Gate
}

func (*outboundCallerExtension) ConnectorTool(name string) bool { return name == "mail_send" }

func (e *outboundCallerExtension) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, _ bool) (proto.ToolResult, bool) {
	caller := outboundgate.CallerOf(ctx)
	if !caller.Known() {
		caller = outboundgate.NewCaller(machine, session)
	}
	err := e.gate.CheckAgentWrite(ctx, caller, name, string(args))
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.TextResult("sent", false), true
}

func TestOutboundNodeCallUsesResolvedSession(t *testing.T) {
	ft := newFleetTest(t)
	ft.s.ext = &outboundCallerExtension{gate: ft.s.outboundGate()}
	if _, err := ft.s.SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{MachineID: "mac", SessionID: "restricted"}); err != nil {
		t.Fatal(err)
	}
	tree := ft.s.sessionTreeStore()
	child, err := tree.SessionTreeSpawnChild(t.Context(), proto.SessionTreeSpawnRequest{
		ParentMachineID: "mac", ParentSessionID: "restricted", SessionID: "child-tree-id",
	})
	if err != nil {
		t.Fatal(err)
	}
	runtimeID := "child-runtime-id"
	if _, err := tree.SessionTreePatchRuntime(t.Context(), proto.SessionTreeRuntimePatch{
		Machine: "mac", Session: "child-tree-id", ResumeHandle: &runtimeID,
	}, child.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	projStore := ft.s.projectStore()
	if err := projStore.InitializeProjectTree(t.Context(), "mac", "main"); err != nil {
		t.Fatal(err)
	}
	projRec, err := projStore.CreateProject(t.Context(), assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "p1", Name: "p1", Status: "active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	projKey := projects.ProjectNodeKey(projRec.NodeKey)
	projNode, err := tree.SessionTreeGet(t.Context(), projKey.MachineID, projKey.SessionID)
	if err != nil || projNode == nil {
		t.Fatalf("project node %+v: %v", projKey, err)
	}
	projRuntimeID := "proj-runtime-id"
	if _, err := tree.SessionTreePatchRuntime(t.Context(), proto.SessionTreeRuntimePatch{
		Machine: projKey.MachineID, Session: projKey.SessionID, ResumeHandle: &projRuntimeID,
	}, projNode.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, session, pane, tree string
		refused                   bool
		blocker                   string
	}{
		{name: "older node forwards no session", session: ""},
		{name: "Windows node forwards an ordinary session", session: "standalone"},
		{name: "session in a tree", session: "restricted", refused: true},
		{name: "pane in a tree without a routing session", pane: "restricted", refused: true},
		{name: "spawn hint names the tree session", session: "runtime-session", tree: "restricted", refused: true},
		{name: "older node forwards the child runtime session", session: runtimeID, refused: true, blocker: "child-tree-id"},
		{name: "bound project manager forwards tree hint from runtime machine", session: projRuntimeID, tree: projKey.SessionID, refused: true, blocker: projKey.SessionID},
		{name: "older node forwards bound project manager runtime session", session: projRuntimeID, refused: true, blocker: projKey.SessionID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"name": "mail_send", "args": map[string]string{"body": "Hello", "tree_session_id": "unrelated"},
				"session_id": tc.session, "visibility_session_id": tc.pane, "tree_session_id": tc.tree,
			})
			if err != nil {
				t.Fatal(err)
			}
			out, handled, err := ft.s.NodeRequest(t.Context(), "mac", "mcp.call", raw)
			res, ok := out.(proto.ToolResult)
			if err != nil || !handled || !ok || res.IsError != tc.refused {
				t.Fatalf("result=%+v handled=%v err=%v", out, handled, err)
			}
			if tc.blocker != "" && (len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, tc.blocker)) {
				t.Fatalf("refusal did not identify the tree child: %+v", res)
			}
		})
	}
}

// The outbound gate reads the service's own session tree: a grandchild under a child that withholds outbound is
// refused even after a config edit gives it outbound back, a session in no tree passes, and a secret is refused for
// any caller. message_send refuses before it sends anything.
func TestOutboundGateFollowsTheSessionTree(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := i18n.With(context.Background(), i18n.En)
	if _, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root",
		Policy: &proto.SessionTreePolicy{MaxDepth: 3, MaxActiveChildren: 4, MaxTreeActive: 8, AllowWrite: true, AllowOutbound: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "box", ParentSessionID: "root",
		SessionID: "lead", Policy: &proto.SessionTreePolicy{AllowOutbound: false}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "box", ParentSessionID: "lead",
		SessionID: "worker", Policy: &proto.SessionTreePolicy{AllowOutbound: true}}); err == nil {
		t.Fatal("a spawn under a parent without outbound granted it")
	}
	if _, err := s.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "box", ParentSessionID: "lead",
		SessionID: "worker"}); err != nil {
		t.Fatal(err)
	}
	// Forge the worker's stored policy as an edit could leave it: the ancestor still wins.
	n, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "worker")
	n.Policy.AllowOutbound = true
	s.sessionTree.mu.Lock()
	s.sessionTree.nodes[sessiontree.KeyOf(*n)] = *n
	s.sessionTree.mu.Unlock()

	if err := s.checkOutbound(ctx, "box", "root", "message_send", "hello"); err != nil {
		t.Fatalf("the root allows outbound: %v", err)
	}
	for _, sid := range []string{"lead", "worker"} {
		err := s.checkOutbound(ctx, "box", sid, "message_send", "hello")
		if err == nil || !strings.Contains(err.Error(), "lead") { // names the blocking ancestor, in the service language
			t.Fatalf("%s: %v", sid, err)
		}
	}
	if err := s.checkOutbound(ctx, "box", "elsewhere", "message_send", "hello"); err != nil {
		t.Fatalf("a session in no tree: %v", err)
	}
	trigger := outboundgate.WithCaller(ctx, outboundgate.NewCaller("box", "worker"))
	if err := s.checkInboxOutbound(trigger, "box", "elsewhere", "hello"); err == nil || !strings.Contains(err.Error(), "lead") {
		t.Fatalf("automatic Inbox reply triggered by a restricted session: %v", err)
	}
	key := "AKIA" + strings.Repeat("Q", 16)
	if err := s.checkOutbound(ctx, "box", "elsewhere", "message_send", "key "+key); err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("secret: %v", err)
	}
}
