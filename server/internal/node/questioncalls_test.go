package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestQuestionCompletionUsesScopedToolUseID(t *testing.T) {
	q := &questionCalls{}
	now := time.Now()
	request := hookInput{HookEventName: "PermissionRequest", SessionID: "session-one", AgentID: "agent-one",
		ToolName: "AskUserQuestion", ToolInput: json.RawMessage(`{"questions":[{"question":"Which?"}]}`)}
	const toolUseID = "toolu_shared"
	watch := func(in hookInput) (context.Context, func() bool) {
		pre := in
		pre.HookEventName, pre.ToolUseID = "PreToolUse", toolUseID
		q.before(pre, now)
		ctx, answered, stop, id := q.watch(context.Background(), in, "a1", false)
		t.Cleanup(stop)
		if id != toolUseID || answered() || ctx.Err() != nil {
			t.Fatalf("PermissionRequest did not wait for %q: id=%q answered=%v err=%v", toolUseID, id, answered(), ctx.Err())
		}
		return ctx, answered
	}
	ctx, answered := watch(request)
	otherSession, otherAgent, otherTool := request, request, request
	otherSession.SessionID = "session-two"
	otherAgent.AgentID = "agent-two"
	otherTool.ToolName = "OtherTool"
	for _, other := range []hookInput{otherSession, otherAgent, otherTool} {
		otherCtx, otherAnswered := watch(other)
		t.Cleanup(func() {
			if otherAnswered() || otherCtx.Err() != nil {
				t.Errorf("receipt affected another scope: session=%q agent=%q tool=%q", other.SessionID, other.AgentID, other.ToolName)
			}
		})
	}
	post := request
	post.HookEventName, post.ToolUseID = "PostToolUse", toolUseID
	post.ToolInput = json.RawMessage(`{"annotations":{},"metadata":{"source":"terminal"}}`)
	q.complete(post, now)
	if !answered() || ctx.Err() != context.Canceled {
		t.Fatalf("receipt with different input did not cancel its waiter: answered=%v err=%v", answered(), ctx.Err())
	}
	resumed, resumedAnswered, stop, id := q.watch(context.Background(), request, "a1", true)
	defer stop()
	if id != toolUseID || !resumedAnswered() || resumed.Err() != context.Canceled {
		t.Fatalf("resumed PermissionRequest missed its receipt: id=%q answered=%v err=%v", id, resumedAnswered(), resumed.Err())
	}
}
