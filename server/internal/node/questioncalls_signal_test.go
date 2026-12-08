package node

import (
	"context"
	"testing"
	"time"
)

func TestQuestionCallsCompleteUnpairedSingleWaiter(t *testing.T) {
	var q questionCalls
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	in := hookInput{
		SessionID: "sess-1",
		ToolName:  "AskUserQuestion",
		ToolInput: []byte(`{"questions":[{"question":"Deploy?"}]}`),
	}
	ctx, answered, stop, id := q.watch(context.Background(), in, "att-1", false)
	defer stop()
	if id != "" {
		t.Fatalf("expected unpaired waiter without PreToolUse, got id=%q", id)
	}
	q.complete(hookInput{SessionID: "sess-1", ToolName: "AskUserQuestion", ToolUseID: "toolu_late"}, now)
	if !answered() {
		t.Fatal("expected single unpaired waiter in scope to be cancelled on PostToolUse")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("expected waiter context to be cancelled")
	}
}

func TestQuestionCallsCancelScope(t *testing.T) {
	var q questionCalls
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	in := hookInput{
		SessionID: "sess-scope",
		ToolName:  "AskUserQuestion",
		ToolInput: []byte(`{"questions":[{"question":"Proceed?"}]}`),
	}
	ctx, answered, stop, _ := q.watch(context.Background(), in, "att-1", false)
	defer stop()

	otherIn := hookInput{
		SessionID: "sess-other",
		ToolName:  "AskUserQuestion",
		ToolInput: []byte(`{"questions":[{"question":"Other?"}]}`),
	}
	_, otherAnswered, stopOther, _ := q.watch(context.Background(), otherIn, "att-2", false)
	defer stopOther()

	q.cancelScope(permissionScope(in), now)
	if !answered() {
		t.Fatal("expected waiter in cancelled scope to be marked answered")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("expected waiter context in cancelled scope to be cancelled")
	}
	if otherAnswered() {
		t.Fatal("expected waiter in different scope to remain pending")
	}
}
