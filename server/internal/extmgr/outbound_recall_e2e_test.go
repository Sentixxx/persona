package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	cserve "github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

type recallableOutboundPlugin struct {
	testOutboundConnector
	mu       sync.Mutex
	recalled []connector.SentMessage
}

func (p *recallableOutboundPlugin) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (p *recallableOutboundPlugin) CanRecall(action string, age time.Duration) bool {
	return action == "outbound_send" && age >= 0 && age <= 24*time.Hour
}
func (p *recallableOutboundPlugin) Recall(_ context.Context, m connector.SentMessage) error {
	p.mu.Lock()
	p.recalled = append(p.recalled, m)
	p.mu.Unlock()
	return nil
}

type memoryRecallSettlementStore struct {
	Store
	mu   sync.Mutex
	rows map[int64]db.SentAsUser
}

func (s *memoryRecallSettlementStore) SentAsUserByID(_ context.Context, id int64) (db.SentAsUser, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r, ok, nil
}

func (s *memoryRecallSettlementStore) MarkSentAsUserRecalled(_ context.Context, id int64, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.RecalledAt != nil {
		return false, nil
	}
	r.RecalledAt = &at
	s.rows[id] = r
	return true, nil
}

// End-to-end verification that a message sent via InboxOutboundSend on an external
// CapOutboundSend + CapRecall plugin and settled onto sent_as_user can be recalled
// through extmgr.RecallSent with its merged target and message_ref.
func TestExtmgrOutboundPluginSendAndRecallEndToEnd(t *testing.T) {
	plug := &recallableOutboundPlugin{
		testOutboundConnector: testOutboundConnector{
			id:   "plugrecall",
			name: "Recallable Plugin",
			caps: []connector.Capability{connector.CapStatus, connector.CapOutboundSend, connector.CapRecall},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_plug_e2e_1",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": req.ResolvedTarget, "account": "2"},
				}, nil
			},
		},
	}

	reg := connector.NewRegistry(nil)
	if err := reg.Add(plug); err != nil {
		t.Fatal(err)
	}

	store := &memoryRecallSettlementStore{rows: map[int64]db.SentAsUser{}}
	m := newTestManager(t)
	m.connectors = reg
	m.store = store

	// 1. Dispatch send through extmgr.outboundSend.
	res, err := m.outboundSend(context.Background(), assistantwire.InboxOutboundSendParams{
		Connector:      "plugrecall",
		OptionKey:      "user",
		RequestKey:     "rk_e2e_1",
		Channel:        "larkcli",
		Target:         "oc_example_group",
		ResolvedTarget: "feed_e2e_9",
		Text:           "Plugin outbound message",
	})
	if err != nil || res.Outcome != connector.OutboundOutcomeSent || res.MessageRef != "om_plug_e2e_1" {
		t.Fatalf("outboundSend = %+v, err=%v", res, err)
	}

	// 2. Simulate SetSentAsUserSettlement writing the settled row under plugrecall.
	mergedTarget := map[string]string{
		"chat":      "oc_example_group",
		"identity":  "user",
		"connector": "plugrecall",
	}
	for k, v := range res.Target {
		if _, exists := mergedTarget[k]; !exists {
			mergedTarget[k] = v
		}
	}
	targetJSON, _ := json.Marshal(mergedTarget)
	store.rows[1] = db.SentAsUser{
		ID:         1,
		At:         time.Now().UTC(),
		Connector:  "plugrecall",
		Action:     res.RecallAction,
		Target:     targetJSON,
		Text:       "Plugin outbound message",
		MessageRef: res.MessageRef,
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugrecall:user","outcome":"sent"}`),
	}

	// 3. Recall through extmgr.RecallSent.
	row, err := m.RecallSent(context.Background(), 1, func(context.Context, db.SentAsUser) error { return nil })
	if err != nil {
		t.Fatalf("RecallSent failed: %v", err)
	}
	if row.RecalledAt == nil {
		t.Fatal("expected RecalledAt to be set")
	}
	plug.mu.Lock()
	defer plug.mu.Unlock()
	if len(plug.recalled) != 1 || plug.recalled[0].Ref != "om_plug_e2e_1" || plug.recalled[0].Action != "outbound_send" {
		t.Fatalf("plugin Recall received %+v", plug.recalled)
	}
	var gotTarget map[string]string
	_ = json.Unmarshal(plug.recalled[0].Target, &gotTarget)
	if gotTarget["conversation"] != "feed_e2e_9" || gotTarget["account"] != "2" {
		t.Fatalf("plugin Recall target = %+v", gotTarget)
	}
}

// Full process-wire end-to-end test: real connector/serve.Serve over Unix socket,
// extension/host.Proc, connector/proc.Conn with RecallNotBefore, extmgr.extensions
// ownership registration, outboundPrepare + outboundSend -> settled SentAsUser ->
// extmgr.RecallSent (recall.can + recall.do), plus RecallNotBefore rejection.
func TestExtmgrOutboundProcServeRecallNotBeforeEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket test")
	}
	shortHostTimings(t)

	backend := &recallableOutboundPlugin{
		testOutboundConnector: testOutboundConnector{
			id:   "plugproc",
			name: "Proc Outbound Plugin",
			caps: []connector.Capability{connector.CapStatus, connector.CapOutboundSend, connector.CapRecall},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Channel != "lark" {
					return connector.OutboundPrepareResult{Supported: false}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "user",
						Label:          "Me (Proc Plugin)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: "feed_proc_7",
						ResolvedName:   "Example Group",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_proc_e2e_1",
					RecallAction: "outbound_send",
					Target: map[string]string{
						"conversation": req.ResolvedTarget,
						"account":      "3",
						"command":      "spoof_gate", // must be stripped before settlement
					},
				}, nil
			},
		},
	}

	sockDir, err := os.MkdirTemp("/tmp", "pout-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var srvWG sync.WaitGroup
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			srvWG.Add(1)
			go func(c net.Conn) {
				defer srvWG.Done()
				defer c.Close()
				_ = cserve.Serve(ctx, c, c, backend)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		srvWG.Wait()
	})

	// proc.Conn's recall.can sends the wall-clock age of the message, and the fake plugin answers only within 24h, so
	// the install (and the send a minute after it) are placed just before now rather than on a fixed date (#19664).
	installedAt := time.Now().UTC().Add(-2 * time.Minute)
	hp := host.Start(ctx, host.Spec{
		ID:        "ext-plugproc",
		Name:      "Proc Outbound Extension",
		RPC:       true,
		RPCSocket: sock,
		Attached:  true,
		Startup:   true,
		Logf:      t.Logf,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Extension: extension.ExtensionInfo{ID: "ext-plugproc", Version: "1.0.0"},
				Active:    map[string][]string{"connectors": {"plugproc"}},
			}, nil
		},
		Handle: func(context.Context, string, json.RawMessage) (any, error) {
			return nil, errors.New("unexpected plugin call")
		},
	})
	t.Cleanup(hp.Stop)

	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !hp.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("attached host.Proc did not become ready")
		}
		<-tick.C
	}

	pc := proc.New(proc.Config{
		ID:              "plugproc",
		Name:            "Proc Outbound Plugin",
		Manifest:        connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapOutboundSend, connector.CapRecall}},
		Logf:            t.Logf,
		Link:            &proc.Link{Proc: hp, ID: "plugproc"},
		RecallNotBefore: installedAt,
	})
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		pc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-pcDone
	})
	for pc.Status(ctx).State != connector.StateOK {
		if time.Now().After(deadline) {
			t.Fatalf("proc.Conn status stayed %+v, want ok", pc.Status(ctx))
		}
		<-tick.C
	}

	reg := connector.NewRegistry(nil)
	if err := reg.Add(pc); err != nil {
		t.Fatal(err)
	}

	store := &memoryRecallSettlementStore{rows: map[int64]db.SentAsUser{}}
	m := newTestManager(t)
	m.connectors = reg
	m.store = store
	m.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	m.extensions.byID["ext-plugproc"] = &hubExtension{
		conns:           []*proc.Conn{pc},
		recallNotBefore: installedAt,
	}

	// 1. Prepare over real proc.Conn -> serve.Serve.
	prep, err := m.outboundPrepare(ctx, assistantwire.InboxOutboundPrepareParams{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Hello over proc",
	})
	if err != nil || len(prep.Options) != 1 || prep.Options[0].Key != "plugproc:user" || prep.Options[0].ResolvedTarget != "feed_proc_7" {
		t.Fatalf("proc outboundPrepare = %+v, err=%v", prep, err)
	}

	// 2. Send over real proc.Conn -> serve.Serve.
	sentAt := installedAt.Add(time.Minute)
	res, err := m.outboundSend(ctx, assistantwire.InboxOutboundSendParams{
		Connector:      "plugproc",
		OptionKey:      "user",
		RequestKey:     "rk_proc_e2e_1",
		Channel:        "larkcli",
		Target:         "oc_example_group",
		ResolvedTarget: prep.Options[0].ResolvedTarget,
		Text:           "Hello over proc",
	})
	if err != nil || res.Outcome != connector.OutboundOutcomeSent || res.MessageRef != "om_proc_e2e_1" || res.RecallAction != "outbound_send" {
		t.Fatalf("proc outboundSend = %+v, err=%v", res, err)
	}
	if _, hasCmd := res.Target["command"]; hasCmd {
		t.Fatalf("spoofed command leaked in proc outboundSend target: %+v", res.Target)
	}

	// 3. Settle ledger row (after RecallNotBefore) and verify RecallSent succeeds via recall.can + recall.do.
	mergedTarget := map[string]string{
		"chat":      "oc_example_group",
		"identity":  "user",
		"connector": "plugproc",
	}
	for k, v := range res.Target {
		if _, exists := mergedTarget[k]; !exists {
			mergedTarget[k] = v
		}
	}
	targetJSON, _ := json.Marshal(mergedTarget)
	store.rows[10] = db.SentAsUser{
		ID:         10,
		At:         sentAt,
		Connector:  "plugproc",
		Action:     res.RecallAction,
		Target:     targetJSON,
		Text:       "Hello over proc",
		MessageRef: res.MessageRef,
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugproc:user","outcome":"sent"}`),
	}
	// Row sent BEFORE RecallNotBefore must be rejected without calling plugin Recall.
	store.rows[11] = db.SentAsUser{
		ID:         11,
		At:         installedAt.Add(-time.Minute),
		Connector:  "plugproc",
		Action:     "outbound_send",
		Target:     targetJSON,
		Text:       "Old send before install",
		MessageRef: "om_proc_old_1",
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugproc:user","outcome":"sent"}`),
	}

	sentLedgerNow = func() time.Time { return sentAt.Add(10 * time.Second) }
	t.Cleanup(func() { sentLedgerNow = time.Now })

	if _, err := m.RecallSent(ctx, 11, func(context.Context, db.SentAsUser) error {
		t.Fatal("user must not be asked to confirm a pre-install recall")
		return nil
	}); codeOf(err) != RecallNotRecallable {
		t.Fatalf("pre-RecallNotBefore RecallSent err = %v, want RecallNotRecallable", err)
	}

	row, err := m.RecallSent(ctx, 10, func(context.Context, db.SentAsUser) error { return nil })
	if err != nil || row.RecalledAt == nil {
		t.Fatalf("proc RecallSent = %+v, err=%v", row, err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.recalled) != 1 || backend.recalled[0].Ref != "om_proc_e2e_1" || backend.recalled[0].Action != "outbound_send" {
		t.Fatalf("proc backend Recall received %+v", backend.recalled)
	}
	var gotTarget map[string]string
	_ = json.Unmarshal(backend.recalled[0].Target, &gotTarget)
	if gotTarget["conversation"] != "feed_proc_7" || gotTarget["account"] != "3" {
		t.Fatalf("proc backend Recall target = %+v", gotTarget)
	}
}
