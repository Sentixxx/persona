package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type privacyHub struct {
	*fakeHub
	phoneCalls int
}

func (f *privacyHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == assistantwire.AppPhone {
		f.phoneCalls++
		if p.Method == assistantwire.PhoneTools {
			return json.Marshal(map[string]any{"tools": []proto.Tool{{Name: "phone_contacts"}}})
		}
		return json.Marshal(proto.TextResult("phone result", false))
	}
	return f.fakeHub.AppCall(ctx, p)
}

type privacyExt struct {
	guestExt
	lark proto.AssistantLark
}

func (e *privacyExt) AgentTools(_ context.Context, assistant bool) ([]proto.Tool, []proto.Tool) {
	agents := []proto.Tool{{Name: "mail_search"}}
	if assistant {
		return agents, []proto.Tool{{Name: "lark_chats"}, {Name: "computer_run"}}
	}
	return agents, nil
}
func (e *privacyExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	if name == "mail_search" {
		e.called = append(e.called, name)
		return proto.TextResult("mail result", false), true
	}
	if !assistant {
		return proto.ToolResult{}, false
	}
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}
func (e *privacyExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	e.called = append(e.called, "assistant.lark")
	return e.lark, nil
}

func privacyService(t *testing.T) (*Service, *fleetDevs, *privacyHub, *privacyExt) {
	t.Helper()
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server", "twin", "other", "work"}
	f.hello.Models.InboxAgentMachine = "twin"
	d := newFleetDevs()
	for _, id := range f.hello.Assistant.Machines {
		d.add(id, id)
	}
	d.machines["work"].trust = "work"
	s := New(Options{Hub: f, Devices: d, Logf: t.Logf})
	e := &privacyExt{}
	s.SetExtensions(e)
	return s, d, f, e
}
func privacyRequest(t *testing.T, s *Service, machine, method string, p any) any {
	t.Helper()
	raw, _ := json.Marshal(p)
	out, handled, err := s.NodeRequest(context.Background(), machine, method, raw)
	if err != nil || !handled {
		t.Fatalf("%s: %v handled=%v", method, err, handled)
	}
	return out
}
func privacyTools(t *testing.T, s *Service, machine, session string, assistant bool) []string {
	t.Helper()
	out := privacyRequest(t, s, machine, "mcp.tools", map[string]any{"session_id": session, "assistant": assistant})
	var names []string
	for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
		names = append(names, tool.Name)
	}
	return names
}
func privacyCall(t *testing.T, s *Service, machine, session, name string, assistant bool) proto.ToolResult {
	t.Helper()
	return privacyRequest(t, s, machine, "mcp.call", map[string]any{"session_id": session, "name": name, "assistant": assistant, "args": map[string]any{}}).(proto.ToolResult)
}

func TestAssistantMachineAuthorization(t *testing.T) {
	s, d, _, ext := privacyService(t)
	ctx := context.Background()
	d.setSessions("server", []proto.Session{
		{SessionID: "main", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "health", Cwd: "/home/u/.persona/health"},
		{SessionID: "pane", Cwd: "/home/u/.persona/assistant", PaneID: "pane-1"},
		{SessionID: "ordinary", Cwd: "/code/example"},
	})
	for _, test := range []struct {
		machine, session string
		allowed          bool
	}{
		{"server", "main", true}, {"server", "health", true}, {"server", "", true},
		{"server", "proc-starting", true}, {"twin", "starting-twin", true},
		{"server", "pane", false}, {"server", "ordinary", false},
		{"other", "", false}, {"other", "main", false}, {"work", "main", false},
	} {
		t.Run(test.machine+"/"+test.session, func(t *testing.T) {
			names := privacyTools(t, s, test.machine, test.session, true)
			if got := slices.Contains(names, "kb_search"); got != test.allowed {
				t.Fatalf("assistant tools=%v: %v", got, names)
			}
			res := privacyCall(t, s, test.machine, test.session, "lark_chats", true)
			if res.IsError == test.allowed {
				t.Fatalf("call=%+v", res)
			}
			raw, _ := json.Marshal(map[string]any{"session_id": test.session})
			for _, method := range []string{"assistant.context", "assistant.model"} {
				out, handled, err := s.NodeAnswer(ctx, test.machine, method, raw)
				if err != nil || !handled {
					t.Fatalf("%s: %v", method, err)
				}
				data, _ := json.Marshal(out)
				if !test.allowed && string(data) != "{}" && string(data) != `{"text":""}` {
					t.Fatalf("%s leaked %s", method, data)
				}
				if test.allowed && method == "assistant.context" && out.(ContextResult).Text == "" {
					t.Fatal("missing assistant context")
				}
			}
		})
	}
	ext.lark = proto.AssistantLark{
		Rules:      []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "confirm"}},
		CLI:        &proto.LarkCLI{Bin: "/opt/lark/bin/lark-cli", Profile: "manager-profile"},
		Prefer:     "cli",
		Gates:      []proto.CommandGate{{Command: "gated", Secret: []string{"GATED_TOKEN"}}},
		MCPServers: []proto.AssistantMCPServer{{ID: "ext", Command: "ext-mcp"}},
	}
	if got, err := s.assistantLark(ctx, "server"); err != nil || !reflect.DeepEqual(got, ext.lark) {
		t.Fatalf("assistant's machine: %+v %v", got, err)
	}
	// Another personal machine: the rules and lark-cli's name for its gate (#5479); never the command gates, the
	// extensions' MCP servers or the manager computer's profile.
	want := proto.AssistantLark{Rules: ext.lark.Rules, CLI: &proto.LarkCLI{Bin: "lark-cli"}}
	if got, err := s.assistantLark(ctx, "other"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("other machine: %+v %v", got, err)
	}
	ext.lark.CLI = &proto.LarkCLI{} // the default name stays the default, not filepath.Base's "."
	if got, _ := s.assistantLark(ctx, "other"); got.CLI == nil || got.CLI.Bin != "" {
		t.Fatalf("other machine, default bin: %+v", got.CLI)
	}
	wantWork := proto.AssistantLark{Rules: ext.lark.Rules, CLI: &proto.LarkCLI{}}
	if got, err := s.assistantLark(ctx, "work"); err != nil || !reflect.DeepEqual(got, wantWork) {
		t.Fatalf("legacy work machine: %+v %v", got, err)
	}
}

// Another manager's assistant tools are for its conversations in its own assistant and health directories on the
// machine (identity.AssistantDirName): a conversation listed in the built-in manager's ~/.persona/assistant, where a
// later message used to move it (#11047), is not its assistant, nor one in a third manager's directory, a pane or an
// ordinary session. The node keeps the conversation in its directory; the check stays as strict as it is.
func TestAnotherManagerAssistantToolsFollowItsDirectory(t *testing.T) {
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server"}
	d := newFleetDevs()
	d.add("server", "server")
	s := New(Options{ID: "m-0a1b2c3d", Hub: f, Devices: d, Logf: t.Logf})
	s.SetExtensions(&privacyExt{})
	d.setSessions("server", []proto.Session{
		{SessionID: "own", Cwd: "/home/u/.persona/assistant-m-0a1b2c3d"},
		{SessionID: "own-health", Cwd: "/home/u/.persona/health-m-0a1b2c3d"},
		{SessionID: "built-in", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "third", Cwd: "/home/u/.persona/assistant-m-99999999"},
		{SessionID: "pane", Cwd: "/home/u/.persona/assistant-m-0a1b2c3d", PaneID: "pane-1"},
		{SessionID: "ordinary", Cwd: "/code/example"},
	})
	for _, test := range []struct {
		session string
		allowed bool
	}{
		{"own", true}, {"own-health", true},
		{"built-in", false}, {"third", false}, {"pane", false}, {"ordinary", false},
	} {
		t.Run(test.session, func(t *testing.T) {
			if got := s.assistantCaller(context.Background(), "server", test.session); got != test.allowed {
				t.Fatalf("assistantCaller=%v, want %v", got, test.allowed)
			}
			names := privacyTools(t, s, "server", test.session, true)
			if got := slices.Contains(names, "kb_search"); got != test.allowed {
				t.Fatalf("assistant tools=%v: %v", got, names)
			}
			if res := privacyCall(t, s, "server", test.session, "lark_chats", true); res.IsError == test.allowed {
				t.Fatalf("call=%+v", res)
			}
		})
	}
}

func TestLegacyWorkMachineHasPersonalToolAccess(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		t.Run("trust="+trust, func(t *testing.T) {
			s, d, f, _ := privacyService(t)
			d.machines["other"].trust = trust
			if trust == "work" {
				// Even if an older hub still advertises work_machines, the manager treats it as personal.
				f.hello.Assistant.WorkMachines = []string{"other"}
			}
			for _, name := range []string{"phone_contacts", "mail_search"} {
				if !slices.Contains(privacyTools(t, s, "other", "ordinary", false), name) {
					t.Fatalf("missing %s", name)
				}
				if res := privacyCall(t, s, "other", "ordinary", name, false); res.IsError {
					t.Fatalf("%s: %+v", name, res)
				}
			}
		})
	}
}

func TestExplicitAssistantStartAuthority(t *testing.T) {
	s, _, _, _ := privacyService(t)
	ctx := context.Background()
	if s.assistantCaller(ctx, "other", "") {
		t.Fatal("unconfigured machine authorized")
	}
	finish := s.beginAssistantStart("other")
	if !s.assistantCaller(ctx, "other", "") {
		t.Fatal("explicit start cannot bootstrap")
	}
	s.originSet(ctx, "other", "started", OriginUser, "", "")
	finish()
	if s.assistantCaller(ctx, "other", "") || !s.assistantCaller(ctx, "other", "started") {
		t.Fatal("start authority not scoped to the recorded session")
	}
	s.origins.m["backfilled"] = &convOrigin{MachineID: "other", By: originByBackfill}
	if s.assistantCaller(ctx, "other", "backfilled") {
		t.Fatal("node-derived backfill grants authority")
	}
}

func TestApprovalInlinePreviewSettings(t *testing.T) {
	service, _, _, ext := privacyService(t)
	ctx := t.Context()
	ext.lark = proto.AssistantLark{CLI: &proto.LarkCLI{Bin: "/opt/lark-cli", Profile: "private"}}
	view := service.view(ctx, false)
	if !view.ApprovalInlinePreview || view.ApprovalInlinePreviewMaxChars != 8000 {
		t.Fatal("unexpected preview defaults")
	}
	put := func(body string, status int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
		request.Header.Set(RoleHeader, "full")
		response := httptest.NewRecorder()
		service.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%d: %s", response.Code, response.Body)
		}
	}
	put(`{"approval_inline_preview_max_chars":199}`, http.StatusBadRequest)
	put(`{"approval_inline_preview_max_chars":8001}`, http.StatusBadRequest)
	put(`{"approval_inline_preview":false,"approval_inline_preview_max_chars":250}`, http.StatusOK)
	for _, machine := range []string{"server", "other"} {
		cfg, err := service.assistantLark(ctx, machine)
		if err != nil || cfg.ApprovalInlinePreview == nil || *cfg.ApprovalInlinePreview || cfg.ApprovalInlinePreviewMaxChars != 250 {
			t.Fatalf("missing preview settings for %s: %v", machine, err)
		}
		if machine == "other" && (cfg.CLI == nil || cfg.CLI.Profile != "" || cfg.CLI.Bin != "lark-cli") {
			t.Fatal("remote profile was not stripped")
		}
	}
	put(`{"approval_inline_preview_max_chars":0}`, http.StatusOK)
	if updated := service.view(ctx, false); updated.ApprovalInlinePreview || updated.ApprovalInlinePreviewMaxChars != 8000 ||
		!reflect.DeepEqual(view.ApprovalMirrorTools, updated.ApprovalMirrorTools) || !reflect.DeepEqual(view.OwnerApprovalPhrases, updated.OwnerApprovalPhrases) {
		t.Fatal("reset affected other approval settings")
	}
}

func TestAssistantSettingsAcceptLegacyWorkMachine(t *testing.T) {
	s, _, f, _ := privacyService(t)
	f.sessions["work"] = nil
	f.hello.Assistant.WorkMachines = []string{"work"}
	r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"machine_id":"work"}`))
	r.Header.Set(RoleHeader, "full")
	r.Header.Set("Accept-Language", "en")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant for legacy work machine: %d %s", w.Code, w.Body)
	}
	if got := s.effective(context.Background(), Settings{MachineID: "work"}).MachineID; got != "work" {
		t.Fatalf("persisted placement: %s, want work", got)
	}
}

// A leader conversation keeps the assistant's tools wherever it runs: a project manager starts in its project folder
// (or the home directory), not the assistant directory. An ordinary session in the same folder stays refused.
func TestLeaderConversationUsesAssistantToolsOutsideTheAssistantDir(t *testing.T) {
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server"}
	d := newFleetDevs()
	d.add("server", "server")
	s := New(Options{ID: "m-0a1b2c3d", Hub: f, Devices: d, Logf: t.Logf})
	s.SetExtensions(&privacyExt{})
	ctx := context.Background()
	d.setSessions("server", []proto.Session{
		{SessionID: "lead-session", Cwd: "/home/u"},
		{SessionID: "ordinary", Cwd: "/home/u"},
	})
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Leaders = "server", []string{"lead-direction"} })
	s.directions.mu.Lock()
	s.directionsLocked(ctx)
	s.directions.m["lead-direction"] = &direction{MachineID: "server", SessionID: "lead-session", By: directionByUser}
	s.directions.mu.Unlock()
	if !s.assistantCaller(ctx, "server", "lead-session") {
		t.Fatal("a leader's conversation outside the assistant dir was refused the assistant's tools")
	}
	if s.assistantCaller(ctx, "server", "ordinary") {
		t.Fatal("an ordinary session in the same folder was given the assistant's tools")
	}
	if s.assistantCaller(ctx, "elsewhere", "lead-session") {
		t.Fatal("the leader's session id on another computer was authorized")
	}
}

// The node says a leader conversation outside the assistant dir is the assistant's (its start record, not its cwd):
// the hub lists it the assistant's tools, the ones it needs for the cards routed to it among them. An ordinary session
// in the same folder whose server claims the same is listed an agent's tools only.
func TestLeaderConversationListsAssistantToolsOutsideTheAssistantDir(t *testing.T) {
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server"}
	d := newFleetDevs()
	d.add("server", "server")
	s := New(Options{ID: "m-0a1b2c3d", Hub: f, Devices: d, Logf: t.Logf})
	s.SetExtensions(&privacyExt{})
	ctx := context.Background()
	d.setSessions("server", []proto.Session{
		{SessionID: "agy-lead", Cwd: "/home/u"},
		{SessionID: "agy-plain", Cwd: "/home/u"},
	})
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Leaders = "server", []string{"lead-direction"} })
	s.directions.mu.Lock()
	s.directionsLocked(ctx)
	s.directions.m["lead-direction"] = &direction{MachineID: "server", SessionID: "agy-lead", By: directionByUser}
	s.directions.mu.Unlock()
	assistantOnly := []string{"interaction_answer", "agent_read", "todo_list"}
	tools := s.sessionMCPTools(ctx, "server", "agy-lead", true, false)
	for _, name := range assistantOnly {
		if !toolListed(tools, name) {
			t.Errorf("leader conversation outside the assistant dir: %s not listed", name)
		}
	}
	tools = s.sessionMCPTools(ctx, "server", "agy-plain", true, false)
	for _, name := range assistantOnly {
		if toolListed(tools, name) {
			t.Errorf("ordinary session in the leader's folder: %s listed", name)
		}
	}
}

func TestIsAssistantSessionExcludesSubagentsAndUnownedAgentIntroduced(t *testing.T) {
	dir := "/home/me/.persona/assistant"
	meetingDir := "/home/me/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000"

	// New companion built-in subagent in assistant dir.
	newSub := proto.Session{SessionID: "agy2-img-1", Cwd: dir, IsSubagent: true, ParentSessionID: "agy2-parent"}
	newSub.SetAgentIntroduced(true)
	if isAssistantSession(&newSub, dir, "") {
		t.Error("new-companion subagent in assistant dir must not be classified as assistant")
	}

	// Old companion built-in subagent in assistant dir (agent_introduced=true, started_by_persona=false, no is_subagent).
	oldSub := proto.Session{SessionID: "agy2-img-old", Cwd: dir}
	oldSub.SetAgentIntroduced(true)
	if isAssistantSession(&oldSub, dir, "") {
		t.Error("old-companion unowned agent_introduced session in assistant dir must not be classified as assistant")
	}

	// Blocked subagent whose parent moved into asking_parent_session_id (#4494).
	blockedSub := proto.Session{SessionID: "agy2-img-blocked", Cwd: dir}
	blockedSub.SetAskingParentSessionID("agy2-parent")
	if isAssistantSession(&blockedSub, dir, "") {
		t.Error("blocked subagent with asking_parent_session_id must not be classified as assistant")
	}

	// Subagent spawned inside a meeting room dir must also be rejected.
	meetingSub := proto.Session{SessionID: "agy2-meet-sub", Cwd: meetingDir, IsSubagent: true, ParentSessionID: "agy2-meet"}
	if isAssistantSession(&meetingSub, dir, "") {
		t.Error("subagent inside meeting room dir must not be classified as assistant")
	}

	// Legitimate assistant sessions: main/normal, meeting room, /aside (ParentAgentID), forked/started.
	aside := proto.Session{SessionID: "aside-1", Cwd: dir, StartedByPersona: true, Origin: "aside"}
	aside.SetParentAgentID("agy2-parent")
	forked := proto.Session{SessionID: "agy2-fork", Cwd: dir, StartedByPersona: true}
	meeting := proto.Session{SessionID: "agy2-meet", Cwd: meetingDir, Origin: OriginMeeting}
	for _, tc := range []struct {
		name string
		sess proto.Session
	}{
		{"normal", proto.Session{SessionID: "agy2-parent", Cwd: dir, StartedByPersona: true}},
		{"legacy_unowned", proto.Session{SessionID: "agy2-legacy", Cwd: dir}},
		{"aside", aside},
		{"forked", forked},
		{"meeting", meeting},
	} {
		if !isAssistantSession(&tc.sess, dir, "") {
			t.Errorf("%s: expected IsAssistantSession = true", tc.name)
		}
	}
}
