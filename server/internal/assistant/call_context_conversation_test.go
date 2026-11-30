package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type capturedCallCtx struct {
	cc          connector.CallContext
	hasCallCtx  bool
	ownerCaller bool
}

type callCtxCaptureExt struct {
	*guestExt
	calls []capturedCallCtx
}

func (e *callCtxCaptureExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	cc, ok := connector.CallContextOf(ctx)
	e.calls = append(e.calls, capturedCallCtx{
		cc:          cc,
		hasCallCtx:  ok,
		ownerCaller: connector.OwnerCallerOf(ctx),
	})
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}

func TestMCPCallSetsCallContextConversationIDOnlyForOwnerAssistantConversations(t *testing.T) {
	_, s, base := guestService(t)
	ext := &callCtxCaptureExt{guestExt: base}
	s.SetExtensions(ext)
	ctx := context.Background()

	// 1. Authenticated owner assistant conversation (side/direction) -> ConversationID propagated.
	res := s.mcpCall(ctx, "server", "owner-side-conv", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("owner assistant call failed: %+v", res)
	}
	if len(ext.calls) != 1 || !ext.calls[0].hasCallCtx || !ext.calls[0].ownerCaller || ext.calls[0].cc.ConversationID != "owner-side-conv" {
		t.Fatalf("owner assistant call = %+v, want hasCallCtx=true ownerCaller=true conversation_id=owner-side-conv", ext.calls)
	}

	// 2. Guest conversation -> ConversationID strictly empty and OwnerCaller false.
	if err := s.guestSet(ctx, "server", "guest-sess", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "guest-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("guest call failed: %+v", res)
	}
	if len(ext.calls) != 2 || !ext.calls[1].hasCallCtx || ext.calls[1].ownerCaller || ext.calls[1].cc.ConversationID != "" {
		t.Fatalf("guest call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[1])
	}

	// 3. Coding agent call (assistant == false) -> ConversationID strictly empty and OwnerCaller false.
	res = s.mcpCall(ctx, "server", "agent-sess", "lark_agent_reply", json.RawMessage(`{}`), false)
	if res.IsError {
		t.Fatalf("coding agent call failed: %+v", res)
	}
	if len(ext.calls) != 3 || !ext.calls[2].hasCallCtx || ext.calls[2].ownerCaller || ext.calls[2].cc.ConversationID != "" {
		t.Fatalf("coding agent call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[2])
	}

	// 4. Meeting room conversation -> ConversationID strictly empty and OwnerCaller false.
	if err := s.guestSetRoom(ctx, "server", "room-sess", "rec-1"); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "room-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("meeting room call failed: %+v", res)
	}
	if len(ext.calls) != 4 || !ext.calls[3].hasCallCtx || ext.calls[3].ownerCaller || ext.calls[3].cc.ConversationID != "" {
		t.Fatalf("meeting room call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[3])
	}

	// 5. Background supervisor session -> CallContext explicitly attached with empty ConversationID
	// (so downstream Manager.callConnector does not backfill from asker.session).
	setSettings(t, s, func(v *Settings) { v.Main = "conv-main"; v.BackgroundSupervisor = "bg-sup-sess" })
	res = s.mcpCall(ctx, "server", "bg-sup-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("background supervisor call failed: %+v", res)
	}
	if len(ext.calls) != 5 || !ext.calls[4].hasCallCtx || !ext.calls[4].ownerCaller || ext.calls[4].cc.ConversationID != "" {
		t.Fatalf("background supervisor call = %+v, want hasCallCtx=true ownerCaller=true empty conversation_id", ext.calls[4])
	}

	// 6. Forked round branch of background supervisor -> also attaches explicit empty CallContext.
	s.registerBackgroundRoundFork(ctx, "server", "bg-sup-fork-1", "bg-sup-sess")
	res = s.mcpCall(ctx, "server", "bg-sup-fork-1", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("background supervisor fork call failed: %+v", res)
	}
	if len(ext.calls) != 6 || !ext.calls[5].hasCallCtx || !ext.calls[5].ownerCaller || ext.calls[5].cc.ConversationID != "" {
		t.Fatalf("background supervisor fork call = %+v, want hasCallCtx=true ownerCaller=true empty conversation_id", ext.calls[5])
	}

	// 7. Regular owner main conversation -> ConversationID propagated.
	res = s.mcpCall(ctx, "server", "conv-main", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("owner main call failed: %+v", res)
	}
	if len(ext.calls) != 7 || !ext.calls[6].hasCallCtx || !ext.calls[6].ownerCaller || ext.calls[6].cc.ConversationID != "conv-main" {
		t.Fatalf("owner main call = %+v, want hasCallCtx=true ownerCaller=true conversation_id=conv-main", ext.calls[6])
	}
}
