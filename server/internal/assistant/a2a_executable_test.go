package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type a2aExecTestHub struct {
	*a2aTestHub
	info      map[string]proto.NodeInfo
	infoErr   error
	infoWait  bool
	infoCalls []string
}

func (h *a2aExecTestHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == "node.info" {
		h.mu.Lock()
		h.infoCalls = append(h.infoCalls, call.Device)
		wait, err, info := h.infoWait, h.infoErr, h.info[call.Device]
		h.mu.Unlock()
		if wait {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(info)
	}
	return h.a2aTestHub.DeviceCall(ctx, call)
}

func (h *a2aExecTestHub) nodeInfoCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.infoCalls))
	copy(out, h.infoCalls)
	return out
}

func a2aExecFixture(t *testing.T) (*Service, *a2aExecTestHub, *memA2AStore) {
	t.Helper()
	st := newMemA2AStore()
	f := newFakeHub()
	f.hello.Locale = "en"
	f.hello.Agents.A2A = assistantwire.A2AConfig{}
	f.devices = []Device{
		{ID: "mac", Name: "Mac", Home: "/home/mac", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "box", Name: "Box", Home: "/home/box", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	f.sessions["mac"] = []proto.Session{{SessionID: "caller-0001", Title: "Caller", Status: proto.StatusWorking, Agent: "claude"}}
	f.sessions["box"] = []proto.Session{{SessionID: "target-0001", Title: "Target", Status: proto.StatusIdle, Agent: "codex"}}
	h := &a2aExecTestHub{
		a2aTestHub: &a2aTestHub{fakeHub: f},
		info: map[string]proto.NodeInfo{
			"mac": {OS: "darwin", Executable: "/Applications/Persona.app/Contents/MacOS/persona-node"},
			"box": {OS: "linux", Executable: "/opt/task tools/persona-node"},
		},
	}
	s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.discoveredAllowAll = true
	return s, h, st
}

func a2aSentText(t *testing.T, call DeviceCall) string {
	t.Helper()
	var p struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(call.Params, &p); err != nil {
		t.Fatalf("decode sent params: %v (%s)", err, call.Params)
	}
	return p.Text
}

func seedA2ATask(t *testing.T, st *memA2AStore, row db.A2ARow, body a2aBody) *a2aTask {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	row.Body = raw
	created, err := decodeA2A(st.A2ACreate(t.Context(), row))
	if err != nil || created == nil {
		t.Fatalf("seed task: %+v %v", created, err)
	}
	return created
}

// The executable line these tests used to check left the A2A message with d55fad9250 (the wrapper is just the text now).

func TestGoldenA2AMessageCallerLanguages(t *testing.T) {
	locales := []string{"en", "zh-Hans", "ja"}
	for _, locale := range locales {
		t.Run("deliver_terminal_request/"+locale, func(t *testing.T) {
			s, h, st := a2aExecFixture(t)
			h.hello.Locale = locale
			tk := seedA2ATask(t, st, db.A2ARow{
				ID: "a2a-task-0001", Owner: "session:mac/caller-0001", Request: "req-1", Context: "ctx-1",
				SourceMachine: "mac", SourceSession: "caller-0001", TargetMachine: "box", TargetSession: "target-0001",
				State: a2aSubmitted,
			}, a2aBody{
				Wake:   true,
				Events: []a2aEvent{{Seq: 1, ID: "req-1", Kind: "message", State: a2aSubmitted, Text: "Inspect the build.", Delivery: a2aQueued}},
			})
			processMemA2A(t, s, st, s.a2aConfig(t.Context()), tk.ID)
			golden(t, "a2a_message.terminal_request."+locale, a2aSentText(t, h.sentCalls()[0]))
		})

		t.Run("deliver_terminal_reply/"+locale, func(t *testing.T) {
			s, h, st := a2aExecFixture(t)
			h.hello.Locale = locale
			h.sessions["mac"] = []proto.Session{{SessionID: "caller-0001", Title: "Caller", Status: proto.StatusIdle, Agent: "codex"}}
			tk := seedA2ATask(t, st, db.A2ARow{
				ID: "a2a-task-0001", Owner: "session:mac/caller-0001", Request: "req-1", Context: "ctx-1",
				SourceMachine: "mac", SourceSession: "caller-0001", TargetMachine: "box", TargetSession: "target-0001",
				State: a2aInput,
			}, a2aBody{
				Wake: true,
				Events: []a2aEvent{
					{Seq: 1, ID: "req-1", Kind: "message", State: a2aSubmitted, Text: "Inspect the build.", Delivery: a2aDelivered},
					{Seq: 2, ID: "ask-1", Kind: "status", State: a2aInput, Text: "Which build target?", Delivery: a2aQueued},
				},
			})
			processMemA2A(t, s, st, s.a2aConfig(t.Context()), tk.ID)
			golden(t, "a2a_message.terminal_reply."+locale, a2aSentText(t, h.sentCalls()[0]))
		})

		t.Run("deliver_mcp_request/"+locale, func(t *testing.T) {
			s, h, st := a2aExecFixture(t)
			h.hello.Locale = locale
			h.sessions["box"] = []proto.Session{{SessionID: "target-0001", Title: "Target", Status: proto.StatusIdle, Agent: "claude"}}
			tk := seedA2ATask(t, st, db.A2ARow{
				ID: "a2a-task-0001", Owner: "session:mac/caller-0001", Request: "req-1", Context: "ctx-1",
				SourceMachine: "mac", SourceSession: "caller-0001", TargetMachine: "box", TargetSession: "target-0001",
				State: a2aSubmitted,
			}, a2aBody{
				Wake:   true,
				Events: []a2aEvent{{Seq: 1, ID: "req-1", Kind: "message", State: a2aSubmitted, Text: "Inspect the build.", Delivery: a2aQueued}},
			})
			processMemA2A(t, s, st, s.a2aConfig(t.Context()), tk.ID)
			golden(t, "a2a_message.mcp_request."+locale, a2aSentText(t, h.sentCalls()[0]))
		})

		t.Run("launch_codex/"+locale, func(t *testing.T) {
			s, h, st := a2aExecFixture(t)
			h.hello.Locale = locale
			h.fakeModel(t)
			h.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
			h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
				row.SessionID = args["session_id"].(string)
				return nil
			}
			tk := seedA2ATask(t, st, db.A2ARow{
				ID: "a2a-task-0001", Owner: "session:mac/caller-0001", Request: "launch-1", Context: "ctx-1",
				SourceMachine: "mac", SourceSession: "caller-0001", TargetMachine: "box", TargetSession: "sub-0001",
				State: a2aSubmitted,
			}, a2aBody{
				Wake:   true,
				Launch: &a2aLaunch{CWD: "/code/app", Launcher: "codex", Pending: true, Subagent: true},
				Events: []a2aEvent{{Seq: 1, ID: "launch-1", Kind: "message", State: a2aSubmitted, Text: "Run the Linux checks.", Delivery: a2aQueued}},
			})
			processMemA2A(t, s, st, s.a2aConfig(t.Context()), tk.ID)
			waitFor(t, "launch_codex golden finished", func() bool {
				cur, err := decodeA2A(st.A2AGet(t.Context(), tk.ID))
				return err == nil && cur != nil && !cur.Launch.Pending
			})
			golden(t, "a2a_message.launch_codex."+locale, h.starts[0]["prompt"].(string))
		})
	}
}
