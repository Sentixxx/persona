package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type callCtxProbeConnector struct {
	mu  sync.Mutex
	got []connector.CallContext
}

func (c *callCtxProbeConnector) ID() string   { return "probe" }
func (c *callCtxProbeConnector) Name() string { return "Probe" }

func (c *callCtxProbeConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools},
		AgentTools:   []string{"probe_ping"},
	}
}

func (c *callCtxProbeConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}

func (c *callCtxProbeConnector) Tools() []proto.Tool {
	return []proto.Tool{{Name: "probe_ping"}}
}

func (c *callCtxProbeConnector) Call(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
	cc, _ := connector.CallContextOf(ctx)
	c.mu.Lock()
	c.got = append(c.got, cc)
	c.mu.Unlock()
	return cc.ConversationID, nil
}

func (c *callCtxProbeConnector) snapshot() []connector.CallContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.CallContext(nil), c.got...)
}

func TestCallContextConversationIDPassthrough(t *testing.T) {
	h := newTestManager(t)
	probe := &callCtxProbeConnector{}
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(probe); err != nil {
		t.Fatal(err)
	}
	ownerCtx := connector.WithOwnerCaller(context.Background())

	// 1. Direct owner assistant call without CallContext backfills ConversationID from asker.session.
	res, handled := h.CallTool(ownerCtx, "box", "conv-origin-1", "probe_ping", json.RawMessage(`{}`), true)
	if !handled || res.IsError {
		t.Fatalf("owner assistant call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 1 || got[0].ConversationID != "conv-origin-1" {
		t.Fatalf("owner assistant call context = %+v, want conversation_id=conv-origin-1", got)
	}

	// 2. Unverified / non-owner assistant call (e.g. guest or room) does not backfill ConversationID.
	res, handled = h.CallTool(context.Background(), "box", "guest-conv-1", "probe_ping", json.RawMessage(`{}`), true)
	if !handled || res.IsError {
		t.Fatalf("non-owner assistant call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 2 || got[1].ConversationID != "" {
		t.Fatalf("non-owner assistant call context = %+v, want empty conversation_id", got)
	}

	// 3. Non-assistant (agent) call strips any pre-existing ConversationID and leaves it empty.
	prefilled := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: "should-strip"})
	res, handled = h.CallTool(prefilled, "box", "agent-sess-1", "probe_ping", json.RawMessage(`{}`), false)
	if !handled || res.IsError {
		t.Fatalf("agent call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 3 || got[2].ConversationID != "" || got[2].Track != "main" {
		t.Fatalf("agent call context = %+v, want empty conversation_id with track preserved", got)
	}

	// 4. Empty session or empty machine strips ConversationID even with OwnerCaller set.
	res, handled = h.CallTool(prefilled, "box", "", "probe_ping", json.RawMessage(`{}`), true)
	if !handled || res.IsError {
		t.Fatalf("empty session call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 4 || got[3].ConversationID != "" {
		t.Fatalf("empty session call context = %+v, want empty conversation_id", got)
	}

	// 5. Direct callConnector with owner caller and no CallContext populates ConversationID from asker.session.
	res = h.callConnector(ownerCtx, asker{machine: "box", session: "conv-direct-2"}, "probe_ping", json.RawMessage(`{}`))
	if res.IsError {
		t.Fatalf("direct owner call failed: %+v", res)
	}
	if got := probe.snapshot(); len(got) != 5 || got[4].ConversationID != "conv-direct-2" {
		t.Fatalf("direct owner call context = %+v, want conversation_id=conv-direct-2", got)
	}

	// 6. Regular owner conversation (main and direction tracks) preserves ConversationID and track metadata.
	mainCtx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: "conv-canonical-3"})
	res = h.callConnector(mainCtx, asker{machine: "box", session: "conv-alias-3"}, "probe_ping", json.RawMessage(`{}`))
	if res.IsError {
		t.Fatalf("canonical owner call failed: %+v", res)
	}
	if got := probe.snapshot(); len(got) != 6 || got[5].ConversationID != "conv-canonical-3" || got[5].Track != "main" {
		t.Fatalf("canonical owner call context = %+v, want conversation_id=conv-canonical-3 track=main", got)
	}

	dirCtx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "work", TrackKind: "project", ConversationID: "conv-dir-4"})
	res, handled = h.CallTool(dirCtx, "box", "conv-dir-4", "probe_ping", json.RawMessage(`{}`), true)
	if !handled || res.IsError {
		t.Fatalf("direction owner call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 7 || got[6].ConversationID != "conv-dir-4" || got[6].Track != "work" || got[6].TrackKind != "project" {
		t.Fatalf("direction owner call context = %+v, want conversation_id=conv-dir-4 track=work kind=project", got)
	}

	// 7. Explicitly attached CallContext with empty ConversationID (e.g. background supervisor via mcpCallWithOrigin)
	// must NOT be backfilled from asker.session even when OwnerCaller is set.
	bgZeroCtx := connector.WithCallContext(ownerCtx, connector.CallContext{})
	res, handled = h.CallTool(bgZeroCtx, "box", "bg-sup-sess", "probe_ping", json.RawMessage(`{}`), true)
	if !handled || res.IsError {
		t.Fatalf("background supervisor zero CallContext call failed: handled=%v res=%+v", handled, res)
	}
	if got := probe.snapshot(); len(got) != 8 || got[7].ConversationID != "" {
		t.Fatalf("background supervisor zero CallContext = %+v, want empty conversation_id", got)
	}

	bgTrackCtx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main"})
	res = h.callConnector(bgTrackCtx, asker{machine: "box", session: "bg-sup-fork-1"}, "probe_ping", json.RawMessage(`{}`))
	if res.IsError {
		t.Fatalf("background supervisor fork call failed: %+v", res)
	}
	if got := probe.snapshot(); len(got) != 9 || got[8].ConversationID != "" || got[8].Track != "main" {
		t.Fatalf("background supervisor fork CallContext = %+v, want empty conversation_id with track=main", got)
	}
}

func TestCallContextConversationIDConcurrentIsolation(t *testing.T) {
	h := newTestManager(t)
	probe := &callCtxProbeConnector{}
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(probe); err != nil {
		t.Fatal(err)
	}
	ownerCtx := connector.WithOwnerCaller(context.Background())

	const workers = 18
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 3 {
			case 0:
				// Direct call without CallContext -> backfills asker.session.
				conv := fmt.Sprintf("conv-direct-race-%d", idx)
				res, handled := h.CallTool(ownerCtx, "box", conv, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d direct failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != conv {
					errs <- fmt.Errorf("worker %d direct got conversation_id %+v, want %q", idx, res.Content, conv)
				}
			case 1:
				// Regular owner conversation with explicit ConversationID -> preserved.
				conv := fmt.Sprintf("conv-owner-race-%d", idx)
				ctx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main", ConversationID: conv})
				res, handled := h.CallTool(ctx, "box", conv, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d owner failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != conv {
					errs <- fmt.Errorf("worker %d owner got conversation_id %+v, want %q", idx, res.Content, conv)
				}
			case 2:
				// Background supervisor with explicit empty CallContext -> stays empty.
				bgSess := fmt.Sprintf("bg-sup-race-%d", idx)
				ctx := connector.WithCallContext(ownerCtx, connector.CallContext{Track: "main"})
				res, handled := h.CallTool(ctx, "box", bgSess, "probe_ping", json.RawMessage(`{}`), true)
				if !handled || res.IsError {
					errs <- fmt.Errorf("worker %d background failed: handled=%v res=%+v", idx, handled, res)
					return
				}
				if len(res.Content) != 1 || res.Content[0].Text != "" {
					errs <- fmt.Errorf("worker %d background got conversation_id %+v, want empty", idx, res.Content)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
