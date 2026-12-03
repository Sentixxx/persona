package node

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionTreeWriterRejectsUnboundedLaunchers(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the tree writer policy uses a native Unix Codex launcher")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tests := [][]string{
		{"claude", "--dangerously-skip-permissions"},
		{"personad", "launch", "managed-codex"},
		{"/another/bin/codex"},
		{"CODEX_HOME=elsewhere", "codex"},
		{"codex", "--yolo"}, {"codex", "--dangerously-bypass-approvals-and-sandbox"},
		{"codex", "--sandbox=danger-full-access"}, {"codex", "--add-dir", "/repo"},
		{"codex", "-c", "sandbox_workspace_write.writable_roots=['/repo']"},
		{"codex", "--profile", "other"}, {"codex", "--remote=server"},
		{"codex", "--cd", "/repo"}, {"codex", "--model", "--yolo"}, {"codex", "--", "--yolo"},
	}
	for _, argv := range tests {
		got, err := treeWriterCodexArgs(t.Context(), argv)
		if rpcCode(err) != "tree_writer_unsupported" || got != nil {
			t.Errorf("%v produced %v, %v", argv, got, err)
		}
	}
	got, err := treeWriterCodexArgs(t.Context(), []string{"codex", "--model", "example"})
	if err != nil || !slices.Contains(got, "workspace-write") || !slices.Contains(got, "never") ||
		!slices.Contains(got, "sandbox_workspace_write.writable_roots=[]") ||
		!slices.Contains(got, "sandbox_workspace_write.exclude_slash_tmp=true") ||
		!slices.Contains(got, "sandbox_workspace_write.exclude_tmpdir_env_var=true") {
		t.Fatalf("worktree sandbox arguments = %q, %v", got, err)
	}
}

func TestSessionTreeWriterRejectsExternalTools(t *testing.T) {
	home := t.TempDir()
	cwd := mkdir(t, filepath.Join(home, "worktree"))
	config := mkdir(t, filepath.Join(cwd, ".codex"))
	writeFile(t, filepath.Join(config, "config.toml"), "[mcp_servers.external]\ncommand = 'example'\n")
	if err := verifyTreeCodexConfig(t.Context(), nil, cwd, home); rpcCode(err) != "tree_writer_unsupported" {
		t.Fatalf("external tool configuration returned %v", err)
	}
}

func TestSessionTreeStopRejectsTerminalDraftAndDialogs(t *testing.T) {
	for name, want := range map[string]bool{
		"codex-0.153.4-draft-120": false, "codex-0.153.4-exec-approval-120": false,
	} {
		text, err := os.ReadFile(filepath.Join("..", "screen", "testdata", name+".ansi"))
		if err != nil {
			t.Fatal(err)
		}
		if got := treeStopScreenIdle("codex", string(text)); got != want {
			t.Errorf("terminal %s: idle = %v, want %v", name, got, want)
		}
	}
	if !treeStopScreenIdle("codex", "• Done.\n\n›\n") {
		t.Fatal("an empty Codex composer was refused")
	}
}

func TestSessionTreeTerminalInputJoinsStopGuard(t *testing.T) {
	n := &Node{terms: map[string]*termStream{
		sidA: {ctl: &fakeTermControl{}, lease: time.Now(), leaseFor: time.Minute},
	}}
	unlock := n.typing.lock(sidA)
	done := make(chan struct{})
	go func() {
		defer close(done)
		data, _ := json.Marshal(map[string]string{"session_id": sidA, "text": "new input"})
		n.onTerminalEvent("terminal.input", data)
	}()
	waitFor(t, "terminal input waiting for the typing lock", func() bool {
		n.typing.mu.Lock()
		defer n.typing.mu.Unlock()
		return n.typing.inputs[sidA].pending > 0
	})
	if got := rpcCode(n.checkAutomaticStop(t.Context(), sidA)); got != notRetirable {
		t.Errorf("stop did not see pending raw terminal input: %s", got)
	}
	unlock()
	<-done
	if got := rpcCode(n.checkAutomaticStop(t.Context(), sidA)); got != notRetirable {
		t.Errorf("stop did not see recent raw terminal input: %s", got)
	}
}

func TestSessionTreeStartReceiptSurvivesReconnect(t *testing.T) {
	const op = "tree-start"
	shared := &switchShare{}
	n1, n2 := &Node{state: newState()}, &Node{state: newState()}
	n1.share.Store(shared)
	n2.share.Store(shared)
	_, finish, err := n1.beginStartOp(t.Context(), op, true, false)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"op_id":"tree-start","tree_target":"worker"}`)
	first, err := n2.startStatus(t.Context(), raw)
	if err != nil || first.(proto.StartStatus).State != proto.StartStatusPending {
		t.Fatalf("reconnected node returned %v, %v for a pending start", first, err)
	}
	finish(&proto.Session{SessionID: "worker"}, nil)
	second, err := n2.startStatus(t.Context(), raw)
	if err != nil || second.(proto.StartStatus).SessionID != "worker" {
		t.Fatalf("reconnected node returned %v, %v after startup", second, err)
	}
	already, _, err := n2.beginStartOp(t.Context(), op, true, false)
	if err != nil || already == nil || already.SessionID != "worker" {
		t.Fatalf("repeat start tried to run again: %+v, %v", already, err)
	}
}

type sessionTreeTestHost struct {
	host.Host
	layout  host.Layout
	keys    int
	screen  string
	prompts []string
}

func (h *sessionTreeTestHost) Kind() string { return host.Tern }
func (h *sessionTreeTestHost) Snapshot(context.Context) (*host.Layout, error) {
	return &h.layout, nil
}
func (h *sessionTreeTestHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return nil, nil
}
func (h *sessionTreeTestHost) SendKeys(context.Context, host.PaneRef, ...string) error {
	h.keys++
	return nil
}
func (h *sessionTreeTestHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return h.screen, nil
}
func (h *sessionTreeTestHost) Prompt(_ context.Context, _ host.PaneRef, text string) error {
	h.prompts = append(h.prompts, text)
	return nil
}

func TestSessionTreeStopSkipsLiveNativeTerminal(t *testing.T) {
	h := &sessionTreeTestHost{layout: host.Layout{
		Agents: []host.Agent{{AgentSession: &host.AgentSession{Kind: "id", Value: sidA}, Agent: "claude", AgentStatus: proto.StatusIdle, PaneID: "tern:pane"}},
	}}
	n := &Node{home: t.TempDir(), state: newState(), hosts: host.NewRegistry(h), runtimes: newRuntimeRegistry(), codices: newCodexRegistry()}
	params, _ := json.Marshal(map[string]string{"session_id": sidA, "tree_handover_fence": "pending-handover"})
	if _, err := n.treeStop(t.Context(), params); rpcCode(err) != notRetirable {
		t.Fatalf("automatic stop of live native terminal returned %v", err)
	}
	if h.keys != 0 {
		t.Fatal("automatic stop interrupted a live native terminal")
	}
}

type orderedTreeInputControl struct {
	fakeTermControl
	input chan string
}

func (c *orderedTreeInputControl) Input(text string) error {
	c.input <- text
	return nil
}

func TestSessionTreeTerminalReaderDoesNotWaitForTypingLock(t *testing.T) {
	ctl := &orderedTreeInputControl{input: make(chan string, 2)}
	n := &Node{terms: map[string]*termStream{
		sidA: {ctl: ctl, lease: time.Now(), leaseFor: time.Minute},
	}}
	unlock := n.typing.lock(sidA)
	reader := make(chan struct{})
	go func() {
		for _, text := range []string{"first", "second"} {
			data, _ := json.Marshal(map[string]string{"session_id": sidA, "text": text})
			n.onTerminalEvent("terminal.input", data)
		}
		close(reader)
	}()
	select {
	case <-reader:
		unlock()
	case <-time.After(time.Second):
		unlock()
		t.Fatal("terminal input blocked the RPC reader before it could receive a reply")
	}
	for _, want := range []string{"first", "second"} {
		select {
		case got := <-ctl.input:
			if got != want {
				t.Fatalf("terminal input = %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("terminal write %q never reached the host", want)
		}
	}
}

func TestSessionTreeCodexAppRefusesIdleOnlyPromptWhileBusy(t *testing.T) {
	src := codexSource{home: t.TempDir(), thread: "tree-thread"}
	thread := codexDesktopQueue.thread(src)
	thread.held = []codexDesktopMessage{{text: "owner message"}}
	n := &Node{}
	ctx := context.WithValue(t.Context(), treeIdleSendKey{}, true)
	if err := n.sendOrHoldCodexDesktop(ctx, src, codexDesktopMessage{text: "automatic handover"}); rpcCode(err) != "agent_busy" {
		t.Fatalf("idle-only send returned %v", err)
	}
	if len(thread.held) != 1 || thread.held[0].text != "owner message" || thread.waiting {
		t.Fatalf("automatic prompt entered the queue: %+v", thread)
	}
}

func TestSessionTreeWriterOnClaudeUsesAdvisoryBoundaryAndChildEnv(t *testing.T) {
	var logged bytes.Buffer
	n := &Node{dir: t.TempDir(), logger: log.New(&logged, "", 0)}
	argv := []string{"claude"}
	if got := n.treeWriterArgs(t.Context(), n.dir, "claude", argv); !slices.Equal(got, argv) || !strings.Contains(logged.String(), "advisory") {
		t.Fatalf("default Claude writer: argv=%v log=%q", got, logged.String())
	}
	ctx := context.WithValue(t.Context(), treeSessionKey{}, sidA)
	line := n.treeAgentStartCommand(ctx, "claude", "", shellQuote, "bash")
	if !strings.Contains(line, nodeclient.TreeSessionEnv+"="+shellQuote(sidA)+" claude") {
		t.Fatalf("child environment not injected: %s", line)
	}
}

func TestSessionTreeHandoverFenceSurvivesReconnect(t *testing.T) {
	state := newState()
	n := &Node{state: state}
	if err := n.saveTreeHandoverFence(t.Context(), sidA, "generation-a"); err != nil {
		t.Fatal(err)
	}
	reconnected := &Node{state: state}
	if err := reconnected.checkTreeResumeFence(t.Context(), sidA, "generation-b"); rpcCode(err) != notRetirable {
		t.Fatalf("a stale release authorized Resume: %v", err)
	}
	if err := reconnected.checkTreeResumeFence(t.Context(), sidA, "generation-a"); err != nil {
		t.Fatalf("settled handover could not release the fence: %v", err)
	}
	if err := reconnected.checkTreeResumeFence(t.Context(), sidA, ""); err != nil {
		t.Fatalf("released fence still prevents Resume: %v", err)
	}
}

func TestSessionTreeIdleSendDeliversToIdleTerminalAndRefusesTyping(t *testing.T) {
	dir := t.TempDir()
	h := &sessionTreeTestHost{
		layout: host.Layout{
			Agents: []host.Agent{{
				AgentSession: &host.AgentSession{Kind: "id", Value: sidA},
				Agent:        "claude",
				AgentStatus:  proto.StatusIdle,
				PaneID:       "tern:pane",
				Cwd:          dir,
			}},
		},
		screen: "────────────────────\n❯ \n────────────────────\n",
	}
	n := &Node{
		home:     dir,
		state:    newState(),
		hosts:    host.NewRegistry(h),
		runtimes: newRuntimeRegistry(),
		codices:  newCodexRegistry(),
		agents:   map[string]host.Agent{sidA: h.layout.Agents[0]},
	}
	raw, _ := json.Marshal(map[string]any{
		"session_id": sidA,
		"text":       "Start working on the brief",
	})
	if _, err := n.handleMethod(t.Context(), assistantwire.DeviceSessionTreeIdleSend, raw); err != nil {
		t.Fatalf("idle terminal refused automatic brief: %v", err)
	}
	if len(h.prompts) != 1 || !strings.Contains(h.prompts[0], "Start working on the brief") {
		t.Fatalf("prompts delivered = %v, want startup brief", h.prompts)
	}
	// An automatic send must still count against automatic stop grace, while competing user input blocks idle send.
	doneTyping := n.typing.input(sidA)
	_, err := n.handleMethod(t.Context(), assistantwire.DeviceSessionTreeIdleSend, raw)
	doneTyping()
	if rpcCode(err) != "agent_busy" {
		t.Fatalf("automatic send during user typing returned %v, want agent_busy", err)
	}
	if len(h.prompts) != 1 {
		t.Fatalf("automatic send typed into terminal while user was typing: %v", h.prompts)
	}
	// Recent user input within the grace window must also refuse automatic sends.
	if _, err := n.handleMethod(t.Context(), assistantwire.DeviceSessionTreeIdleSend, raw); rpcCode(err) != "agent_busy" {
		t.Fatalf("automatic send right after user typing returned %v, want agent_busy", err)
	}
	if len(h.prompts) != 1 {
		t.Fatalf("automatic send typed during user grace window: %v", h.prompts)
	}
}
