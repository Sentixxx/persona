package hub

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// A side chat goes to a node that opens them, with its question; a node too old for it, or one its manager has not
// reported yet, never gets it (it would make a plain branch and drop the question). A plain branch is relayed as
// before whatever the node.
func TestForkSideNeedsANodeThatTakesSides(t *testing.T) {
	for _, c := range []struct {
		name  string
		info  proto.NodeInfo
		body  string
		code  int
		calls int
	}{
		{"side, new node", proto.NodeInfo{Version: "t", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionSide}}, `{"side":true,"text":"why?"}`, 200, 1},
		{"side, old node", proto.NodeInfo{Version: "t", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.Sessions}}, `{"side":true,"text":"why?"}`, 409, 0},
		{"side, not reported", proto.NodeInfo{}, `{"side":true,"text":"why?"}`, 409, 0},
		{"branch, old node", proto.NodeInfo{Version: "t", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.Sessions}}, `{"at_item_id":"u#0"}`, 200, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTestHub(t)
			var mu sync.Mutex
			var got []map[string]any
			pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != "session.fork" {
					return map[string]any{}, nil
				}
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				got = append(got, p)
				mu.Unlock()
				return map[string]any{"session_id": "side-1"}, nil
			})
			m := h.byID["box"]
			m.mu.Lock()
			m.info = c.info
			m.mu.Unlock()
			code, body := call(t, h.routes(), "POST", "/api/v1/sessions/box/s1/fork", h.cfg.Token, c.body)
			if code != c.code {
				t.Fatalf("code %d, want %d: %s", code, c.code, body)
			}
			if c.code == 409 && body["code"] != "side_unsupported" {
				t.Fatalf("409 without side_unsupported: %s", body)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) != c.calls {
				t.Fatalf("node asked %d times, want %d", len(got), c.calls)
			}
			if c.calls == 1 && got[0]["session_id"] != "s1" {
				t.Fatalf("node params %v", got[0])
			}
			if c.calls == 1 && strings.Contains(c.body, "side") && got[0]["text"] != "why?" {
				t.Fatalf("the question did not reach the node: %v", got[0])
			}
		})
	}
}
