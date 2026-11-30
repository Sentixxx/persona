package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type callCtxCaptureExt struct {
	*guestExt
	contexts []connector.CallContext
}

func (e *callCtxCaptureExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	cc, _ := connector.CallContextOf(ctx)
	e.contexts = append(e.contexts, cc)
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}

func TestMCPCallSetsCallContextConversationIDOnlyForOwnerAssistantConversations(t *testing.T) {
	_, s, base := guestService(t)
	ext := &callCtxCaptureExt{guestExt: base}
	s.SetExtensions(ext)
	ctx := context.Background()

	// 1. Authenticated owner assistant conversation -> ConversationID propagated.
	res := s.mcpCall(ctx, "server", "owner-side-conv", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("owner assistant call failed: %+v", res)
	}
	if len(ext.contexts) != 1 || ext.contexts[0].ConversationID != "owner-side-conv" {
		t.Fatalf("owner assistant call context = %+v, want conversation_id=owner-side-conv", ext.contexts)
	}

	// 2. Guest conversation -> ConversationID strictly empty.
	if err := s.guestSet(ctx, "server", "guest-sess", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "guest-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("guest call failed: %+v", res)
	}
	if len(ext.contexts) != 2 || ext.contexts[1].ConversationID != "" {
		t.Fatalf("guest call context = %+v, want empty conversation_id", ext.contexts)
	}

	// 3. Coding agent call (assistant == false) -> ConversationID strictly empty.
	res = s.mcpCall(ctx, "server", "agent-sess", "lark_agent_reply", json.RawMessage(`{}`), false)
	if res.IsError {
		t.Fatalf("coding agent call failed: %+v", res)
	}
	if len(ext.contexts) != 3 || ext.contexts[2].ConversationID != "" {
		t.Fatalf("coding agent call context = %+v, want empty conversation_id", ext.contexts)
	}

	// 4. Meeting room conversation -> ConversationID strictly empty.
	if err := s.guestSetRoom(ctx, "server", "room-sess", "rec-1"); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "room-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("meeting room call failed: %+v", res)
	}
	if len(ext.contexts) != 4 || ext.contexts[3].ConversationID != "" {
		t.Fatalf("meeting room call context = %+v, want empty conversation_id", ext.contexts)
	}

	// 5. Background supervisor session -> ConversationID strictly empty.
	setSettings(t, s, func(v *Settings) { v.Main = "conv-main"; v.BackgroundSupervisor = "bg-sup-sess" })
	res = s.mcpCall(ctx, "server", "bg-sup-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("background supervisor call failed: %+v", res)
	}
	if len(ext.contexts) != 5 || ext.contexts[4].ConversationID != "" {
		t.Fatalf("background supervisor call context = %+v, want empty conversation_id", ext.contexts)
	}
}
