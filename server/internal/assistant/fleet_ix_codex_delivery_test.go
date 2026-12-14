package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTerminalCodexAnswerQueue(t *testing.T) {
	for _, finish := range []string{"confirmed", "session ended", "unconfirmed"} {
		t.Run(finish, func(t *testing.T) {
			ft, node := newCardFleet(t, false)
			s := ft.s
			ix := proto.Interaction{
				ID: "cxq_queue", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true,
				ToolName: "request_user_input_async", Questions: []proto.Question{{Question: "Color?"}},
				CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute),
			}
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			listCodex(s, ix)
			h := s.fleetHandler(http.NotFoundHandler())
			post := func(answer string) (int, string) {
				req := httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve",
					strings.NewReader(`{"answers":{"Color?":"`+answer+`"}}`))
				req.Header.Set("Prefer", "respond-async")
				out := httptest.NewRecorder()
				h.ServeHTTP(out, req)
				return out.Code, out.Body.String()
			}
			for _, answer := range []string{"Green", "Red", "Green"} {
				if code, body := post(answer); code != http.StatusAccepted || !strings.Contains(body, `"status":"queued"`) {
					t.Fatalf("submit %s = %d %s, want queued", answer, code, body)
				}
			}
			attempts := func() int {
				node.mu.Lock()
				defer node.mu.Unlock()
				return len(node.answers)
			}
			waitForCondition(t, 4*time.Second, "the busy answer attempt", func() bool { return attempts() >= 1 })
			if current, ok := s.pendingIx(ix.ID); !ok || current.AnswerDelivery != proto.AnswerQueued {
				t.Fatalf("question should remain pending: %+v", current)
			}
			listCodex(s) // the inventory withdrawal can race the answer receipt
			waitForCondition(t, 500*time.Millisecond, "the immediate inventory recheck", func() bool { return attempts() == 2 })
			if current, ok := s.pendingIx(ix.ID); !ok || current.AnswerDelivery != proto.AnswerQueued {
				t.Fatal("inventory withdrawal did not keep the queued question pending")
			}
			node.mu.Lock()
			switch finish {
			case "confirmed":
				node.err = nil
			case "session ended":
				node.err = &rpc.Error{Code: proto.CodexAnswerGone}
			case "unconfirmed":
				node.err = &rpc.Error{Code: proto.AnswerUnconfirmed}
			}
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "the queued answer delivery result", func() bool {
				current, ok := s.pendingIx(ix.ID)
				if finish == "unconfirmed" {
					return ok && current.AnswerDelivery == proto.AnswerUnconfirmed
				}
				return !ok
			})
			if finish == "confirmed" {
				listCodex(s, ix)
				if _, ok := s.pendingIx(ix.ID); ok {
					t.Fatal("an in-flight inventory brought back a confirmed question")
				}
			}
			if finish == "unconfirmed" {
				if code, body := post("Green"); code != http.StatusConflict || !strings.Contains(body, "unconfirmed") {
					t.Fatalf("repeat after an unconfirmed write = %d %s", code, body)
				}
			}
			node.mu.Lock()
			defer node.mu.Unlock()
			if len(node.answers) != 3 {
				t.Fatalf("expected a busy probe, a recheck and a delivery attempt, got %d", len(node.answers))
			}
			for _, req := range node.answers {
				res, _ := json.Marshal(req["resolution"])
				if req["wait_until_idle"] != true || !strings.Contains(string(res), `"Color?":"Green"`) {
					t.Fatalf("the first queued answer must win: %v", req)
				}
			}
		})
	}
}
