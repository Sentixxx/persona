package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestAgyInboxWorkerHelper stays alive as a genuine child process of the test runner until stdin closes,
// allowing strictDescendant(worker_pid, h.pid, parentPID) to pass without spawning external sleep binaries.
func TestAgyInboxWorkerHelper(t *testing.T) {
	if os.Getenv("PERSONA_TEST_INBOX_WORKER_HELPER") != "1" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func spawnTestWorkerChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func builtinAgyInboxHello(instance string, capOverrides map[string]any) map[string]any {
	caps := map[string]any{
		"start":                 true,
		"send":                  true,
		"interrupt":             true,
		"close":                 true,
		"modes":                 true,
		"model":                 true,
		"assistant":             true,
		"assistant_environment": true,
		"inbox_policy":          true,
	}
	for k, v := range capOverrides {
		caps[k] = v
	}
	return map[string]any{
		"runtime":  agyRuntimeID,
		"name":     "Antigravity",
		"agent":    agyAgent,
		"launcher": agyAgent,
		"instance": instance,
		"caps":     caps,
	}
}

func dialBuiltinAgyForInbox(t *testing.T, n *Node, instance string, capOverrides map[string]any) (*fakeRuntime, *runtimeConn) {
	t.Helper()
	n.runtimeHost.agy.mu.Lock()
	n.runtimeHost.agy.instance = instance
	n.runtimeHost.agy.mu.Unlock()
	fr := dialRuntime(t, n, builtinAgyInboxHello(instance, capOverrides))
	var conn *runtimeConn
	waitFor(t, "built-in agy registered", func() bool {
		conn = n.runtimeOf(agyAgent)
		return conn != nil && conn.ready
	})
	// dialRuntime dials from the test process itself, so serveConn zeros h.pid as a same-process relay; assign the
	// test runner's PID as the companion PID so spawnTestWorkerChild(t) is verified as a real strict descendant.
	conn.mu.Lock()
	conn.pid = os.Getpid()
	conn.mu.Unlock()
	return fr, conn
}

func TestAgyInboxOriginAttestationStartAndSend(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-start", nil)
	if !n.runtimeSupportsInbox(conn) {
		t.Fatal("verified built-in agy with inbox_policy should satisfy runtimeSupportsInbox")
	}
	workerPID := spawnTestWorkerChild(t)
	const sessionID = "agy-inbox-1111"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var startParams map[string]any
	var sendParams map[string]any
	var stateBeforeSend sessionState
	var stateKnownBeforeSend bool
	var workersBeforeSend []runtimeAssistantWorker

	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			startParams = p
			mu.Unlock()
			token, _ := p["origin_token"].(string)
			var attRes map[string]any
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id":   sessionID,
				"origin":       originInbox,
				"origin_token": token,
				"worker_pid":   workerPID,
			}, &attRes); err != nil {
				return nil, err
			}
			return map[string]any{
				"session": proto.Session{
					SessionID: sessionID,
					Agent:     agyAgent,
					Cwd:       cwd,
					Status:    proto.StatusIdle,
				},
			}, nil
		case "session.send":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			st, ok := n.state.get(sessionID)
			workers := n.runtimes.assistantWorkers()
			mu.Lock()
			sendParams = p
			stateBeforeSend, stateKnownBeforeSend = st, ok
			workersBeforeSend = workers
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	gotID, err := n.assistantSend(context.Background(), "", cwd, agyAgent, "Investigate inbox message", nil, proto.ModeDefault, "", modelExecution{
		Origin:              originInbox,
		OriginKnown:         true,
		InboxPermissionMode: proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("assistantSend inbox agy failed: %v", err)
	}
	if gotID != sessionID {
		t.Fatalf("session id = %q, want %q", gotID, sessionID)
	}

	mu.Lock()
	defer mu.Unlock()
	if startParams["origin"] != originInbox {
		t.Fatalf("session.start origin = %#v, want %q", startParams["origin"], originInbox)
	}
	if tok, _ := startParams["origin_token"].(string); len(tok) < 16 {
		t.Fatalf("session.start missing origin_token: %#v", startParams["origin_token"])
	}
	policyMap, _ := startParams["inbox_policy"].(map[string]any)
	if policyMap == nil || policyMap["forbid_elicitation"] != true || policyMap["force_command_ask"] != true {
		t.Fatalf("session.start inbox_policy = %#v", startParams["inbox_policy"])
	}
	rawDeny, _ := policyMap["deny_read_paths"].([]any)
	var denyPaths []string
	for _, entry := range rawDeny {
		if s, ok := entry.(string); ok {
			denyPaths = append(denyPaths, s)
		}
	}
	for _, suffix := range []string{"secret.key", "hub.json", "antigravity-oauth-token", "settings.json"} {
		if !slices.ContainsFunc(denyPaths, func(p string) bool { return strings.HasSuffix(p, suffix) }) {
			t.Errorf("inbox_policy.deny_read_paths missing %s: %v", suffix, denyPaths)
		}
	}

	if !stateKnownBeforeSend || stateBeforeSend.Origin != originInbox || !stateBeforeSend.OriginKnown || !stateBeforeSend.RuntimeAssistant {
		t.Fatalf("state before session.send = %+v (known=%v), want persisted attested inbox state", stateBeforeSend, stateKnownBeforeSend)
	}
	if !slices.ContainsFunc(workersBeforeSend, func(w runtimeAssistantWorker) bool { return w.session == sessionID && w.pid == workerPID }) {
		t.Fatalf("assistantWorkers before session.send = %+v, want session %q pid %d", workersBeforeSend, sessionID, workerPID)
	}
	if sendParams["origin"] != originInbox {
		t.Fatalf("session.send origin = %#v, want %q", sendParams["origin"], originInbox)
	}
}

func TestAgyInboxAttestationRejectionsAndFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	t.Run("missing attestation closes session without send", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-no-attest", nil)
		const sid = "agy-unattested-1"
		var closed []string
		var sent bool
		var mu sync.Mutex
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": proto.Session{SessionID: sid, Agent: agyAgent, Status: proto.StatusIdle}}, nil
			case "session.close":
				var p struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				closed = append(closed, p.SessionID)
				mu.Unlock()
				return map[string]any{"ok": true}, nil
			case "session.send":
				mu.Lock()
				sent = true
				mu.Unlock()
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		_, err := n.assistantSend(context.Background(), "", filepath.Join(n.home, ".persona", "assistant"), agyAgent, "hello", nil, proto.ModeDefault, "", modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		})
		if err == nil {
			t.Fatal("unattested inbox start unexpectedly succeeded")
		}
		mu.Lock()
		defer mu.Unlock()
		if sent {
			t.Fatal("session.send was called despite missing origin attestation")
		}
		if !slices.Contains(closed, sid) {
			t.Fatalf("unattested session %q was not immediately closed; closed=%v", sid, closed)
		}
	})

	t.Run("mismatched session id and self-escalation close immediately without send", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			attestedID  string
			returnedID  string
			returnedMod string
		}{
			{"mismatched session_id", "agy-attested-a", "agy-different-b", proto.ModeDefault},
			{"self-escalated bypassPermissions", "agy-escalated-1", "agy-escalated-1", proto.ModeBypass},
			{"self-escalated auto", "agy-escalated-2", "agy-escalated-2", "auto"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				n, hub := runtimeNode(t)
				assistantHub(hub)
				fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-bad-"+tc.attestedID, nil)
				workerPID := spawnTestWorkerChild(t)
				var closed []string
				var sent bool
				var mu sync.Mutex
				fr.answer = func(method string, raw json.RawMessage) (any, error) {
					switch method {
					case "session.start":
						var p map[string]any
						_ = json.Unmarshal(raw, &p)
						token, _ := p["origin_token"].(string)
						if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
							"session_id": tc.attestedID, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
						}, nil); err != nil {
							return nil, err
						}
						return map[string]any{"session": proto.Session{SessionID: tc.returnedID, Agent: agyAgent, PermissionMode: tc.returnedMod, Status: proto.StatusIdle}}, nil
					case "session.close":
						var p struct {
							SessionID string `json:"session_id"`
						}
						_ = json.Unmarshal(raw, &p)
						mu.Lock()
						closed = append(closed, p.SessionID)
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					case "session.send":
						mu.Lock()
						sent = true
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					}
					return map[string]any{"ok": true}, nil
				}
				_, err := n.assistantSend(context.Background(), "", filepath.Join(n.home, ".persona", "assistant"), agyAgent, "hello", nil, proto.ModeDefault, "", modelExecution{
					Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
				})
				if err == nil {
					t.Fatalf("%s unexpectedly succeeded", tc.name)
				}
				mu.Lock()
				defer mu.Unlock()
				if sent {
					t.Fatalf("%s invoked session.send after violation", tc.name)
				}
				if !slices.Contains(closed, tc.returnedID) {
					t.Fatalf("%s did not close returned session %q: closed=%v", tc.name, tc.returnedID, closed)
				}
			})
		}
	})

	t.Run("attest_origin rejects replay, wrong origin, non-descendant pid, hijacked session, and non-builtin runtime", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-attest-checks", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")

		// Pre-existing non-inbox session cannot be hijacked on a fresh start token.
		n.state.put("agy-existing-user", sessionState{Launcher: agyAgent, Cwd: cwd, Origin: "user", OriginKnown: true})
		tokHijack := randHex(16)
		n.runtimes.beginOriginStart(conn, tokHijack, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokHijack)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-existing-user", "origin": originInbox, "origin_token": tokHijack, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("fresh start token allowed hijacking an existing ordinary session")
		}

		// Non-descendant PID (os.Getpid() is equal to h.pid, not a strict descendant) must fail.
		tokBadPid := randHex(16)
		n.runtimes.beginOriginStart(conn, tokBadPid, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokBadPid)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-bad-pid", "origin": originInbox, "origin_token": tokBadPid, "worker_pid": os.Getpid(),
		}, nil); err == nil {
			t.Fatal("attest_origin accepted non-descendant worker_pid == h.pid")
		}

		// Wrong origin must fail.
		tokWrongOrigin := randHex(16)
		n.runtimes.beginOriginStart(conn, tokWrongOrigin, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokWrongOrigin)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-wrong-origin", "origin": "user", "origin_token": tokWrongOrigin, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("attest_origin accepted non-inbox origin")
		}

		// Valid single-use token succeeds once and rejects replay.
		tokOnce := randHex(16)
		n.runtimes.beginOriginStart(conn, tokOnce, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokOnce)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-once-ok", "origin": originInbox, "origin_token": tokOnce, "worker_pid": workerPID,
		}, nil); err != nil {
			t.Fatalf("valid attest_origin failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-once-replay", "origin": originInbox, "origin_token": tokOnce, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("replayed origin_token unexpectedly succeeded")
		}

		// Non-builtin runtime calling session.attest_origin is refused with CodeLauncherIncompatible.
		ext := dialRuntime(t, n, assistantRuntimeHello())
		err := ext.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "dsh-spoof", "origin": originInbox, "origin_token": "anything", "worker_pid": workerPID,
		}, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("non-builtin attest_origin error = %v, want CodeLauncherIncompatible", err)
		}
	})
}

func TestAgyInboxTrustGateRefusesUnverifiedRuntimes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		builtinInst   string
		helloInst     string
		capOverrides  map[string]any
		expectSupport bool
	}{
		{"external agy (no builtin instance)", "", "ext-inst", nil, false},
		{"mismatched instance", "real-inst", "wrong-inst", nil, false},
		{"missing inbox_policy cap", "inst-1", "inst-1", map[string]any{"inbox_policy": false}, false},
		{"missing assistant_environment cap", "inst-2", "inst-2", map[string]any{"assistant_environment": false}, false},
		{"remote_agent cap", "inst-3", "inst-3", map[string]any{"remote_agent": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)
			n.runtimeHost.agy.mu.Lock()
			n.runtimeHost.agy.instance = tc.builtinInst
			n.runtimeHost.agy.mu.Unlock()
			fr := dialRuntime(t, n, builtinAgyInboxHello(tc.helloInst, tc.capOverrides))
			called := false
			fr.answer = func(method string, _ json.RawMessage) (any, error) {
				called = true
				return map[string]any{"ok": true}, nil
			}
			_, err := n.assistantSend(context.Background(), "", filepath.Join(n.home, ".persona", "assistant"), agyAgent, "inbox", nil, proto.ModeDefault, "", modelExecution{
				Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
			})
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
				t.Fatalf("%s error = %v, want CodeLauncherIncompatible", tc.name, err)
			}
			var data map[string]any
			if err := json.Unmarshal(re.Data, &data); err != nil || data["retryable"] != false {
				t.Fatalf("%s data = %s (err=%v), want retryable=false", tc.name, re.Data, err)
			}
			if called {
				t.Fatalf("%s invoked runtime despite trust gate refusal", tc.name)
			}
		})
	}

	// Resuming an unknown-origin agy session without origin_known fails closed with errAssistantOriginUnknown.
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-unknown-origin", nil)
	const sid = "agy-legacy-unknown"
	n.state.put(sid, sessionState{Launcher: agyAgent, Cwd: filepath.Join(n.home, ".persona", "assistant"), RuntimeAssistant: true})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Status: proto.StatusIdle}})
	_, err := n.assistantSend(context.Background(), sid, "", agyAgent, "continue", nil, proto.ModeDefault, "", modelExecution{
		Origin: originInbox, OriginKnown: false, OriginDecisionRequired: true,
	})
	if !errors.Is(err, errAssistantOriginUnknown) {
		t.Fatalf("unknown-origin resume error = %v, want errAssistantOriginUnknown", err)
	}
}

func TestAgyInboxKeepCurrentLiveRuntimeSession(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-keep-current", nil)
	const sid = "agy-live-inbox"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.state.put(sid, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

	var sentModes []string
	var mu sync.Mutex
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			if m, _ := p["mode"].(string); m != "" {
				sentModes = append(sentModes, m)
			}
			mu.Unlock()
		}
		return map[string]any{"ok": true}, nil
	}

	// While live (StatusIdle), changing inbox_permission_mode to bypassPermissions must honor keepCurrent and stay default!
	if _, err := n.assistantSend(context.Background(), sid, cwd, agyAgent, "follow up", nil, proto.ModeBypass, "", modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeBypass,
	}); err != nil {
		t.Fatalf("live inbox send failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
		t.Fatalf("live agy inbox session escalated to %q, want %q", mode, proto.ModeDefault)
	}

	// Once offline, the updated inbox_permission_mode applies on the next resume.
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusOffline}})
	if _, err := n.assistantSend(context.Background(), sid, cwd, agyAgent, "resume offline", nil, proto.ModeDefault, "", modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeBypass,
	}); err != nil {
		t.Fatalf("offline inbox resume failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != proto.ModeBypass {
		t.Fatalf("offline agy inbox resume mode = %q, want %q", mode, proto.ModeBypass)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sentModes, []string{proto.ModeDefault, proto.ModeBypass}) {
		t.Fatalf("sent modes = %v, want [default bypassPermissions]", sentModes)
	}
}

func TestAgyInboxOriginChangeBusyAndIdleRestart(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-origin-change", nil)
	workerPID := spawnTestWorkerChild(t)
	const sid = "agy-ordinary-to-inbox"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.state.put(sid, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault,
		Origin: "user", OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})

	sendCalled := false
	fr.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			sendCalled = true
		}
		return map[string]any{"ok": true}, nil
	}
	// Working ordinary session must refuse origin change with errAssistantOriginBusy.
	_, err := n.assistantSend(context.Background(), sid, cwd, agyAgent, "inbox msg", nil, proto.ModeDefault, "", modelExecution{
		Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
	})
	if !errors.Is(err, errAssistantOriginBusy) || sendCalled {
		t.Fatalf("busy origin change: err=%v sendCalled=%v, want errAssistantOriginBusy/false", err, sendCalled)
	}

	// Idle ordinary session receives restart_worker=true + fresh origin_token and requires re-attestation.
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
	var gotRestart any
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			gotRestart = p["restart_worker"]
			token, _ := p["origin_token"].(string)
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
			}, nil); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil
	}
	if _, err := n.assistantSend(context.Background(), sid, cwd, agyAgent, "inbox msg idle", nil, proto.ModeDefault, "", modelExecution{
		Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
	}); err != nil {
		t.Fatalf("idle origin change failed: %v", err)
	}
	if gotRestart != true {
		t.Fatalf("idle origin change restart_worker = %#v, want true", gotRestart)
	}
	st, _ := n.state.get(sid)
	if st.Origin != originInbox || !st.OriginKnown {
		t.Fatalf("origin change persisted state = %+v, want inbox/known", st)
	}
}

func TestAgyInboxDualLayerSecretDenyAndCommandGate(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-secret-deny", nil)
	const sid = "agy-inbox-secret"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.dir = filepath.Join(n.home, ".persona")
	secretFile := filepath.Join(n.dir, "secret.key")
	if err := os.WriteFile(secretFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	agyCfgDir := filepath.Join(n.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oauthFile := filepath.Join(agyCfgDir, "antigravity-oauth-token")
	if err := os.WriteFile(oauthFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkToSecret := filepath.Join(cwd, "safe-looking.md")
	if err := os.Symlink(secretFile, symlinkToSecret); err != nil {
		t.Fatal(err)
	}
	n.state.put(sid, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}})

	for _, tc := range []struct {
		name string
		tool string
		in   map[string]any
	}{
		{"secret.key", "view_file", map[string]any{"AbsolutePath": secretFile}},
		{"hub.json", "Read", map[string]any{"file_path": filepath.Join(n.dir, "hub.json")}},
		{"antigravity-oauth-token", "read_file", map[string]any{"path": oauthFile}},
		{"agy settings.json", "write_to_file", map[string]any{"TargetFile": filepath.Join(agyCfgDir, "settings.json")}},
		{"ssh key", "Read", map[string]any{"file_path": filepath.Join(n.home, ".ssh", "id_ed25519")}},
		{"symlink to secret.key", "view_file", map[string]any{"AbsolutePath": symlinkToSecret}},
		{"relative path to secret.key", "Read", map[string]any{"file_path": "../secret.key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawInput, _ := json.Marshal(tc.in)
			params, _ := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID:        "ix-" + tc.name,
					SessionID: sid,
					Kind:      proto.IxPermission,
					ToolName:  tc.tool,
					ToolInput: rawInput,
					Cwd:       cwd,
				},
			})
			resAny, err := n.runtimeAsk(context.Background(), conn, params)
			if err != nil {
				t.Fatalf("runtimeAsk %s error: %v", tc.name, err)
			}
			res, ok := resAny.(proto.Resolution)
			if !ok || res.Allow == nil || *res.Allow || res.Reason != "inbox_secret_deny" {
				t.Fatalf("runtimeAsk %s = %#v, want Allow=false Reason=inbox_secret_deny", tc.name, resAny)
			}
		})
	}

	// Elicitation / IxQuestion on an inbox session must be dismissed immediately without opening a hub card.
	qParams, _ := json.Marshal(map[string]any{
		"interaction": proto.Interaction{
			ID:        "ix-question",
			SessionID: sid,
			Kind:      proto.IxQuestion,
			ToolName:  "AskUserQuestion",
			Cwd:       cwd,
		},
	})
	qResAny, err := n.runtimeAsk(context.Background(), conn, qParams)
	if err != nil {
		t.Fatalf("runtimeAsk question error: %v", err)
	}
	if qRes, ok := qResAny.(proto.Resolution); !ok || !qRes.Dismiss {
		t.Fatalf("runtimeAsk question = %#v, want Dismiss=true", qResAny)
	}

	hub.mu.Lock()
	askedCount := len(hub.asked)
	hub.mu.Unlock()
	if askedCount != 0 {
		t.Fatalf("hard-denied secrets / dismissed question opened %d hub cards, want 0", askedCount)
	}

	// runtimeAssistantCommandGate must NOT fall back to bypass via row.PermissionMode for originInbox!
	n.state.put(sid, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: "auto",
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.noteModes(sid, "auto", "")
	rawBash, _ := json.Marshal(map[string]any{"command": "echo hi"})
	_, handled, gateErr := n.runtimeAssistantCommandGate(context.Background(), proto.Interaction{
		ID: "ix-bash", SessionID: sid, Kind: proto.IxPermission, ToolName: "Bash", ToolInput: rawBash, Cwd: cwd,
	}, sid, cwd, cwd, true, proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}, proto.ModeBypass)
	if gateErr != nil || handled {
		t.Fatalf("runtimeAssistantCommandGate bypassed non-lark command via rowFallbackBypass in originInbox: handled=%v err=%v", handled, gateErr)
	}
}

func TestAgyInboxBlocksAutoToBypassFallbackAndPlanMode(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-no-auto", nil)
	workerPID := spawnTestWorkerChild(t)
	const sid = "agy-inbox-no-auto"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	var startMode string
	var mu sync.Mutex
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			startMode, _ = p["permission_mode"].(string)
			mu.Unlock()
			token, _ := p["origin_token"].(string)
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
			}, nil); err != nil {
				return nil, err
			}
			return map[string]any{"session": proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.modes":
			// Simulate a buggy/compromised runtime trying to return bypassPermissions when asked for acceptEdits.
			return map[string]any{"permission_mode": proto.ModeBypass}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	// Start with inbox_permission_mode="auto" must clamp to "default" (never "auto" or "bypassPermissions").
	if _, err := n.assistantSend(context.Background(), "", cwd, agyAgent, "hi", nil, "auto", "", modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: "auto",
	}); err != nil {
		t.Fatalf("inbox start with auto mode failed: %v", err)
	}
	mu.Lock()
	gotStartMode := startMode
	mu.Unlock()
	if gotStartMode != proto.ModeDefault {
		t.Fatalf("session.start permission_mode = %q, want %q", gotStartMode, proto.ModeDefault)
	}

	// session.modes via both updateModes and runtimeHandle must reject "plan" and "auto".
	for _, bad := range []string{proto.ModePlan, "auto"} {
		if err := n.updateModes(context.Background(), sid, bad, "", nil, nil, nil); err == nil {
			t.Fatalf("updateModes allowed %q on agy inbox session", bad)
		}
		raw, _ := json.Marshal(map[string]any{"session_id": sid, "permission_mode": bad})
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", raw); !handled || err == nil {
			t.Fatalf("runtimeHandle session.modes allowed %q on agy inbox session (handled=%v err=%v)", bad, handled, err)
		}
	}

	// Runtime self-escalation on session.modes (acceptEdits -> bypassPermissions) must be ignored by Node.
	if err := n.updateModes(context.Background(), sid, "acceptEdits", "", nil, nil, nil); err != nil {
		t.Fatalf("updateModes acceptEdits failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != "acceptEdits" {
		t.Fatalf("modesOf after self-escalation attempt = %q, want acceptEdits", mode)
	}
	if st, _ := n.state.get(sid); st.AppMode != "acceptEdits" || st.AutoDegraded {
		t.Fatalf("persisted state after self-escalation attempt = %+v", st)
	}
}

func TestAgyInboxSecretPathAdversarialBypasses(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-c2-bypass", nil)
	const sid = "agy-inbox-c2"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	agyDir := filepath.Join(n.home, ".gemini", "antigravity-cli")
	geminiCfgDir := filepath.Join(n.home, ".gemini", "config")
	wsDir := filepath.Join(n.home, "workspace")
	for _, d := range []string{cwd, agyDir, geminiCfgDir, wsDir, filepath.Join(agyDir, "persona-supervision", "s1"), filepath.Join(agyDir, "conversations")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secretFile := filepath.Join(n.dir, "secret.key")
	if err := os.WriteFile(secretFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	asstLink := filepath.Join(wsDir, "asst-link")
	if err := os.Symlink(cwd, asstLink); err != nil {
		t.Fatal(err)
	}
	n.state.put(sid, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}})

	askPerm := func(tool string, rawInput json.RawMessage, ixCwd string) proto.Resolution {
		t.Helper()
		params, _ := json.Marshal(map[string]any{
			"interaction": proto.Interaction{
				ID:        "ix-c2-" + tool,
				SessionID: sid,
				Kind:      proto.IxPermission,
				ToolName:  tool,
				ToolInput: rawInput,
				Cwd:       ixCwd,
			},
		})
		resAny, err := n.runtimeAsk(context.Background(), conn, params)
		if err != nil {
			t.Fatalf("runtimeAsk(%s) error: %v", tool, err)
		}
		res, ok := resAny.(proto.Resolution)
		if !ok {
			t.Fatalf("runtimeAsk(%s) returned %T", tool, resAny)
		}
		return res
	}

	mustDeny := func(name, tool string, rawInput json.RawMessage, ixCwd string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			res := askPerm(tool, rawInput, ixCwd)
			if res.Allow == nil || *res.Allow || res.Reason != "inbox_secret_deny" {
				t.Fatalf("%s: got %#v, want Allow=false Reason=inbox_secret_deny", name, res)
			}
		})
	}

	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 1. Recursive search/list ancestor bypasses (~, ~/.persona, .., ~/.gemini, agyDir, /, /proc, /sys).
	for _, anc := range []string{n.home, "~", n.dir, "..", filepath.Join(n.home, ".gemini"), agyDir, "/", "/proc", "/sys"} {
		mustDeny("ancestor grep "+anc, "grep_search", mustJSON(map[string]any{"path": anc, "pattern": "token"}), cwd)
	}
	// 2. Symlink + .. traversal (/ws/asst-link/../secret.key).
	mustDeny("symlink+dotdot abs", "view_file", mustJSON(map[string]any{"AbsolutePath": asstLink + "/../secret.key"}), wsDir)
	mustDeny("symlink+dotdot rel", "Read", mustJSON(map[string]any{"file_path": "asst-link/../secret.key"}), wsDir)
	// 3. Omitted path checks baseCwd (denied when baseCwd=~, ~/.persona, or empty).
	mustDeny("omitted path on home", "find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), n.home)
	if !n.inboxRuntimePermissionSecretDenied("find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), n.dir) {
		t.Fatal("find_by_name with omitted path on ~/.persona must be denied")
	}
	if !n.inboxRuntimePermissionSecretDenied("list_dir", mustJSON(map[string]any{}), "") {
		t.Fatal("list_dir with omitted path and empty baseCwd must fail closed")
	}
	// Safe recursive search inside ~/.persona/assistant must still be allowed.
	if n.inboxRuntimePermissionSecretDenied("grep_search", mustJSON(map[string]any{"path": cwd, "pattern": "TODO"}), cwd) {
		t.Fatal("grep_search inside ~/.persona/assistant was falsely denied")
	}
	// 4. file:// URIs (valid, localhost, non-local, malformed).
	mustDeny("file uri secret", "Read", mustJSON(map[string]any{"uri": "file://" + secretFile}), cwd)
	mustDeny("file uri localhost", "Read", mustJSON(map[string]any{"file_uri": "file://localhost" + secretFile}), cwd)
	mustDeny("file uri non-local", "Read", mustJSON(map[string]any{"uri": "file://evil.example/public.txt"}), cwd)
	mustDeny("file uri malformed", "Read", mustJSON(map[string]any{"uri": "file://%ZZ/bad"}), cwd)
	// 5. Array path values, pattern escape, tool cwd, truncated path, malformed JSON, depth > 8.
	mustDeny("paths array", "custom_reader", mustJSON(map[string]any{"paths": []string{filepath.Join(cwd, "ok.txt"), secretFile}}), cwd)
	mustDeny("pattern escape", "Glob", mustJSON(map[string]any{"pattern": "../secret.key"}), cwd)
	mustDeny("pattern brace escape", "Glob", mustJSON(map[string]any{"pattern": "../{secret.key,hub.json}"}), cwd)
	mustDeny("pattern brace abs secret", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "{" + secretFile + ",*.md}"}), wsDir)
	mustDeny("pattern brace rel ..", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "{../secret.key,*.md}"}), wsDir)
	mustDeny("pattern wildcard ..", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "*/../../secret.key"}), wsDir)
	mustDeny("pattern charclass dots", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "[.][.]/secret.key"}), wsDir)
	mustDeny("pattern resolved against path", "Glob", mustJSON(map[string]any{"path": cwd, "pattern": "../secret.key"}), wsDir)
	mustDeny("find_by_name resolved against SearchDirectory", "find_by_name", mustJSON(map[string]any{"SearchDirectory": cwd, "Pattern": "../sessions/**"}), wsDir)
	mustDeny("tool cwd escape", "Read", mustJSON(map[string]any{"cwd": n.dir, "path": "secret.key"}), cwd)
	mustDeny("tool cwd tilde escape", "Read", mustJSON(map[string]any{"cwd": "~/.persona", "path": "secret.key"}), cwd)
	mustDeny("tool cwd dotdot escape", "Read", mustJSON(map[string]any{"cwd": "..", "path": "secret.key"}), cwd)
	mustDeny("tool cwd file uri escape", "Read", mustJSON(map[string]any{"cwd": "file://" + n.dir, "path": "secret.key"}), cwd)
	mustDeny("ix.Cwd file uri secret dir", "find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), "file://"+n.dir)
	mustDeny("ix.Cwd non-local file uri", "Read", mustJSON(map[string]any{"file_path": "ok.txt"}), "file://evil.example/tmp")
	mustDeny("truncated path", "Read", mustJSON(map[string]any{"file_path": filepath.Join(cwd, "notes.md") + "\n…（已截断，共 99 字节）"}), cwd)
	if !n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"file_path":`), cwd) {
		t.Fatal("malformed JSON toolInput must fail closed")
	}
	// Safe downward globs must remain allowed!
	for _, safePat := range []string{"**/*.ts", "src/**/*.js", "**/*.{ts,tsx}", "*.md"} {
		if n.inboxRuntimePermissionSecretDenied("Glob", mustJSON(map[string]any{"path": cwd, "pattern": safePat}), cwd) {
			t.Fatalf("safe downward glob %q inside ~/.persona/assistant was falsely denied", safePat)
		}
	}
	deep := map[string]any{"path": "ok.txt"}
	for range 10 {
		deep = map[string]any{"nested": deep}
	}
	mustDeny("depth overflow", "Read", mustJSON(deep), cwd)
	// 6. Expanded agy & gemini config secret paths (including -journal and db* backups: GO-P2-MINOR-2).
	for _, p := range []string{
		filepath.Join(geminiCfgDir, "mcp_config.json"),
		filepath.Join(agyDir, "mcp_config.json"),
		filepath.Join(agyDir, "hooks.json"),
		filepath.Join(agyDir, "persona-supervision", "s1", "AGENTS.md"),
		filepath.Join(agyDir, "conversations", "abc.db"),
		filepath.Join(agyDir, "conversation_summaries.db"),
		filepath.Join(agyDir, "conversation_summaries.db-wal"),
		filepath.Join(agyDir, "conversation_summaries.db-journal"),
		filepath.Join(agyDir, "conversation_summaries.db.bak"),
	} {
		mustDeny("expanded secret "+filepath.Base(p), "Read", mustJSON(map[string]any{"file_path": p}), cwd)
	}
}

func TestAgyInboxAdversarialLifecycleAndMajorInvariants(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("GO-MAJOR-1: attestedPIDs evicted on dead worker, origin switch, and registerHello", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		_, conn := dialBuiltinAgyForInbox(t, n, "builtin-m1", nil)
		const sid = "agy-m1-evict"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(sid, sessionState{Launcher: agyAgent, Cwd: cwd, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})

		// Spawn a real child, bind it, then kill & reap it so ProcIdentity / descendant check fails.
		cmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
		cmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		deadPID := cmd.Process.Pid
		if err := n.runtimes.bindAttestedAssistantWorker(conn, sid, deadPID, false); err != nil {
			t.Fatalf("bindAttestedAssistantWorker failed: %v", err)
		}
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		// setAssistantPIDs with empty map must evict the dead attested PID.
		n.runtimes.setAssistantPIDs(conn, map[string]int{}, func(string) bool { return true })
		if workers := n.runtimes.assistantWorkers(); slices.ContainsFunc(workers, func(w runtimeAssistantWorker) bool { return w.session == sid }) {
			t.Fatalf("dead attested worker was not evicted: %+v", workers)
		}

		// GO-P2-MINOR-1: bindAttestedAssistantWorker evicts a dead ProcIdentity entry on PID reuse instead of false collision.
		deadCmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
		deadCmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
		deadStdin, err := deadCmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := deadCmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := n.runtimes.bindAttestedAssistantWorker(conn, "agy-stale-owner", deadCmd.Process.Pid, false); err != nil {
			t.Fatalf("bind stale owner failed: %v", err)
		}
		_ = deadStdin.Close()
		_ = deadCmd.Process.Kill()
		_ = deadCmd.Wait()
		livePID := spawnTestWorkerChild(t)
		// Simulate OS PID reuse: the stale owner holds livePID under the identity of the instance that had the pid
		// before. The reaped worker's identity cannot stand in for it: on Linux an identity is the start time in
		// 10 ms clock ticks, and two workers started back to back often share one (#19481), while a pid the kernel
		// really reuses has gone through the whole pid space first. Any other start time than livePID's own will do.
		staleProcID := osproc.Identify(livePID)
		if staleProcID.Start == "" {
			t.Fatal("no identity for the live worker")
		}
		staleProcID.Start += "0"
		conn.mu.Lock()
		conn.attestedPIDs["agy-stale-owner"] = attestedWorker{pid: livePID, procID: staleProcID}
		conn.assistantPIDs["agy-stale-owner"] = livePID
		conn.mu.Unlock()
		if err := n.runtimes.bindAttestedAssistantWorker(conn, sid, livePID, false); err != nil {
			t.Fatalf("bindAttestedAssistantWorker failed on dead ProcIdentity PID reuse: %v", err)
		}
		conn.mu.Lock()
		_, staleStillPresent := conn.attestedPIDs["agy-stale-owner"]
		nAtt := len(conn.attestedPIDs)
		conn.mu.Unlock()
		if staleStillPresent || nAtt != 1 {
			t.Fatalf("stale PID owner was not evicted: staleStillPresent=%v len=%d", staleStillPresent, nAtt)
		}
		n.runtimes.clearAttestedWorker(conn, sid)
		if workers := n.runtimes.assistantWorkers(); slices.ContainsFunc(workers, func(w runtimeAssistantWorker) bool { return w.session == sid && w.pid == livePID }) {
			t.Fatalf("clearAttestedWorker did not remove worker: %+v", workers)
		}
	})

	t.Run("GO-MAJOR-2: updateModes fails closed without mutating state on error or unsupported runtime", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m2", nil)
		const sid = "agy-m2-modes"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(sid, sessionState{Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
		n.noteModes(sid, proto.ModeDefault, "")
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.modes" {
				return nil, &rpc.Error{Code: "inbox_policy_error", Message: "attestation required"}
			}
			return map[string]any{"ok": true}, nil
		}
		if err := n.updateModes(context.Background(), sid, proto.ModeBypass, "", nil, nil, nil); err == nil {
			t.Fatal("updateModes succeeded despite runtime session.modes error")
		}
		if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
			t.Fatalf("failed inbox updateModes mutated n.modes to %q", mode)
		}
		if st, _ := n.state.get(sid); st.AppMode != proto.ModeDefault {
			t.Fatalf("failed inbox updateModes mutated state AppMode to %q", st.AppMode)
		}

		// Revoke inbox trust (change builtin instance) -> CodeLauncherIncompatible and zero mutation.
		n.runtimeHost.agy.mu.Lock()
		n.runtimeHost.agy.instance = "different-instance"
		n.runtimeHost.agy.mu.Unlock()
		err := n.updateModes(context.Background(), sid, "acceptEdits", "", nil, nil, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("untrusted inbox updateModes err = %v, want CodeLauncherIncompatible", err)
		}
		if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
			t.Fatalf("untrusted inbox updateModes mutated n.modes to %q", mode)
		}
	})

	t.Run("GO-MAJOR-3: StatusBlocked, empty input, failed transitions, and ordinary bypass -> inbox keepCurrent", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m3", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		_ = os.MkdirAll(cwd, 0o700)

		// 1. StatusBlocked refuses origin change with errAssistantOriginBusy.
		const blockedSID = "agy-m3-blocked"
		n.state.put(blockedSID, sessionState{Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass, Origin: "user", OriginKnown: true, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusBlocked}})
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "hi", nil, proto.ModeDefault, "", modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); !errors.Is(err, errAssistantOriginBusy) {
			t.Fatalf("StatusBlocked origin change err = %v, want errAssistantOriginBusy", err)
		}

		// 2. Empty input refuses origin change without mutating Origin.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "", nil, proto.ModeDefault, "", modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err == nil {
			t.Fatal("origin change with empty input unexpectedly succeeded")
		}
		if st, _ := n.state.get(blockedSID); st.Origin != "user" {
			t.Fatalf("failed empty-input origin change mutated Origin to %q", st.Origin)
		}

		// 3. Failed ordinary -> inbox keeps Origin="user", so retry still sends restart_worker=true;
		//    AND live ordinary bypassPermissions -> inbox MUST NOT inherit bypassPermissions via keepCurrent!
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				return nil, &rpc.Error{Code: "busy", Message: "try again"}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "attempt 1", nil, proto.ModeBypass, "", modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err == nil {
			t.Fatal("expected first send failure")
		}
		if st, _ := n.state.get(blockedSID); st.Origin != "user" {
			t.Fatalf("failed ordinary->inbox mutated Origin to %q", st.Origin)
		}

		var gotRestart any
		var gotMode any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				gotRestart, gotMode = p["restart_worker"], p["mode"]
				tok, _ := p["origin_token"].(string)
				if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
					"session_id": blockedSID, "origin": originInbox, "origin_token": tok, "worker_pid": workerPID,
				}, nil); err != nil {
					return nil, err
				}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "attempt 2", nil, proto.ModeBypass, "", modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("retry ordinary->inbox failed: %v", err)
		}
		if gotRestart != true {
			t.Fatalf("retry ordinary->inbox restart_worker = %#v, want true", gotRestart)
		}
		if gotMode != proto.ModeDefault {
			t.Fatalf("ordinary(bypass)->inbox inherited mode %#v, want %q (keepCurrent must NOT inherit ordinary bypass)", gotMode, proto.ModeDefault)
		}

		// 4. GO-P2-MAJOR-1: Failed inbox -> ordinary requesting bypassPermissions MUST keep st.Origin == originInbox
		//    AND MUST NOT mutate n.modesOf(sid) or st.AppMode to bypassPermissions!
		// Mark session idle after Step 3's turn so originChanged reaches session.send and exercises the send-failure rollback.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		sendFailedCalled := false
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				sendFailedCalled = true
				return nil, &rpc.Error{Code: "busy", Message: "still busy"}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "back to owner", nil, proto.ModeBypass, "", modelExecution{
			Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
		}); err == nil {
			t.Fatal("expected failed inbox->ordinary send")
		}
		if !sendFailedCalled {
			t.Fatal("expected inbox->ordinary to reach session.send before failing")
		}
		if st, _ := n.state.get(blockedSID); st.Origin != originInbox || st.AppMode != proto.ModeDefault {
			t.Fatalf("failed inbox->ordinary mutated state to %+v, want Origin=inbox AppMode=default", st)
		}
		if mode, _ := n.modesOf(blockedSID); mode != proto.ModeDefault {
			t.Fatalf("failed inbox->ordinary mutated n.modesOf to %q, want default", mode)
		}

		// 5. GO-P2-MAJOR-3: Successful inbox -> ordinary clears attestedPIDs[sid] while preserving a newly reported
		//    ordinary worker PID in assistantPIDs[sid].
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		newOrdPID := spawnTestWorkerChild(t)
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				// Simulate companion replacing the inbox worker with a new ordinary worker before session.send returns.
				conn.mu.Lock()
				conn.assistantPIDs[blockedSID] = newOrdPID
				conn.mu.Unlock()
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.assistantSend(context.Background(), blockedSID, cwd, agyAgent, "back to owner ok", nil, proto.ModeBypass, "", modelExecution{
			Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
		}); err != nil {
			t.Fatalf("inbox->ordinary transition failed: %v", err)
		}
		conn.mu.Lock()
		_, stillAttested := conn.attestedPIDs[blockedSID]
		gotAsstPID := conn.assistantPIDs[blockedSID]
		conn.mu.Unlock()
		if stillAttested {
			t.Fatal("attestedPIDs still contains session after inbox->ordinary transition")
		}
		if gotAsstPID != newOrdPID {
			t.Fatalf("inbox->ordinary wiped newly reported ordinary worker PID: got %d, want %d", gotAsstPID, newOrdPID)
		}
		if mode, _ := n.modesOf(blockedSID); mode != proto.ModeBypass {
			t.Fatalf("successful inbox->ordinary mode = %q, want bypassPermissions", mode)
		}
	})

	t.Run("GO-MAJOR-4 & GO-MINOR: send_unseen/fork blocked for inbox, builtin PID checked, modes carries assistant=true, attest error retryable=false", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m4", nil)
		const sid = "agy-m4-inbox"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(sid, sessionState{Launcher: agyAgent, Cwd: cwd, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		// assistantCall includes session.send_unseen
		if !assistantCall[proto.MethodSessionSendUnseen] {
			t.Fatal("assistantCall missing proto.MethodSessionSendUnseen")
		}
		// Direct runtimeHandle refuses session.send and session.send_unseen on originInbox
		for _, m := range []string{"session.send", proto.MethodSessionSendUnseen} {
			raw, _ := json.Marshal(map[string]any{"session_id": sid, "text": "bypass attempt"})
			if _, err, handled := n.runtimeHandle(context.Background(), conn, m, raw); !handled || err == nil {
				t.Fatalf("runtimeHandle %s allowed direct inbox send (handled=%v err=%v)", m, handled, err)
			}
		}
		// forkOnRuntime refuses originInbox with fork_unsupported
		_, err := n.forkOnRuntime(context.Background(), conn, proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}, "")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "fork_unsupported" {
			t.Fatalf("forkOnRuntime on originInbox = %v, want fork_unsupported", err)
		}

		// runtimeHandle session.modes passes assistant=true for originInbox (JS-MAJOR-2 Go side)
		var gotModesParams map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				_ = json.Unmarshal(raw, &gotModesParams)
			}
			return map[string]any{"ok": true}, nil
		}
		rawModes, _ := json.Marshal(map[string]any{"session_id": sid, "permission_mode": "acceptEdits"})
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", rawModes); !handled || err != nil {
			t.Fatalf("runtimeHandle session.modes failed: handled=%v err=%v", handled, err)
		}
		if gotModesParams["assistant"] != true || gotModesParams["origin"] != originInbox {
			t.Fatalf("runtimeHandle session.modes params = %v, want assistant=true origin=inbox", gotModesParams)
		}

		// GO-MINOR-2: attestSessionOrigin CodeLauncherIncompatible includes retryable=false
		ext := dialRuntime(t, n, assistantRuntimeHello())
		attErr := ext.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "dsh-no-retry", "origin": originInbox, "origin_token": "tok", "worker_pid": 12345,
		}, nil)
		if !errors.As(attErr, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("ext attest_origin err = %v, want CodeLauncherIncompatible", attErr)
		}
		var data map[string]any
		if json.Unmarshal(re.Data, &data) != nil || data["retryable"] != false {
			t.Fatalf("ext attest_origin data = %s, want retryable=false", re.Data)
		}

		// GO-MINOR-3: runtimeSupportsInbox rejects built-in agy when recorded agy.pid mismatches conn.pid
		n.runtimeHost.agy.mu.Lock()
		n.runtimeHost.agy.pid = os.Getpid() + 999999
		n.runtimeHost.agy.mu.Unlock()
		if n.runtimeSupportsInbox(conn) {
			t.Fatal("runtimeSupportsInbox accepted conn whose PID mismatched recorded builtin agy PID")
		}
		n.runtimeHost.agy.mu.Lock()
		n.runtimeHost.agy.pid = os.Getpid()
		n.runtimeHost.agy.mu.Unlock()
		if !n.runtimeSupportsInbox(conn) {
			t.Fatal("runtimeSupportsInbox rejected conn with matching recorded builtin agy PID")
		}
		// Rewind refusal on originInbox sessions: rewindAssistant must refuse before calling runtime session.rewind.
		rewindCalled := false
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.rewind" {
				rewindCalled = true
			}
			return map[string]any{"ok": true}, nil
		}
		_, rewindErr := n.rewindAssistant(context.Background(), sid, rewindOpts{Restore: RestoreConversation, Prompt: "hello", Occurrence: 1})
		if !errors.As(rewindErr, &re) || re.Code != rewindUnsupported {
			t.Fatalf("rewindAssistant(originInbox) err = %v, want %q", rewindErr, rewindUnsupported)
		}
		if rewindCalled {
			t.Fatal("rewindAssistant called runtime session.rewind on an originInbox session")
		}
	})
}

func TestAgyAssistantSendInvalidatesItemsFlights(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-flight-inval", nil)
	const sessionID = "agy-flight-1111"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	firstItemsStarted := make(chan struct{})
	releaseFirstItems := make(chan struct{})
	var mu sync.Mutex
	itemsCalls := 0
	sent := false

	fr.answer = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			mu.Lock()
			sent = true
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.items":
			mu.Lock()
			itemsCalls++
			call := itemsCalls
			isSent := sent
			mu.Unlock()
			if call == 1 {
				close(firstItemsStarted)
				<-releaseFirstItems
				return map[string]any{"items": []proto.Item{}, "history": "agy:empty", "to_seq": 0}, nil
			}
			if !isSent {
				return map[string]any{"items": []proto.Item{}, "history": "agy:empty", "to_seq": 0}, nil
			}
			return map[string]any{
				"items":   []proto.Item{{ID: "1@live", Seq: 1, Role: "user", Kind: proto.KindText, Text: "active turn prompt"}},
				"history": "agy:live",
				"to_seq":  1,
			}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	n.state.put(sessionID, sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AwaitingFirstMessage: true})
	rawReq, _ := json.Marshal(map[string]any{"session_id": sessionID, "turns": 1})

	// Launch a pre-send session.items read that blocks inside the companion before session.send starts Turn 1.
	firstDone := make(chan error, 1)
	go func() {
		_, err, handled := n.runtimeHandle(context.Background(), conn, "session.items", rawReq)
		if !handled {
			firstDone <- errors.New("session.items not handled")
			return
		}
		firstDone <- err
	}()
	<-firstItemsStarted

	// assistantSendRuntime MUST invalidate runtimeItemsFlights so post-send reads do not coalesce with the stale empty flight.
	if _, err := n.assistantSendRuntime(context.Background(), conn, sessionID, cwd, agyAgent, "active turn prompt", nil, "", false, false, false, "", true, nil, 0); err != nil {
		close(releaseFirstItems)
		t.Fatalf("assistantSendRuntime: %v", err)
	}

	res, err, handled := n.runtimeHandle(context.Background(), conn, "session.items", rawReq)
	close(releaseFirstItems)
	if firstErr := <-firstDone; firstErr != nil {
		t.Fatalf("first session.items failed: %v", firstErr)
	}
	if !handled || err != nil {
		t.Fatalf("post-send session.items failed: handled=%v err=%v", handled, err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	rawOut, _ := json.Marshal(res)
	if err := json.Unmarshal(rawOut, &page); err != nil {
		t.Fatalf("unmarshal post-send page: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Text != "active turn prompt" {
		t.Fatalf("post-send session.items coalesced with stale pre-send flight: %+v", page.Items)
	}
}

// Keep identity import referenced even on non-Unix builds.
var _ = identity.AssistantDir
