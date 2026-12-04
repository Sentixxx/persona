package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCommandGatePolicyWireOmitZero(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero AssistantLark marshaled as %s, want {}", raw)
	}

	withPolicy := proto.AssistantLark{
		Policy: proto.CommandGatePolicy{AllowLocalDownloadPaths: true},
	}
	raw, err = json.Marshal(withPolicy)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"policy":{"allow_local_download_paths":true}}`
	if string(raw) != want {
		t.Fatalf("AssistantLark with policy marshaled as %s, want %s", raw, want)
	}

	var decoded proto.AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, withPolicy) {
		t.Fatalf("round-trip = %+v, want %+v", decoded, withPolicy)
	}

	// Older manager payload without "policy" decodes to zero (strict defaults).
	var legacy proto.AssistantLark
	if err := json.Unmarshal([]byte(`{"prefer":"cli"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Policy != (proto.CommandGatePolicy{}) {
		t.Fatalf("legacy decode policy = %+v, want zero", legacy.Policy)
	}
}

func TestReadCommandGatePolicyAndStatCache(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")

	// Missing file -> zero policy, no error.
	got, err := readCommandGatePolicy(cfgFile)
	if err != nil || got != (proto.CommandGatePolicy{}) {
		t.Fatalf("missing file: policy=%+v err=%v", got, err)
	}

	// Malformed JSON on initial read -> fails closed to zero policy.
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":`), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache commandGatePolicyCache
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }
	if p, dirty := cache.read(cfgFile, false, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("initial invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("initial invalid json log count = %d, want 1", len(logs))
	}
	// Unchanged broken file does not re-log.
	if p, dirty := cache.read(cfgFile, false, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("repeated invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("unchanged invalid json should not spam logs: count = %d", len(logs))
	}

	// Valid policy -> loads true, establishes baseline on first valid read.
	t1 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	if p, dirty := cache.read(cfgFile, false, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("first valid read: policy=%+v dirty=%v", p, dirty)
	}

	// Subsequent invalid JSON -> preserves last valid policy (true) without triggering invalidation.
	t2 := t1.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	if p, dirty := cache.read(cfgFile, false, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("parse failure should preserve last valid policy: policy=%+v dirty=%v", p, dirty)
	}

	// Fixed back to false -> marks dirty and transitions cleanly.
	t3 := t2.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t3, t3)
	if p, dirty := cache.read(cfgFile, false, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch back to false: policy=%+v dirty=%v", p, dirty)
	}
	if !cache.takePendingBroadcast() {
		t.Fatal("expected pending broadcast after policy transition")
	}
	if cache.takePendingBroadcast() {
		t.Fatal("pending broadcast should be cleared after take")
	}

	// Switching to true then deleting the file resets to zero policy and marks dirty.
	t4 := t3.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t4, t4)
	if p, dirty := cache.read(cfgFile, false, logf); !p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch to true: policy=%+v dirty=%v", p, dirty)
	}
	cache.takePendingBroadcast()

	if err := os.Remove(cfgFile); err != nil {
		t.Fatal(err)
	}
	if p, dirty := cache.read(cfgFile, false, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("deleted file should reset to zero and mark dirty: policy=%+v dirty=%v", p, dirty)
	}
}

func TestAssistantLarkInjectsPolicyAndForwardsToOtherMachine(t *testing.T) {
	ctx := context.Background()
	cfgFile := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// s.ext == nil still returns Policy.
	sNoExt := newTestService(t, &fakeHub{})
	sNoExt.repositoryConfig = cfgFile
	gotNoExt, err := sNoExt.assistantLark(ctx, "server")
	if err != nil {
		t.Fatal(err)
	}
	wantPolicy := proto.CommandGatePolicy{AllowLocalDownloadPaths: true}
	if gotNoExt.Policy != wantPolicy {
		t.Fatalf("s.ext == nil policy = %+v, want %+v", gotNoExt.Policy, wantPolicy)
	}

	// s.ext != nil injects Policy for both primary and other machines while stripping credentials on other machines.
	s, _, _, ext := privacyService(t)
	s.repositoryConfig = cfgFile
	ext.lark = proto.AssistantLark{
		Rules:      []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "confirm"}},
		CLI:        &proto.LarkCLI{Bin: "/opt/lark/bin/lark-cli", Profile: "secret-profile"},
		Gates:      []proto.CommandGate{{Command: "direct", Env: map[string]string{"TOKEN": "secret-val"}}},
		MCPServers: []proto.AssistantMCPServer{{ID: "ext", Command: "ext-mcp"}},
	}

	primary, err := s.assistantLark(ctx, "server")
	if err != nil {
		t.Fatal(err)
	}
	if primary.Policy != wantPolicy {
		t.Fatalf("primary policy = %+v, want %+v", primary.Policy, wantPolicy)
	}

	other, err := s.assistantLark(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	wantOther := proto.AssistantLark{
		Rules:  ext.lark.Rules,
		CLI:    &proto.LarkCLI{Bin: "lark-cli"},
		Policy: wantPolicy,
	}
	if !reflect.DeepEqual(other, wantOther) {
		t.Fatalf("other machine:\n got: %+v\nwant: %+v", other, wantOther)
	}
	wire, _ := json.Marshal(other)
	for _, secret := range []string{"secret-profile", "secret-val", "ext-mcp"} {
		if strings.Contains(string(wire), secret) {
			t.Fatalf("other machine leaked %q: %s", secret, wire)
		}
	}
}

type notifyingGateDevices struct {
	Devices
	mu    sync.Mutex
	ids   []string
	calls []string
	hit   chan string
}

func (d *notifyingGateDevices) ConnectedNodeIDs() []string { return append([]string(nil), d.ids...) }

func (d *notifyingGateDevices) CallNode(_ context.Context, id, method string, _ json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	d.calls = append(d.calls, id+" "+method)
	d.mu.Unlock()
	if d.hit != nil {
		select {
		case d.hit <- id + " " + method:
		default:
		}
	}
	return json.RawMessage(`{}`), nil
}

func TestCommandGateReloadTriggersInvalidateAssistantLark(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")
	t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t0, t0)

	dev := &notifyingGateDevices{
		Devices: &fakeDevices{},
		ids:     []string{"node-a"},
		hit:     make(chan string, 8),
	}
	s := New(Options{Hub: &fakeHub{}, Devices: dev, RepositoryConfig: cfgFile})
	s.commandGateInterval = 15 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.commandGateReloadLoop(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitInvalidate := func(label string) {
		t.Helper()
		select {
		case call := <-dev.hit:
			want := "node-a " + assistantwire.MethodAssistantLarkInvalidate
			if call != want {
				t.Fatalf("%s: call = %q, want %q", label, call, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: timed out waiting for %s", label, assistantwire.MethodAssistantLarkInvalidate)
		}
	}

	// Flip to true -> reload loop detects change and broadcasts invalidation.
	t1 := t0.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	waitInvalidate("enable allow_local_download_paths")

	got, err := s.assistantLark(ctx, "node-a")
	if err != nil || !got.Policy.AllowLocalDownloadPaths {
		t.Fatalf("after enable: got=%+v err=%v", got, err)
	}

	// Flip back to false -> reload loop broadcasts invalidation again.
	t2 := t1.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	waitInvalidate("disable allow_local_download_paths")

	got, err = s.assistantLark(ctx, "node-a")
	if err != nil || got.Policy.AllowLocalDownloadPaths {
		t.Fatalf("after disable: got=%+v err=%v", got, err)
	}

	// Force reload (as on SIGHUP) picks up a change even when mtime and size are held identical.
	const sameLenTrue = `{"assistant":{"command_gate":{"allow_local_download_paths":true }}}`
	if len(sameLenTrue) != len(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`) {
		t.Fatalf("test fixture length mismatch")
	}
	if err := os.WriteFile(cfgFile, []byte(sameLenTrue), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	if !s.syncCommandGatePolicy(ctx, true) {
		t.Fatal("force reload should detect same-mtime same-size change")
	}
	waitInvalidate("force reload SIGHUP")
}
