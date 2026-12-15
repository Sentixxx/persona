package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type outboundMemoryStore struct {
	*inboxMemStore
	auditMu       sync.Mutex
	audit         []db.SentAsUser
	failAudit     bool
	failOutcome   bool
	onRecordAudit func()
	claims        map[string]string
	identityRead  chan struct{}
}

func (st *outboundMemoryStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := st.inboxMemStore.Setting(ctx, key, out)
	if key == outboundIdentityKey && st.identityRead != nil {
		select {
		case st.identityRead <- struct{}{}:
		default:
		}
	}
	return found, err
}

func (st *outboundMemoryStore) ClaimSend(_ context.Context, id, _, _ string) (string, error) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		st.claims = map[string]string{}
	}
	before := st.claims[id]
	if before == "" {
		st.claims[id] = "sending"
	}
	return before, nil
}

func (st *outboundMemoryStore) SendState(_ context.Context, id string) (string, error) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		return "", nil
	}
	return st.claims[id], nil
}

func (st *outboundMemoryStore) SettleSend(_ context.Context, id, state string) error {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		st.claims = map[string]string{}
	}
	if state == "" {
		delete(st.claims, id)
		return nil
	}
	st.claims[id] = state
	return nil
}

func (st *outboundMemoryStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	var before StandingAuthorizations
	_, err := st.Setting(ctx, key, &before)
	if err != nil || before.Revision != revision {
		return false, err
	}
	return true, st.PutSetting(ctx, key, value)
}

func (st *outboundMemoryStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.failAudit {
		return 0, errors.New("audit unavailable")
	}
	row.ID = int64(len(st.audit) + 1)
	st.audit = append(st.audit, row)
	hook := st.onRecordAudit
	if hook != nil {
		st.auditMu.Unlock()
		hook()
		st.auditMu.Lock()
	}
	return row.ID, nil
}

func (st *outboundMemoryStore) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	return st.SetSentAsUserResult(ctx, id, outcome, "")
}

func (st *outboundMemoryStore) SetSentAsUserResult(ctx context.Context, id int64, outcome, messageRef string) error {
	return st.SetSentAsUserSettlement(ctx, id, outcome, messageRef, "", nil)
}

func (st *outboundMemoryStore) SetSentAsUserSettlement(_ context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.failOutcome {
		return errors.New("outcome write failed")
	}
	var through map[string]string
	_ = json.Unmarshal(st.audit[id-1].LetThrough, &through)
	wasPending := through["outcome"] == "" || through["outcome"] == "pending"
	through["outcome"] = outcome
	st.audit[id-1].LetThrough, _ = json.Marshal(through)
	if ref := proto.CleanMessageRef(messageRef); ref != "" && st.audit[id-1].MessageRef == "" {
		st.audit[id-1].MessageRef = ref
	}
	if act := strings.TrimSpace(action); act != "" && wasPending {
		st.audit[id-1].Action = act
	}
	if len(targetMerge) > 0 {
		existing := map[string]string{}
		_ = json.Unmarshal(st.audit[id-1].Target, &existing)
		merged := map[string]string{}
		for k, v := range targetMerge {
			merged[k] = v
		}
		for k, v := range existing {
			merged[k] = v
		}
		st.audit[id-1].Target, _ = json.Marshal(merged)
	}
	return nil
}

type outboundConnector struct {
	extensionLark
	identities  []string
	fail        error
	nextRef     string
	beforeReply func()
}

func (*outboundConnector) ID() string { return "larkcli" }
func (c *outboundConnector) Reply(ctx context.Context, reply connector.InboxReply) error {
	_, err := c.ReplyRef(ctx, reply)
	return err
}

func (c *outboundConnector) ReplyRef(ctx context.Context, reply connector.InboxReply) (string, error) {
	if c.beforeReply != nil {
		c.beforeReply()
	}
	c.identities = append(c.identities, connectorwire.SendIdentity(ctx))
	if c.fail != nil {
		return "", c.fail
	}
	if err := c.extensionLark.Reply(ctx, reply); err != nil {
		return "", err
	}
	if c.nextRef != "" {
		return c.nextRef, nil
	}
	return fmt.Sprintf("om_example_sent_%d", len(c.got)), nil
}

func messageTestGrant(scenario string) StandingAuthorization {
	return StandingAuthorization{ID: "sa_messages", Actions: []string{"send"}, Conditions: []string{}, Quote: "Send updates in the example group.",
		Source: "settings", GrantedAt: time.Now().UTC(), Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Target: "oc_example_group", Scenario: scenario, Identity: "bot"}}
}

func outboundTestHub(t *testing.T) (*inboxHub, *outboundMemoryStore, *outboundConnector, *InboxItem) {
	t.Helper()
	h, _, it := handledHub(t)
	st := &outboundMemoryStore{inboxMemStore: h.st}
	h.setStore(func() Store { return st })
	c := &outboundConnector{}
	h.in.conns = []connector.Connector{c}
	it.Source, it.Lark = "larkcli", nil
	it.Connector = &InboxConnector{Thread: "larkcli:chat:oc_example_group:thread:omt_example", CanReply: true}
	return h, st, c, it
}

func putMessageGrant(t *testing.T, st Store, scenario string) {
	t.Helper()
	if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1, Authorizations: []StandingAuthorization{messageTestGrant(scenario)},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOutboundMessageAndAgentTransferRemainAssistantTools(t *testing.T) {
	f := newFakeHub()
	f.ownModels = true
	s := newTestService(t, f)
	tools := s.Tools(context.Background())
	for _, name := range []string{"message_send", "agent_transfer"} {
		count := 0
		for _, tool := range tools {
			if tool.Name == name {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("assistant catalog has %d entries for %s, want exactly one", count, name)
		}
		for _, tool := range s.AgentTools() {
			if tool.Name == name {
				t.Fatalf("%s must not be exposed to ordinary agents", name)
			}
		}
	}
}

func TestOutboundPromptsFitExistingBudget(t *testing.T) {
	raw, err := os.ReadFile(promptSizeBaseline)
	if err != nil {
		t.Fatal(err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	limit := 0
	for _, size := range baseline {
		limit += size
	}

	sizes := promptSizePieces(t)
	// Measure live sources too: stale goldens must not hide a newly added tool or longer instructions.
	tool, err := json.Marshal(toolsNamed([]string{"message_send"})[0])
	if err != nil {
		t.Fatal(err)
	}
	sizes["mcp_tools.assistant#message_send"] = len(tool)
	f := claudeMDHub(Device{ID: "server", Name: "服务器", Kind: "local"})
	f.ownModels = true
	s := newTestService(t, f)
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: "<hub>/data"})
	total := len(s.claudeMD(context.Background(), "server", true))
	for key, size := range sizes {
		if !strings.HasPrefix(key, "assistant_claude_md.lark_cli#") {
			total += size
		}
	}
	t.Logf("prompt footprint: %d bytes; existing budget: %d bytes", total, limit)
	if total > limit {
		t.Fatalf("outbound prompts exceed the unchanged budget by %d bytes", total-limit)
	}
}

func TestDelegatedOutboundTargetsAndAliases(t *testing.T) {
	for _, target := range []string{"", "agent_communication", "*", "oc_", "two people", "chat/path", "oc_bad?", "a\u202Eb"} {
		if validOutboundTarget(target) {
			t.Errorf("accepted invalid recipient %q", target)
		}
	}
	cfg := &assistantwire.InboxVisibilityConfig{Chats: []string{"oc_hidden"}}
	if !validOutboundTarget("100001") || !outboundAnyAliasExcludedByChats(cfg, "larkcli", "100001", []string{"oc_hidden"}, nil) {
		t.Fatal("failed to enforce canonical chat exclusion")
	}
}

func TestOutboundScopeIsStructuredAndConservative(t *testing.T) {
	grant := messageTestGrant("inbox_reply")
	if err := checkStandingGrant(grant); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*StandingAuthorization){
		func(g *StandingAuthorization) { g.Messages.Channel = "other" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_*" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_group:thread:other" },
		func(g *StandingAuthorization) { g.Messages.Scenario = "anything" },
		func(g *StandingAuthorization) { g.Messages.Identity = "auto" },
		func(g *StandingAuthorization) { g.Actions = []string{"send", "delete"} },
		func(g *StandingAuthorization) { g.Conditions = []string{"safe messages only"} },
		func(g *StandingAuthorization) { g.MachineID = "computer" },
		func(g *StandingAuthorization) { g.Directory = "/code/example" },
		func(g *StandingAuthorization) { g.Reversible = false },
	} {
		g := messageTestGrant("inbox_reply")
		mutate(&g)
		if checkStandingGrant(g) == nil {
			t.Fatalf("unsafe grant accepted: %+v / %+v", g, g.Messages)
		}
	}
}

func TestOutboundInboxAutomaticSendAndRevocation(t *testing.T) {
	ctx := context.Background()
	h, st, c, it := outboundTestHub(t)
	// Hold the handling pass the send's background delivery schedules, so it cannot move the item under the test.
	h.inbox.handing.Lock()
	t.Cleanup(h.inbox.handing.Unlock)
	putMessageGrant(t, st, "inbox_reply")
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"The example update is ready."}`); err != nil {
		t.Fatal(err)
	}
	if len(c.got) != 1 || c.got[0].Text != "The example update is ready." || c.identities[0] != "bot" {
		t.Fatalf("approved suggestion did not send as bot: %+v %v", c.got, c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"authorization_id":"sa_messages"`) ||
		!strings.Contains(string(st.audit[0].LetThrough), `"outcome":"sent"`) || !strings.Contains(string(st.audit[0].Target), "oc_example_group") {
		t.Fatalf("missing exact audit: %+v", st.audit)
	}
	// The send tells the conversation in the background (tellSoon), and that prompt opens its next processing turn.
	// The later suggestion below belongs to that turn: finish the delivery first; the item's delivery lock waits for
	// one already under way.
	h.deliverNotes(ctx, it)
	if w := serve(h.Service, "DELETE", "/api/v1/assistant/standing-authorizations/sa_messages", ""); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	h.inbox.mu.Lock()
	it.Agent.State = AgentRunning
	h.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"A later update must wait."}`); err != nil {
		t.Fatal(err)
	}
	if len(c.got) != 1 || currentSuggestion(it) == nil {
		t.Fatal("revoked grant still sent, or manual draft disappeared")
	}
	if grants, err := h.standingForDirectory(ctx, "", "/code/example"); err != nil || len(grants) != 0 {
		t.Fatalf("message scope leaked into repository grants: %+v %v", grants, err)
	}
}

func TestOutboundInboxAutomaticReplyChecksProcessingSessionAndText(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		restrict   bool
	}{
		{"secret", "Example key AKIA" + strings.Repeat("Q", 16), false},
		{"policy", "A safe draft from a restricted processing session.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, c, it := outboundTestHub(t)
			putMessageGrant(t, st, "inbox_reply")
			todoID := "td_auto_refusal_" + tc.name
			h.todos.mu.Lock()
			if h.todos.todos == nil {
				h.todos.todos = map[string]*Todo{}
			}
			h.todos.todos[todoID] = &Todo{ID: todoID, Title: "Review draft", Origin: "main"}
			h.todos.loaded = true
			h.todos.mu.Unlock()
			h.inbox.mu.Lock()
			if it.Agent == nil {
				it.Agent = &InboxAgent{}
			}
			it.Agent.TodoID = todoID
			h.inbox.mu.Unlock()
			if tc.restrict {
				if _, err := h.sessionTreeStore().SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
					MachineID: "server", SessionID: "s1",
				}); err != nil {
					t.Fatal(err)
				}
			}
			body, err := json.Marshal(map[string]string{"kind": "reply", "text": tc.text})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := suggestTool(t, h, string(body)); err == nil || strings.Contains(err.Error(), tc.text) {
				t.Fatalf("expected a redacted outbound refusal, got %v", err)
			}
			h.inbox.mu.Lock()
			draft := currentSuggestion(it)
			h.inbox.mu.Unlock()
			if draft == nil || len(c.got) != 0 || len(st.audit) != 0 {
				t.Fatalf("suggestion lost or sent: draft=%v sends=%d audit=%d", draft != nil, len(c.got), len(st.audit))
			}
			feed, err := st.Feed(t.Context(), "main", time.Time{}, 10)
			if err != nil {
				t.Fatal(err)
			}
			foundCard := false
			for _, row := range feed {
				if row.Kind == feedMessage && row.Ref == it.ID {
					foundCard = true
					break
				}
			}
			if !foundCard {
				t.Fatalf("refused auto-send did not publish manual review card for %s: feed=%+v", it.ID, feed)
			}
		})
	}
}

func TestOutboundMessageSendUsesActiveSecretInventory(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	configured := strings.Repeat("ab23", 2)
	active := strings.Repeat("4cd5", 10)
	h.ext = extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{Token: configured},
		OutboundSecrets: func() []string { return []string{active} }})
	for i, token := range []string{configured, active} {
		input, err := json.Marshal(map[string]string{"channel": "larkcli", "target": "oc_example_group",
			"text": "前" + token + "后", "idempotency_key": fmt.Sprint(i)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.toolMessageSend(t.Context(), "server", "s1", input); err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("credential %d was not refused safely: %v", i, err)
		}
	}
	if len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("credential was sent: sends=%d audit=%d", len(c.got), len(st.audit))
	}
}

func TestOutboundInboxDefaultsAndScopeMismatchesStayManual(t *testing.T) {
	for _, tc := range []string{"default", "wrong chat", "wrong scenario", "changed identity", "handback", "document changes", "repository send"} {
		t.Run(tc, func(t *testing.T) {
			h, st, c, it := outboundTestHub(t)
			g := messageTestGrant("inbox_reply")
			body := `{"kind":"reply","text":"An example reply."}`
			switch tc {
			case "wrong chat":
				g.Messages.Target = "oc_different_group"
			case "wrong scenario":
				g.Messages.Scenario = "assistant_message"
			case "changed identity":
				_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
			case "handback":
				body = `{"kind":"reply","text":"Please decide.","handback":true}`
			case "document changes":
				// A document/mutating suggestion is not an automatic plain-text chat reply.
				it.Source = "documents"
			case "repository send":
				g = standingRegistryGrant()
				g.Actions, g.Conditions = []string{"send"}, []string{}
			}
			if tc != "default" {
				_ = st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}})
			}
			if _, err := suggestTool(t, h, body); err != nil {
				t.Fatal(err)
			}
			if len(c.got) != 0 || currentSuggestion(it) == nil {
				t.Fatalf("%s bypassed confirmation", tc)
			}
		})
	}
}

func TestOutboundHandedOffSuggestionStaysManual(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking},
		proto.Session{SessionID: "m1", Assistant: true})
	handOff(t, h, it)
	text := "A handed-off reply still needs the owner."
	if _, err := mainSuggest(h, "m1", string(standingJSON(t, map[string]string{
		"item": it.ID, "kind": "reply", "text": text,
	}))); err != nil {
		t.Fatal(err)
	}
	h.inbox.mu.Lock()
	g := currentSuggestion(it)
	waiting := g != nil && g.Conversation != nil && g.Conversation.SessionID == "m1"
	version := it.SuggestSeq
	h.inbox.mu.Unlock()
	if !waiting || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("handed-off reply bypassed confirmation: waiting=%v sends=%+v audit=%+v", waiting, c.got, st.audit)
	}
	body := fmt.Sprintf(`{"version":%d,"action":"confirm"}`, version)
	if code, out := suggestionCall(t, h, it.ID, body); code != 200 {
		t.Fatalf("manual confirmation: %d %v", code, out)
	}
	if len(c.got) != 1 || c.got[0].Text != text || c.identities[0] != "bot" {
		t.Fatalf("manual handed-off reply no longer sends: %+v %v", c.got, c.identities)
	}
}

func TestOutboundAutomaticSendFailsClosedWithoutAudit(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	st.failAudit = true
	_, err := suggestTool(t, h, `{"kind":"reply","text":"Do not send without a ledger."}`)
	var failure *rpc.Error
	if !errors.As(err, &failure) || failure.Code != assistantwire.CodeInboxSendUnrecorded {
		t.Fatalf("audit failure was hidden: %v", err)
	}
	if len(c.got) != 0 {
		t.Fatal("send escaped without durable audit")
	}
	h.inbox.mu.Lock()
	defer h.inbox.mu.Unlock()
	a := suggestionAttempt(it, it.SuggestSeq)
	if a == nil || a.Status != suggestionFailed || a.Code != assistantwire.CodeInboxSendUnrecorded {
		t.Fatalf("audit failure should be recorded as unsent: %+v", a)
	}
}

func TestOutboundAssistantToolUsesGrantAndSendOnce(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Assistant update.","idempotency_key":"example-update-1"}`)
	for attempt := 0; attempt < 2; attempt++ {
		_, err := h.runTool(context.Background(), "server", "s1", "message_send", args)
		if (err != nil) != (attempt > 0) {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	if len(c.got) != 1 || len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("send-once/identity: %+v %v", c.got, c.identities)
	}
}

func TestOutboundToolRejectsTextOverUTF8ByteLimit(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	args := map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": strings.Repeat("界", 5334), "idempotency_key": "oversize",
	}
	_, err := h.toolMessageSend(t.Context(), "server", "s1", standingJSON(t, args))
	if err == nil || !strings.Contains(err.Error(), "16000 bytes") || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("oversize text must fail before audit or transport: %v", err)
	}
}

func TestOutboundToolRejectsRestrictedSpaceEvenWithGrant(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.MachineID = "server" })
	h.f.setSessions("server", proto.Session{SessionID: "health1", MachineID: "server", Assistant: true, Space: SpaceHealth})
	putMessageGrant(t, st, "assistant_message")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Synthetic update.","idempotency_key":"restricted-space"}`)
	_, err := h.runTool(t.Context(), "server", "health1", "message_send", args)
	if err == nil || !strings.Contains(err.Error(), "this conversation cannot send outward messages") || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("restricted space must fail before audit or transport: %v", err)
	}
}

func TestOutboundManualInboxSenderMismatchPreventsTransport(t *testing.T) {
	h, _, c, it := outboundTestHub(t)
	path := "/api/v1/inbox/" + it.ID + "/reply"
	w := serve(h.Service, "POST", path, `{"text":"Synthetic manual reply","expected_sender_identity":"user"}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "outbound_sender_changed") || len(c.got) != 0 {
		t.Fatalf("mismatched sender must fail before transport: %d %s", w.Code, w.Body)
	}
	w = serve(h.Service, "POST", path, `{"text":"Synthetic manual reply","expected_sender_identity":"bot"}`)
	if w.Code != 200 || len(c.got) != 1 || c.identities[0] != "bot" {
		t.Fatalf("matching sender must be passed to transport: %d %s", w.Code, w.Body)
	}
}

func TestOutboundAuditCapsTextWithoutTruncatingTransport(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"short", "An example update.\nAnother line."},
		{"boundary", strings.Repeat("x", 4000)},
		{"long_ascii", strings.Repeat("x", 16000)},
		{"multibyte", strings.Repeat("\u754c", 4001)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			payload := map[string]string{
				"channel": "larkcli", "target": "oc_example_group", "text": tc.text, "idempotency_key": "long-audit",
			}
			if _, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
				t.Fatal(err)
			}
			if len(c.got) != 1 || c.got[0].Text != tc.text {
				t.Fatal("audit truncation changed the transport's full text")
			}
			if len(st.audit) != 1 {
				t.Fatalf("audit rows = %d, want 1", len(st.audit))
			}
			row := st.audit[0]
			runes := []rune(tc.text)
			if !utf8.ValidString(row.Text) || row.Text != string(runes[:min(len(runes), 4000)]) {
				t.Errorf("audit text has %d characters, want the first %d", utf8.RuneCountInString(row.Text), min(len(runes), 4000))
			}
			summary := []rune(oneLine(tc.text))
			if row.Summary != string(summary[:min(len(summary), 300)]) {
				t.Errorf("audit summary has %d characters, want a bounded single-line summary", utf8.RuneCountInString(row.Summary))
			}
		})
	}
}

func TestOutboundInboxDuplicateSettlesSentAndFollowUp(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	ctx := context.Background()
	text := "The example reply was already delivered."
	reply := connector.InboxReply{Thread: it.Connector.Thread, ItemID: it.ID, Last: it.Last, Text: text}
	sendID := "auto-reply:" + namedClientID(it.Source+"\n"+reply.Thread+"\n"+reply.Last+"\nbot")
	// The extension kept the delivered ID, but the assistant lost its audit
	// claim and Inbox bookkeeping before receiving the transport's answer.
	if _, err := h.in.sendOnce(sendID, func() error {
		return c.Reply(connectorwire.WithSendIdentity(ctx, "bot"), reply)
	}); err != nil {
		t.Fatal(err)
	}
	putMessageGrant(t, st, "inbox_reply")
	if _, err := suggestTool(t, h, string(standingJSON(t, map[string]string{"kind": "reply", "text": text}))); err != nil {
		t.Fatalf("delivered duplicate failed confirmation: %v", err)
	}
	if len(c.got) != 1 || len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("duplicate resent or changed identity: sends=%d identities=%v", len(c.got), c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"already_delivered"`) {
		t.Fatalf("duplicate lost its audit outcome: %+v", st.audit)
	}
	h.inbox.mu.Lock()
	if it.Handling.State != HandlingWaiting || it.Agent.SentOf != it.Last || it.Follow == nil ||
		it.Follow.CheckAt.IsZero() || currentSuggestion(it) != nil {
		t.Errorf("delivered duplicate lost sent/waiting state: handling=%+v agent=%+v follow=%+v", it.Handling, it.Agent, it.Follow)
	}
	kinds := chainKinds(it)
	if len(kinds) < 2 || kinds[len(kinds)-2] != ChainSent || kinds[len(kinds)-1] != ChainWaiting {
		t.Errorf("delivered duplicate lost sent/waiting chain: %v", kinds)
	}
	h.inbox.mu.Unlock()
	st.imu.Lock()
	raw := append([]byte(nil), st.rows[it.ID]...)
	st.imu.Unlock()
	var saved InboxItem
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Handling == nil ||
		saved.Handling.State != HandlingWaiting || saved.Agent == nil || saved.Agent.SentOf != it.Last || saved.Follow == nil {
		t.Errorf("delivered duplicate did not persist sent/waiting state: %s / %v", raw, err)
	}
	toldConv(t, h, text)
}

func TestOutboundFailureNeverRetriesOrChangesIdentity(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	c.fail = errors.New("the bot is not in this chat")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Do not retry automatically.","idempotency_key":"failed-one"}`)
	for attempt := 0; attempt < 2; attempt++ {
		_, err := h.runTool(context.Background(), "server", "s1", "message_send", args)
		if err == nil {
			t.Fatal("failed send reported success")
		}
	}
	if len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("retried or changed sender: %v", c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), "failed_or_unknown") {
		t.Fatalf("failed attempt missing: %+v", st.audit)
	}
}

func TestOutboundInboxRewordingCannotRetryAnUncertainSend(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	c.fail = errors.New("delivery outcome unknown")
	for _, text := range []string{"First wording.", "A reworded retry."} {
		h.inbox.mu.Lock()
		it.Agent.State = AgentRunning
		h.inbox.mu.Unlock()
		body, _ := json.Marshal(map[string]string{"kind": "reply", "text": text})
		if _, err := suggestTool(t, h, string(body)); err == nil {
			t.Fatal("uncertain/repeated source-message reply reported success")
		}
	}
	if len(c.identities) != 1 || len(st.audit) != 1 {
		t.Fatalf("rewording caused another attempt: identities=%v audit=%+v", c.identities, st.audit)
	}
}

func TestOutboundPendingAuditNeverTriggersAnotherSend(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	st.failOutcome = true
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Possibly delivered.","idempotency_key":"pending-one"}`)
	for range 2 {
		if _, err := h.runTool(context.Background(), "server", "s1", "message_send", args); err == nil {
			t.Fatal("pending outcome reported as confirmed delivery")
		}
	}
	if len(c.got) != 1 || len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"pending"`) {
		t.Fatalf("pending audit retried or lost: %+v %+v", c.got, st.audit)
	}
}

func TestOutboundTransportDuplicateIsNotANewDelivery(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	payload := map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": "The original message.", "idempotency_key": "surviving-send",
	}
	if _, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
		t.Fatal(err)
	}
	// Reconstruct the assistant without its audit claim; the manager still has
	// the delivered send ID, which must not certify a different attempted text.
	st = &outboundMemoryStore{inboxMemStore: st.inboxMemStore}
	h.setStore(func() Store { return st })
	payload["text"] = "This different text was never sent."
	_, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload))
	var message *i18n.Message
	if !errors.As(err, &message) || message.Key != "assistant-outbound.already_delivered" {
		t.Fatalf("duplicate reported as a fresh successful send: %v", err)
	}
	if len(c.got) != 1 || c.got[0].Text != "The original message." || len(st.audit) != 1 ||
		st.audit[0].Text != payload["text"] || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"already_delivered"`) {
		t.Fatalf("duplicate lost its actual outcome: sends=%+v audit=%+v", c.got, st.audit)
	}
	if _, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err == nil ||
		len(c.got) != 1 || len(st.audit) != 1 {
		t.Fatalf("duplicate attempt was not settled durably: sends=%+v audit=%+v err=%v", c.got, st.audit, err)
	}
}

func TestOutboundOldTransportIsRejectedBeforeSending(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	h.f.inbox = nil
	h.f.answerApp(AppInbox, assistantwire.InboxMessagePolicy, func(json.RawMessage) (any, error) {
		return map[string]bool{}, nil
	})
	sends := 0
	h.f.answerApp(AppInbox, assistantwire.InboxReply, func(json.RawMessage) (any, error) { sends++; return assistantwire.InboxSent{}, nil })
	_, err := h.runTool(context.Background(), "server", "s1", "message_send",
		json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Must not escape to an old transport.","idempotency_key":"old-one"}`))
	if err == nil || sends != 0 || len(st.audit) != 0 {
		t.Fatalf("old transport was used: sends=%d err=%v", sends, err)
	}
}

func TestOutboundSettingsRequireAFullOwnerDevice(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	for _, role := range []string{"answer", "extension"} {
		for _, method := range []string{"GET", "POST"} {
			request := httptest.NewRequest(method, "/api/v1/assistant/outbound-messages", nil)
			request.Header.Set(RoleHeader, role)
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			if response.Code != 403 {
				t.Fatalf("%s %s: %d %s", role, method, response.Code, response.Body)
			}
		}
	}
}

func TestOutboundTransportRechecksTheActualScope(t *testing.T) {
	for _, change := range []string{"recipient", "identity", "revocation", "invalid recipient"} {
		t.Run(change, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			g := messageTestGrant("inbox_reply")
			target := "oc_example_group"
			switch change {
			case "recipient":
				target = "oc_different_group"
			case "identity":
				_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
			case "invalid recipient":
				g.Messages.Target, target = "", "unexpected"
			}
			list := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
			if change == "revocation" {
				list.Authorizations = nil
			}
			_ = st.PutSetting(context.Background(), standingAuthorizationsKey, list)
			ctx := context.WithValue(context.Background(), outboundApprovalKey{}, outboundApproval{
				ID: g.ID, Kind: "standing_authorization", Scenario: "inbox_reply", Identity: "bot",
			})
			_, err := h.connectorReply(ctx, "larkcli", connectorMessage(target, "Do not send outside the checked scope."), "scope-race")
			if err == nil || len(c.identities) != 0 || len(st.audit) != 0 {
				t.Fatalf("changed %s escaped the final scope check: sends=%v audit=%+v err=%v", change, c.identities, st.audit, err)
			}
		})
	}
}

func TestOutboundInboxTransportScansFinalDraft(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	ctx := context.WithValue(t.Context(), outboundApprovalKey{}, outboundApproval{
		ID: "sa_messages", Kind: "standing_authorization", Scenario: "inbox_reply", Identity: "bot", Machine: "server", Session: "s1",
	})
	secret := "ASIA" + strings.Repeat("Q", 16)
	_, err := h.connectorReply(ctx, "larkcli", connectorMessage("oc_example_group", secret), "example")
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != assistantwire.CodeInboxSendDenied || strings.Contains(err.Error(), secret) ||
		len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("final draft escaped the outbound check: err=%v sends=%d audit=%d", err, len(c.got), len(st.audit))
	}
}

func TestOutboundStandingSettingKeepsScopeAndProposalGuard(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	ctx := context.Background()
	grant := messageTestGrant("inbox_reply")
	grant.ID = ""
	change, err := h.setStandingAuthorizations(ctx, standingJSON(t, StandingAuthorizations{
		Authorizations: []StandingAuthorization{grant},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !change.applyChecksProposal {
		t.Fatal("standing settings must keep the original approved revision")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if !strings.HasPrefix(change.card(lang), messageScopeText(lang, *grant.Messages)+"\n\n") {
			t.Fatalf("%s card lost its explicit message scope: %s", lang, change.card(lang))
		}
	}
	if err := st.PutSetting(ctx, standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1, Authorizations: []StandingAuthorization{},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(ctx); !errors.Is(err, errStandingConflict) {
		t.Fatalf("stale scope approval: %v", err)
	}
	list, err := h.standingAuthorizations(ctx)
	if err != nil || list.Revision != 1 || len(list.Authorizations) != 0 {
		t.Fatalf("stale approval changed authorizations: %+v, %v", list, err)
	}
}

func TestOutboundManualMessageNeedsItsOwnPermission(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	c.beforeReply = func() {
		if h.standingMu.TryLock() {
			h.standingMu.Unlock()
			t.Error("manual send allowed an identity change during transport")
		}
	}
	_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
	done := make(chan error, 1)
	go func() {
		_, err := h.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Owner-approved example.","idempotency_key":"manual-one"}`))
		done <- err
	}()
	card, ok := awaitCard(h.Service)
	if !ok || card.ToolName != "message_send" || !strings.Contains(card.Summary, "oc_example_group") || !strings.Contains(card.Summary, "Owner-approved example.") {
		t.Fatalf("missing precise manual card: %+v", card)
	}
	if len(c.got) != 0 {
		t.Fatal("sent before owner approval")
	}
	yes := true
	_, err := h.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("manual send did not finish")
	}
	if len(c.got) != 1 || c.identities[0] != "user" || c.got[0].Thread != "larkcli:chat:oc_example_group" ||
		c.got[0].Text != "Owner-approved example." {
		t.Fatalf("selected sender ignored: %+v %v", c.got, c.identities)
	}
	if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_sent_1" ||
		!strings.Contains(string(st.audit[0].Target), `"identity":"user"`) {
		t.Fatalf("manual approval card did not persist message_ref and identity: %+v", st.audit)
	}
}

func TestOutboundPendingCardRechecksTreePolicy(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	done := make(chan error, 1)
	go func() {
		_, err := h.toolMessageSend(t.Context(), "server", "s1", json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Example update.","idempotency_key":"policy-check"}`))
		done <- err
	}()
	card, ok := awaitCard(h.Service)
	if !ok || card.ToolName != "message_send" {
		t.Fatalf("confirmation card: %+v", card)
	}
	if _, err := h.sessionTreeStore().SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
		MachineID: "server", SessionID: "s1",
	}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := h.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("policy changed during approval: err=%v sends=%d audit=%d", err, len(c.got), len(st.audit))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("message send did not return")
	}
}

func TestOutboundPendingPreparedCardAndAuditWindowRecheckTreePolicy(t *testing.T) {
	t.Run("prepared outbound card rechecks tree policy after approval", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		sent := 0
		h.in.conns = []connector.Connector{&stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:    "bot",
						Label:        "Bot (lark-cli)",
						Identity:     connector.OutboundIdentityBot,
						ChatScope:    connector.OutboundChatScopeGroup,
						ResolvedName: "Example Group",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				sent++
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_should_not_send"}, nil
			},
		}}
		done := make(chan error, 1)
		go func() {
			_, err := h.toolMessageSend(t.Context(), "server", "s1", json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Prepared update.","idempotency_key":"prepared-policy-check"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || card.ToolName != "message_send" {
			t.Fatalf("confirmation card: %+v", card)
		}
		if _, err := h.sessionTreeStore().SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
			MachineID: "server", SessionID: "s1",
		}); err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := h.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || sent != 0 || len(st.audit) != 0 {
				t.Fatalf("prepared card ignored revoked tree policy: err=%v sent=%d audit=%d", err, sent, len(st.audit))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("prepared message send did not return")
		}
	})

	t.Run("policy revoked during audit write still stops transport and releases claim", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		st.onRecordAudit = func() {
			_, _ = h.sessionTreeStore().SessionTreeUpsertRoot(context.Background(), proto.SessionTreeRootRequest{
				MachineID: "server", SessionID: "s1",
			})
		}
		_, err := h.toolMessageSend(t.Context(), "server", "s1", json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Race window update.","idempotency_key":"audit-window-check"}`))
		if err == nil || len(c.got) != 0 {
			t.Fatalf("revocation during audit write still reached transport: err=%v sends=%d", err, len(c.got))
		}
		if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"refused"`) {
			t.Fatalf("audit row not marked refused: %+v", st.audit)
		}
		st.auditMu.Lock()
		claimsLeft := len(st.claims)
		st.auditMu.Unlock()
		if claimsLeft != 0 {
			t.Fatalf("pre-transport refusal left send claim behind: %+v", st.claims)
		}
	})
}

func TestOutboundPendingCardRejectsChangedIdentity(t *testing.T) {
	for _, before := range []string{"bot", "user"} {
		t.Run(before, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := st.PutSetting(ctx, outboundIdentityKey, before); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := h.toolMessageSend(ctx, "server", "s1", json.RawMessage(
					`{"channel":"larkcli","target":"oc_example_group","text":"Only this approved sender.","idempotency_key":"pending-sender"}`))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || !strings.Contains(card.Summary, "Only this approved sender.") ||
				!strings.Contains(card.Summary, "oc_example_group") {
				t.Fatalf("missing bound approval card: %+v", card)
			}
			after := "user"
			if before == after {
				after = "bot"
			}
			change, err := h.setOutboundIdentity(ctx, standingJSON(t, after))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := change.apply(ctx); err != nil {
				t.Fatal(err)
			}
			yes := true
			if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				var message *i18n.Message
				if !errors.As(err, &message) || message.Key != "assistant-outbound.scope_changed" {
					t.Fatalf("stale sender approval was not refused: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stale approval did not settle")
			}
			if len(c.identities) != 0 || len(st.audit) != 0 {
				t.Fatalf("stale approval reached transport: senders=%v audit=%+v", c.identities, st.audit)
			}
		})
	}
}

func TestOutboundQueuedMessageReadsTheNewDefaultAfterIdentityChange(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	st.identityRead = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.standingMu.Lock()
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		_, err := h.runTool(ctx, "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Read the new sender.","idempotency_key":"identity-race"}`))
		done <- err
	}()
	<-started
	readBeforeChange := false
	select {
	case <-st.identityRead:
		readBeforeChange = true
	case <-time.After(100 * time.Millisecond):
	}
	_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
	h.standingMu.Unlock()
	if readBeforeChange {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatal("queued automatic send read the old identity outside the grant/change lock")
	}
	card, ok := awaitCard(h.Service)
	if !ok || len(c.got) != 0 {
		t.Fatal("old bot grant covered the newly selected user identity")
	}
	no := false
	if _, err := h.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &no})}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("declined message reported sent")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("declined identity card did not settle")
	}
}

func TestOutboundRegistryAndLedgerPersistInDatabase(t *testing.T) {
	ctx := context.Background()
	database := taskRecoveryDatabase(t)
	f := newFakeHub().withMachine()
	f.answerApp(AppInbox, assistantwire.InboxMessagePolicy, func(json.RawMessage) (any, error) { return map[string]bool{"sender_identity": true}, nil })
	sends := 0
	f.answerApp(AppInbox, assistantwire.InboxReply, func(raw json.RawMessage) (any, error) {
		if !strings.Contains(string(raw), `"sender_identity":"bot"`) {
			t.Errorf("sender override missing: %s", raw)
		}
		sends++
		return assistantwire.InboxSent{MessageRef: "om_example_durable"}, nil
	})
	s := newServiceOn(t, f, database)
	putMessageGrant(t, s.store(), "assistant_message")
	text := "A durable synthetic example."
	payload := standingJSON(t, map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": text, "idempotency_key": "durable-one",
	})
	if _, err := s.toolMessageSend(ctx, "server", "s1", payload); err != nil {
		t.Fatal(err)
	}
	rows, _, err := database.SentAsUsers(ctx, 0, 10, "larkcli")
	if err != nil || sends != 1 || len(rows) != 1 || rows[0].Text != text || rows[0].MessageRef != "om_example_durable" ||
		!strings.Contains(string(rows[0].LetThrough), "sa_messages") ||
		!strings.Contains(string(rows[0].LetThrough), `"outcome": "sent"`) {
		t.Fatalf("durable ledger: %+v sends=%d err=%v", rows, sends, err)
	}
	restarted := newServiceOn(t, f, database)
	if _, err := restarted.toolMessageSend(ctx, "server", "s1", payload); err == nil || sends != 1 {
		t.Fatalf("reconstruction resent a delivered intent: sends=%d err=%v", sends, err)
	}
	if g, err := restarted.messageGrant(ctx, "larkcli", "oc_example_group", "assistant_message", "bot"); err != nil || g == nil {
		t.Fatalf("restart lost grant: %+v %v", g, err)
	}
	if response := serve(restarted, "DELETE", "/api/v1/assistant/standing-authorizations/sa_messages", ""); response.Code != 200 {
		t.Fatal(response.Body)
	}
	if g, err := s.messageGrant(ctx, "larkcli", "oc_example_group", "assistant_message", "bot"); err != nil || g != nil {
		t.Fatalf("revoked grant cached: %+v %v", g, err)
	}
}

func TestOutboundCapturesMessageRefOnlyOnConfirmedDelivery(t *testing.T) {
	t.Run("assistant_message records message_ref", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_example_tool_msg"
		putMessageGrant(t, st, "assistant_message")
		payload := standingJSON(t, map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Tool update.", "idempotency_key": "ref-tool-1",
		})
		if _, err := h.toolMessageSend(context.Background(), "server", "s1", payload); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_tool_msg" {
			t.Fatalf("audit row = %+v, want MessageRef om_example_tool_msg", st.audit)
		}
	})

	t.Run("auto inbox reply records message_ref", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		h.inbox.handing.Lock()
		t.Cleanup(h.inbox.handing.Unlock)
		c.nextRef = "om_example_inbox_reply"
		putMessageGrant(t, st, "inbox_reply")
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Auto reply."}`); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_inbox_reply" {
			t.Fatalf("audit row = %+v, want MessageRef om_example_inbox_reply", st.audit)
		}
	})

	t.Run("failed send leaves message_ref empty", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_should_not_persist"
		c.fail = errors.New("send refused")
		putMessageGrant(t, st, "assistant_message")
		payload := standingJSON(t, map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Will fail.", "idempotency_key": "ref-fail-1",
		})
		if _, err := h.toolMessageSend(context.Background(), "server", "s1", payload); err == nil {
			t.Fatal("expected send failure")
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "" {
			t.Fatalf("failed send persisted ref: %+v", st.audit)
		}
	})

	t.Run("already_delivered duplicate leaves message_ref empty", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_first_send"
		putMessageGrant(t, st, "assistant_message")
		payload := map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Original.", "idempotency_key": "ref-dup-1",
		}
		if _, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_first_send" {
			t.Fatalf("first audit row = %+v", st.audit)
		}
		st2 := &outboundMemoryStore{inboxMemStore: st.inboxMemStore}
		h.setStore(func() Store { return st2 })
		if _, err := h.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err == nil {
			t.Fatal("expected already_delivered error")
		}
		if len(st2.audit) != 1 || st2.audit[0].MessageRef != "" || !strings.Contains(string(st2.audit[0].LetThrough), `"outcome":"already_delivered"`) {
			t.Fatalf("duplicate audit row = %+v", st2.audit)
		}
	})
}

type outboundRuleStore struct {
	*outboundMemoryStore
	evMu   sync.Mutex
	events []db.WorkEvent
}

func (st *outboundRuleStore) PutSessionWork(context.Context, db.SessionWork) error { return nil }
func (st *outboundRuleStore) SessionWorks(context.Context, time.Time) ([]db.SessionWork, error) {
	return nil, nil
}
func (st *outboundRuleStore) PruneSessionWork(context.Context, time.Time) error { return nil }
func (st *outboundRuleStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	st.evMu.Lock()
	st.events = append(st.events, e)
	st.evMu.Unlock()
	return nil
}
func (st *outboundRuleStore) WorkEvents(_ context.Context, since time.Time) ([]db.WorkEvent, error) {
	st.evMu.Lock()
	defer st.evMu.Unlock()
	var out []db.WorkEvent
	for _, e := range st.events {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}
func (st *outboundRuleStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	st.evMu.Lock()
	defer st.evMu.Unlock()
	var out []db.WorkEvent
	for _, e := range st.events {
		if !e.At.Before(since) && !e.At.After(until) {
			for _, k := range kinds {
				if e.Kind == k {
					out = append(out, e)
					break
				}
			}
		}
	}
	return out, nil
}
func (st *outboundRuleStore) TodoDecisionsSince(context.Context, time.Time) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (st *outboundRuleStore) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func TestOutboundMessageSendLearnsBotStandingRuleAndBlocksUserIdentity(t *testing.T) {
	t.Run("three bot approvals attach suggestion and Always automates future sends", func(t *testing.T) {
		h, baseStore, transport, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.setStore(func() Store { return st })
		const target = "oc_example_eng_group"
		ctx := context.Background()

		approveSend := func(key string) proto.Interaction {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Routine status update.", "idempotency_key": key,
				}))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing message_send card for %s", key)
			}
			allow := true
			if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("send %s failed: %v", key, err)
			}
			return card
		}

		for i := 1; i <= 3; i++ {
			card := approveSend(fmt.Sprintf("bot-learn-%d", i))
			if card.Suggestion != nil {
				t.Fatalf("card %d carried premature suggestion: %+v", i, card.Suggestion)
			}
		}

		// Fourth send card carries the standing-authorization rule suggestion.
		fourthDone := make(chan error, 1)
		go func() {
			_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
				"channel": "larkcli", "target": target, "text": "Fourth update.", "idempotency_key": "bot-learn-4",
			}))
			fourthDone <- err
		}()
		fourthCard, ok := awaitCard(h.Service)
		if !ok || fourthCard.Suggestion == nil || fourthCard.Suggestion.Kind != ruleKindStanding ||
			fourthCard.Suggestion.Scope.Directory != target || fourthCard.Suggestion.Scope.Action != "send" {
			t.Fatalf("fourth card missing expected bot send suggestion: ok=%v card=%+v", ok, fourthCard)
		}
		if w := ruleRequest(h.Service, roleFull, "/api/v1/assistant/rule-suggestions/"+fourthCard.Suggestion.ID+"/always"); w.Code != 200 {
			t.Fatalf("always failed: %d %s", w.Code, w.Body)
		}
		allow := true
		if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: fourthCard.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
			t.Fatal(err)
		}
		if err := <-fourthDone; err != nil {
			t.Fatalf("fourth send failed: %v", err)
		}

		// Fifth send succeeds automatically without popping a card.
		beforeSends := len(transport.got)
		if _, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
			"channel": "larkcli", "target": target, "text": "Fifth automatic update.", "idempotency_key": "bot-learn-5",
		})); err != nil {
			t.Fatalf("fifth send should succeed automatically via learned rule: %v", err)
		}
		if len(transport.got) != beforeSends+1 {
			t.Fatalf("sends = %d, want %d", len(transport.got), beforeSends+1)
		}
	})

	t.Run("user identity sends never record or suggest a standing rule", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.setStore(func() Store { return st })
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		const target = "oc_example_user_group"
		ctx := context.Background()

		for i := 1; i <= 4; i++ {
			done := make(chan error, 1)
			go func(idx int) {
				_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Personal identity message.", "idempotency_key": fmt.Sprintf("user-send-%d", idx),
				}))
				done <- err
			}(i)
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card on user send %d", i)
			}
			if card.Suggestion != nil {
				t.Fatalf("user-identity send %d must NEVER carry a rule suggestion: %+v", i, card.Suggestion)
			}
			allow := true
			if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("user send %d failed: %v", i, err)
			}
		}
		st.evMu.Lock()
		msgRuleEvents := 0
		for _, ev := range st.events {
			if ev.Kind == ruleMessageSendEvent {
				msgRuleEvents++
			}
		}
		st.evMu.Unlock()
		if msgRuleEvents != 0 {
			t.Fatalf("user-identity sends recorded %d %s events, want 0", msgRuleEvents, ruleMessageSendEvent)
		}
		if cands, err := h.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
			t.Fatalf("user-identity sends earned rule candidates: %+v err=%v", cands, err)
		}
	})

	t.Run("explicit owner decline resets consecutive bot approval streak", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.setStore(func() Store { return st })
		const target = "oc_example_reset_group"
		ctx := context.Background()

		sendDecision := func(key string, allow bool) proto.Interaction {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Routine check.", "idempotency_key": key,
				}))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card for %s", key)
			}
			if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if allow && err != nil {
				t.Fatalf("allowed send %s failed: %v", key, err)
			}
			if !allow && err == nil {
				t.Fatalf("declined send %s succeeded", key)
			}
			return card
		}

		sendDecision("reset-1", true)
		sendDecision("reset-2", true)
		sendDecision("reset-3-decline", false)
		sendDecision("reset-4", true)
		if card := sendDecision("reset-5", true); card.Suggestion != nil {
			t.Fatalf("decline did not reset streak before 5th card: %+v", card.Suggestion)
		}
		if card := sendDecision("reset-6", true); card.Suggestion != nil {
			t.Fatalf("streak should only reach 3 after 6th approval, got premature suggestion: %+v", card.Suggestion)
		}
		// Now 3 consecutive approvals (reset-4, reset-5, reset-6) have occurred -> 7th card gets suggestion.
		if card := sendDecision("reset-7", true); card.Suggestion == nil || card.Suggestion.Scope.Directory != target {
			t.Fatalf("7th card after 3 post-decline approvals missing suggestion: %+v", card.Suggestion)
		}
	})

	t.Run("edited sends never increment 3x auto-send streak", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.setStore(func() Store { return st })
		const target = "oc_example_edited_group"
		ctx := context.Background()

		for i := 1; i <= 4; i++ {
			done := make(chan error, 1)
			go func(idx int) {
				_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Original draft text.", "idempotency_key": fmt.Sprintf("edited-%d", idx),
				}))
				done <- err
			}(i)
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card on edited send %d", i)
			}
			if card.Suggestion != nil {
				t.Fatalf("edited sends must never trigger a rule suggestion on card %d: %+v", i, card.Suggestion)
			}
			allow := true
			if _, err := h.Action(ctx, Action{
				Op: "answer", InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{Allow: &allow, EditedText: fmt.Sprintf("Owner edited text %d.", i)}),
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("edited send %d failed: %v", i, err)
			}
		}
		st.evMu.Lock()
		msgRuleEvents := 0
		for _, ev := range st.events {
			if ev.Kind == ruleMessageSendEvent {
				msgRuleEvents++
			}
		}
		st.evMu.Unlock()
		if msgRuleEvents != 0 {
			t.Fatalf("edited sends recorded %d %s events, want 0", msgRuleEvents, ruleMessageSendEvent)
		}
		if cands, err := h.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
			t.Fatalf("edited sends earned rule candidates: %+v err=%v", cands, err)
		}
	})

	t.Run("non-group ChatScope DMs and unknown scopes never record or suggest group rules", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			scope       connector.OutboundChatScope
			wantSuggest bool
		}{
			{name: "bot_dm excluded", scope: connector.OutboundChatScopeBotDM, wantSuggest: false},
			{name: "owner_dm excluded", scope: connector.OutboundChatScopeOwnerDM, wantSuggest: false},
			{name: "unknown scope excluded", scope: connector.OutboundChatScopeUnknown, wantSuggest: false},
			{name: "group scope eligible", scope: connector.OutboundChatScopeGroup, wantSuggest: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, baseStore, _, _ := outboundTestHub(t)
				st := &outboundRuleStore{outboundMemoryStore: baseStore}
				h.setStore(func() Store { return st })
				target := "oc_example_scope_" + string(tc.scope)
				botConn := &stubSenderConnector{
					id: "larkcli", name: "Lark via lark-cli",
					prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
						return connector.OutboundPrepareResult{
							Supported: true,
							Options: []connector.OutboundOption{{
								OptionKey:    "bot",
								Label:        "Bot (lark-cli)",
								Identity:     connector.OutboundIdentityBot,
								ChatScope:    tc.scope,
								ResolvedName: "Scoped Chat",
							}},
						}, nil
					},
					sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
						return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_scope_1"}, nil
					},
				}
				h.in.conns = []connector.Connector{botConn}
				ctx := context.Background()

				var fourthCard proto.Interaction
				for i := 1; i <= 4; i++ {
					done := make(chan error, 1)
					go func(idx int) {
						_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
							"channel": "larkcli", "target": target, "text": "Scoped status update.", "idempotency_key": fmt.Sprintf("scope-%s-%d", tc.scope, idx),
						}))
						done <- err
					}(i)
					card, ok := awaitCard(h.Service)
					if !ok || card.ToolName != "message_send" {
						t.Fatalf("missing card %d for scope %s", i, tc.scope)
					}
					if i == 4 {
						fourthCard = card
					}
					allow := true
					if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
						t.Fatal(err)
					}
					if err := <-done; err != nil {
						t.Fatalf("send %d for scope %s failed: %v", i, tc.scope, err)
					}
				}
				if tc.wantSuggest {
					if fourthCard.Suggestion == nil || fourthCard.Suggestion.Scope.Directory != target {
						t.Fatalf("group scope should attach suggestion on 4th card, got %+v", fourthCard.Suggestion)
					}
				} else {
					if fourthCard.Suggestion != nil {
						t.Fatalf("non-group scope %s must never attach group suggestion: %+v", tc.scope, fourthCard.Suggestion)
					}
					if cands, err := h.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
						t.Fatalf("non-group scope %s earned rule candidates: %+v err=%v", tc.scope, cands, err)
					}
				}
			})
		}
	})

	t.Run("declining a user-identity larkcli card resets pending bot streak for that chat", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.setStore(func() Store { return st })
		const target = "oc_example_user_decline_reset"
		ctx := context.Background()

		sendDecision := func(key string, allow bool) proto.Interaction {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := h.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Routine check.", "idempotency_key": key,
				}))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card for %s", key)
			}
			if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if allow && err != nil {
				t.Fatalf("allowed send %s failed: %v", key, err)
			}
			if !allow && err == nil {
				t.Fatalf("declined send %s succeeded", key)
			}
			return card
		}

		// Two bot approvals build streak to 2.
		sendDecision("udr-1", true)
		sendDecision("udr-2", true)
		// Owner switches to personal user identity and declines a send to the same chat.
		if err := st.PutSetting(ctx, outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		sendDecision("udr-3-user-decline", false)
		// Switch back to bot: streak must be reset to 0, so the next 2 bot approvals do NOT trigger suggestion.
		if err := st.PutSetting(ctx, outboundIdentityKey, "bot"); err != nil {
			t.Fatal(err)
		}
		if card := sendDecision("udr-4-bot", true); card.Suggestion != nil {
			t.Fatalf("user-identity decline failed to reset bot streak (4th card): %+v", card.Suggestion)
		}
		if card := sendDecision("udr-5-bot", true); card.Suggestion != nil {
			t.Fatalf("user-identity decline failed to reset bot streak (5th card): %+v", card.Suggestion)
		}
		if card := sendDecision("udr-6-bot", true); card.Suggestion != nil {
			t.Fatalf("streak should only reach 3 after 6th approval, got premature suggestion: %+v", card.Suggestion)
		}
		if card := sendDecision("udr-7-bot", true); card.Suggestion == nil || card.Suggestion.Scope.Directory != target {
			t.Fatalf("7th card after 3 post-decline bot approvals missing suggestion: %+v", card.Suggestion)
		}
	})
}

func communicationFixture(t *testing.T) (*inboxHub, *outboundMemoryStore, *stubSenderConnector, StandingAuthorization) {
	t.Helper()
	h, st, _, _ := outboundTestHub(t)
	now := time.Now().UTC().Add(-time.Minute)
	g := StandingAuthorization{ID: "sa_agent", Actions: []string{"send"}, Conditions: []string{}, Quote: "Allow this Agent to discuss the example task with this recipient for one hour.", Source: "owner conversation", GrantedAt: now, Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Identity: "user", Scenario: "assistant_message", Delegation: &agentCommunicationScope{MachineID: "server", SessionID: "s1", Recipients: []string{"oc_example_dm"}, Topic: "Example task status", ExpiresAt: now.Add(time.Hour)}}}
	if err := st.PutSetting(t.Context(), agentCommunicationKey, true); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}); err != nil {
		t.Fatal(err)
	}
	c := &stubSenderConnector{id: "larkcli", name: "Example messaging", prepareFn: func(_ context.Context, r connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
		return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{OptionKey: "user", Label: "Owner", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeOwnerDM, ResolvedTarget: r.Target}}}, nil
	}}
	h.in.conns = []connector.Connector{c}
	return h, st, c, g
}

func communicationSend(t *testing.T, h *inboxHub, target, key string) (string, error) {
	t.Helper()
	result := h.Service.mcpCall(t.Context(), "server", "s1", "agent_communication", standingJSON(t, map[string]any{"action": "send", "authorization_id": "sa_agent", "target": target, "text": "Example task update.", "idempotency_key": key}), false)
	var text string
	for _, c := range result.Content {
		text += c.Text
	}
	if result.IsError {
		return "", errors.New(text)
	}
	return text, nil
}

func TestAgentCommunicationOwnerDMWithoutPerMessageApprovalAndAudit(t *testing.T) {
	h, st, c, _ := communicationFixture(t)
	for _, key := range []string{"first", "second"} {
		out, err := communicationSend(t, h, "oc_example_dm", key)
		if err != nil || !strings.Contains(out, `"sent":true`) {
			t.Fatalf("out=%s err=%v", out, err)
		}
	}
	if len(c.sentList()) != 2 || len(st.audit) != 2 || len(h.Service.pendingInteractions()) != 0 {
		t.Fatalf("sent=%d audit=%d cards=%d", len(c.sentList()), len(st.audit), len(h.Service.pendingInteractions()))
	}
	for _, row := range st.audit {
		var through, origin, target map[string]string
		_ = json.Unmarshal(row.LetThrough, &through)
		_ = json.Unmarshal(row.Origin, &origin)
		_ = json.Unmarshal(row.Target, &target)
		if through["authorization_id"] != "sa_agent" || through["kind"] != "agent_communication" || origin["session_id"] != "s1" || target["chat"] != "oc_example_dm" || target["identity"] != "user" || !strings.Contains(row.Text, "Example task update.") {
			t.Fatalf("incomplete audit: %+v", row)
		}
	}
}

func TestAgentCommunicationRejectsOutsideRecipient(t *testing.T) {
	h, _, c, _ := communicationFixture(t)
	_, err := communicationSend(t, h, "oc_other_dm", "outside")
	if err == nil || !strings.Contains(err.Error(), "recipient") || len(c.sentList()) != 0 {
		t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
	}
}

func TestAgentCommunicationDiscoveryRequiresLiveGrant(t *testing.T) {
	h, st, _, grant := communicationFixture(t)
	visible := func(session string) bool {
		return slices.ContainsFunc(h.Service.sessionMCPTools(t.Context(), "server", session, false, false), func(tool proto.Tool) bool {
			return tool.Name == assistantwire.AgentCommunicationTool
		})
	}
	if !visible("s1") || visible("other") {
		t.Fatal("communication tool did not follow the exact session binding")
	}
	grant.Messages.Delegation.TodoID = "detached"
	if err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{grant}}); err != nil {
		t.Fatal(err)
	}
	if visible("s1") {
		t.Fatal("detached Agent still sees the communication tool")
	}
}

func TestAgentCommunicationRejectsInboxParent(t *testing.T) {
	h, store, _, grant := communicationFixture(t)
	grant.Messages.Delegation.SessionID = "s1@child"
	if err := store.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{grant}}); err != nil {
		t.Fatal(err)
	}
	h.Service.originSet(t.Context(), "server", "s1", OriginInbox, "item", "")
	if h.Service.hasCommunicationGrant(t.Context(), "server", "s1@child") {
		t.Fatal("an Inbox child inherited a communication grant")
	}
}

func TestAgentCommunicationRejectsRawMentions(t *testing.T) {
	hub, store, sender, _ := communicationFixture(t)
	for index, text := range []string{
		`<at user_id='all'>Everyone</at>`,
		`<at   user_id="all">Everyone</at>`,
		"`<at user_id=\"all\">Everyone</at>`",
		"```\n<at user_id=\"all\">Everyone</at>\n```",
		`<AT user_id="ou_example">User</AT>`,
		"<at\vuser_id='all'>Everyone</at>",
		"<at\fuser_id='all'>Everyone</at>",
		"<at\u0085user_id='all'>Everyone</at>",
		"<at\u00a0user_id='all'>Everyone</at>",
		"<at\u3000user_id='all'>Everyone</at>",
	} {
		if !inboxRawAtTagRe.MatchString(strings.SplitN(text, ">", 2)[0] + ">") {
			t.Fatalf("missed opening tag in %q", text)
		}
		_, err := hub.Service.toolAgentCommunication(t.Context(), "server", "s1", standingJSON(t, map[string]any{
			"action": "send", "authorization_id": "sa_agent", "target": "oc_example_dm",
			"text": text, "idempotency_key": fmt.Sprintf("raw-%d", index),
		}))
		if err == nil || !strings.Contains(err.Error(), "structured mentions") || len(sender.sentList()) != 0 || len(store.audit) != 0 {
			t.Fatalf("raw mention %q reached delivery or failed for another reason: %v", text, err)
		}
	}
}

func TestAgentCommunicationRejectsInboxTreeAncestor(t *testing.T) {
	for _, runtimeHandle := range []bool{false, true} {
		t.Run(fmt.Sprint(runtimeHandle), func(t *testing.T) {
			hub, _, sender, _ := communicationFixture(t)
			ctx := t.Context()
			tree := hub.Service.sessionTreeStore()
			if _, err := tree.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
				MachineID: "server", SessionID: "root",
				Policy: &proto.SessionTreePolicy{MaxDepth: 3, MaxActiveChildren: 4, MaxTreeActive: 8, AllowWrite: true, AllowOutbound: true},
			}); err != nil {
				t.Fatal(err)
			}
			childID := "s1"
			if runtimeHandle {
				childID = "child"
			}
			parent := "root"
			for _, id := range []string{"lead", childID} {
				child, err := tree.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
					ParentMachineID: "server", ParentSessionID: parent, SessionID: id,
					Policy: &proto.SessionTreePolicy{AllowOutbound: true},
				})
				if err != nil {
					t.Fatal(err)
				}
				if id == childID && runtimeHandle {
					handle := "s1"
					if _, err := tree.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
						Machine: "server", Session: childID, ResumeHandle: &handle,
					}, child.UpdatedAt); err != nil {
						t.Fatal(err)
					}
				}
				parent = id
			}
			if !hub.Service.hasCommunicationGrant(ctx, "server", "s1") {
				t.Fatal("valid tree grant unavailable before Inbox origin")
			}
			hub.Service.originSet(ctx, "server", "root", OriginInbox, "item", "")
			if hub.Service.hasCommunicationGrant(ctx, "server", "s1") {
				t.Fatal("Inbox descendant retained its grant")
			}
			if _, err := communicationSend(t, hub, "oc_example_dm", "tree"); err == nil || len(sender.sentList()) != 0 {
				t.Fatalf("Inbox descendant sent a message: %v", err)
			}
		})
	}
}

func TestAgentCommunicationRejectsExpired(t *testing.T) {
	h, st, c, g := communicationFixture(t)
	g.Messages.Delegation.ExpiresAt = time.Now().Add(-time.Second)
	_ = st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}})
	_, err := communicationSend(t, h, "oc_example_dm", "expired")
	if err == nil || !strings.Contains(err.Error(), "expired") || len(c.sentList()) != 0 {
		t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
	}
}

func TestAgentCommunicationRejectsRevoked(t *testing.T) {
	h, st, c, _ := communicationFixture(t)
	if _, err := communicationSend(t, h, "oc_example_dm", "before-revoke"); err != nil {
		t.Fatal(err)
	}
	h.Service.standingMu.Lock()
	err := h.Service.saveStandingAuthorizations(t.Context(), 1, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{}})
	h.Service.standingMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	_, err = communicationSend(t, h, "oc_example_dm", "after-revoke")
	if err == nil || !strings.Contains(err.Error(), "revoked") || len(c.sentList()) != 1 {
		t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
	}
	if len(st.audit) != 1 {
		t.Fatalf("audit=%d", len(st.audit))
	}
}

func TestAgentCommunicationDefaultOffAndCallerIsolation(t *testing.T) {
	h, st, c, _ := communicationFixture(t)
	if _, err := st.TakeSetting(t.Context(), agentCommunicationKey, new(bool)); err != nil {
		t.Fatal(err)
	}
	if enabled, err := h.Service.agentCommunicationEnabled(t.Context()); err != nil || enabled {
		t.Fatalf("default=%v err=%v", enabled, err)
	}
	if _, err := communicationSend(t, h, "oc_example_dm", "disabled"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("err=%v", err)
	}
	_ = st.PutSetting(t.Context(), agentCommunicationKey, true)
	_, err := h.Service.toolAgentCommunication(t.Context(), "server", "other", standingJSON(t, map[string]any{"action": "send", "authorization_id": "sa_agent", "target": "oc_example_dm", "text": "Example update.", "idempotency_key": "other"}))
	if err == nil || !strings.Contains(err.Error(), "another Agent") || len(c.sentList()) != 0 {
		t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
	}
}

func TestAgentCommunicationAuditFailureAndGroupDefaultDeny(t *testing.T) {
	t.Run("audit", func(t *testing.T) {
		h, st, c, _ := communicationFixture(t)
		st.failAudit = true
		if _, err := communicationSend(t, h, "oc_example_dm", "audit"); err == nil || len(c.sentList()) != 0 {
			t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
		}
	})
	t.Run("group", func(t *testing.T) {
		h, _, c, _ := communicationFixture(t)
		c.prepareFn = func(_ context.Context, r connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{OptionKey: "user", Label: "Owner", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: r.Target}}}, nil
		}
		if _, err := communicationSend(t, h, "oc_example_dm", "group"); err == nil || len(c.sentList()) != 0 {
			t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
		}
	})
}

func TestAgentCommunicationSwitchRequiresOwnerAndPersistsBoolean(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _ := newTaskServiceOn(t, database)
	if enabled, err := s.agentCommunicationEnabled(t.Context()); err != nil || enabled {
		t.Fatalf("default=%v err=%v", enabled, err)
	}
	card := postOutboundSettingsCard(t, s, `{"agent_communication":true}`)
	if w := answerOutboundSettingsCard(s, card.ID, false, `{"allow":true}`); w.Code != 403 {
		t.Fatalf("non-owner=%d %s", w.Code, w.Body)
	}
	if enabled, _ := s.agentCommunicationEnabled(t.Context()); enabled {
		t.Fatal("enabled before owner confirmation")
	}
	if w := answerOutboundSettingsCard(s, card.ID, true, `{"allow":true}`); w.Code != 200 {
		t.Fatalf("owner=%d %s", w.Code, w.Body)
	}
	if enabled, err := s.agentCommunicationEnabled(t.Context()); err != nil || !enabled {
		t.Fatalf("enabled=%v err=%v", enabled, err)
	}
	card = postOutboundSettingsCard(t, s, `{"agent_communication":false}`)
	if w := answerOutboundSettingsCard(s, card.ID, true, `{"allow":true}`); w.Code != 200 {
		t.Fatalf("disable=%d %s", w.Code, w.Body)
	}
	if enabled, err := s.agentCommunicationEnabled(t.Context()); err != nil || enabled {
		t.Fatalf("disabled=%v err=%v", enabled, err)
	}
}

func TestAgentCommunicationUnchangedSwitchNeedsNoApproval(t *testing.T) {
	h, st, _, _ := communicationFixture(t)
	for _, value := range []bool{true, false} {
		if err := st.PutSetting(t.Context(), agentCommunicationKey, value); err != nil {
			t.Fatal(err)
		}
		change, err := h.Service.setAgentCommunication(t.Context(), standingJSON(t, value))
		if err != nil || change == nil || change.apply != nil {
			t.Fatalf("unchanged=%v change=%+v err=%v", value, change, err)
		}
	}
	change, err := h.Service.setAgentCommunication(t.Context(), standingJSON(t, true))
	if err != nil || change == nil || change.apply == nil {
		t.Fatalf("changed switch must still require approval: %+v %v", change, err)
	}
}

func TestAgentCommunicationTaskCompletionAndEveryoneDeny(t *testing.T) {
	t.Run("task", func(t *testing.T) {
		h, st, c, g := communicationFixture(t)
		h.Service.todos.loaded = true
		done := time.Now()
		h.Service.todos.mu.Lock()
		if h.Service.todos.todos == nil {
			h.Service.todos.todos = map[string]*Todo{}
		}
		if h.Service.todos.activeBySession == nil {
			h.Service.todos.activeBySession = map[[2]string]string{}
		}
		h.Service.todos.todos["todo_example"] = &Todo{ID: "todo_example"}
		h.Service.todos.activeBySession[[2]string{"server", "s1"}] = "todo_example"
		h.Service.todos.mu.Unlock()
		g.Messages.Delegation.TodoID = "todo_example"
		_ = st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}})
		if _, err := communicationSend(t, h, "oc_example_dm", "task-active"); err != nil || len(c.sentList()) != 1 {
			t.Fatalf("active task: err=%v sent=%d", err, len(c.sentList()))
		}
		h.Service.todos.mu.Lock()
		h.Service.todos.todos["todo_example"].DoneAt = &done
		h.Service.todos.mu.Unlock()
		if _, err := communicationSend(t, h, "oc_example_dm", "task-ended"); err == nil || !strings.Contains(err.Error(), "ended") || len(c.sentList()) != 1 {
			t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
		}
	})
	t.Run("detached", func(t *testing.T) {
		h, st, c, g := communicationFixture(t)
		h.Service.todos.loaded = true
		h.Service.todos.mu.Lock()
		if h.Service.todos.todos == nil {
			h.Service.todos.todos = map[string]*Todo{}
		}
		if h.Service.todos.activeBySession == nil {
			h.Service.todos.activeBySession = map[[2]string]string{}
		}
		h.Service.todos.todos["todo_example"] = &Todo{ID: "todo_example"}
		h.Service.todos.todos["todo_other"] = &Todo{ID: "todo_other"}
		h.Service.todos.activeBySession[[2]string{"server", "s1"}] = "todo_other"
		h.Service.todos.mu.Unlock()
		g.Messages.Delegation.TodoID = "todo_example"
		_ = st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}})
		if _, err := communicationSend(t, h, "oc_example_dm", "task-detached"); err == nil || !strings.Contains(err.Error(), "no longer attached") || len(c.sentList()) != 0 {
			t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
		}
	})
	t.Run("everyone", func(t *testing.T) {
		h, _, c, _ := communicationFixture(t)
		_, err := h.Service.toolAgentCommunication(t.Context(), "server", "s1", standingJSON(t, map[string]any{"action": "send", "authorization_id": "sa_agent", "target": "oc_example_dm", "text": "@Everyone Example update.", "mentions": []map[string]string{{"user_id": "all", "name": "Everyone"}}, "idempotency_key": "everyone"}))
		if err == nil || len(c.sentList()) != 0 {
			t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
		}
	})
}

func TestAgentCommunicationReadOnlyNewMessagesAndRechecksRevocation(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(map[bool]string{false: "new-only", true: "revoked-during-read"}[revoke], func(t *testing.T) {
			h, st, _, g := communicationFixture(t)
			h.f.mu.Lock()
			h.f.inbox = nil
			h.f.mu.Unlock()
			h.f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) { return assistantwire.InboxConfig{}, nil })
			h.f.answerApp(AppInbox, assistantwire.InboxThreadPage, func(json.RawMessage) (any, error) {
				if revoke {
					_ = st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{}})
				}
				return connectorwire.ThreadPage{Chat: connectorwire.ThreadChat{ID: "oc_example_dm", Kind: "dm", Name: "Private chat", Body: "side-panel secret", URL: "https://chat.example/private"}, Before: "older-cursor", Messages: []connectorwire.ThreadMessage{
					{ID: "old", Text: "Old text", At: g.GrantedAt.Add(-time.Second)},
					{ID: "new", Text: "New reply", At: g.GrantedAt.Add(time.Second), ReplyTo: &connectorwire.ThreadQuote{ID: "old", From: "owner", Text: "Old text"}},
				}}, nil
			})
			out, err := h.Service.toolAgentCommunication(t.Context(), "server", "s1", standingJSON(t, map[string]any{"action": "read", "authorization_id": "sa_agent", "target": "oc_example_dm"}))
			if revoke {
				if err == nil || !strings.Contains(err.Error(), "revoked") {
					t.Fatalf("out=%s err=%v", out, err)
				}
				return
			}
			if err != nil || strings.Contains(out, "Old text") || strings.Contains(out, "older-cursor") || strings.Contains(out, "side-panel secret") || strings.Contains(out, "Private chat") || !strings.Contains(out, "New reply") {
				t.Fatalf("out=%s err=%v", out, err)
			}
		})
	}
}

func TestAgentCommunicationFinalCheckAfterPrepare(t *testing.T) {
	h, st, c, _ := communicationFixture(t)
	original := c.prepareFn
	c.prepareFn = func(ctx context.Context, r connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
		out, err := original(ctx, r)
		_ = st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{}})
		return out, err
	}
	if _, err := communicationSend(t, h, "oc_example_dm", "revoked-in-prepare"); err == nil || !strings.Contains(err.Error(), "revoked") || len(c.sentList()) != 0 {
		t.Fatalf("err=%v sent=%d", err, len(c.sentList()))
	}
}

func TestAgentCommunicationCannotIssueItsOwnGrant(t *testing.T) {
	h, _, _, _ := communicationFixture(t)
	for _, key := range []string{standingAuthorizationsKey, agentCommunicationKey} {
		if err := h.Service.checkPersonaSettingLocation(t.Context(), ToolCall{MachineID: "server", SessionID: "s1"}, personaSettingsInput{Key: key, Action: "set"}); err == nil {
			t.Fatalf("Agent may set %s", key)
		}
	}
	if slices.ContainsFunc(h.Service.sessionMCPTools(t.Context(), "server", "s1", true, false), func(tool proto.Tool) bool { return tool.Name == "agent_communication" }) {
		t.Fatal("Assistant discovery exposed a coding-Agent-only tool")
	}
	res := h.Service.mcpCall(t.Context(), "server", "s1", "agent_communication", standingJSON(t, map[string]any{"action": "list"}), true)
	if !res.IsError || !strings.Contains(resultText(res), "coding Agent sessions") {
		t.Fatalf("Assistant direct call result=%+v", res)
	}
}

type communicationAuditBoundaryStore struct {
	*outboundMemoryStore
	afterRecord func() error
}

func (st *communicationAuditBoundaryStore) RecordSentAsUser(ctx context.Context, row db.SentAsUser) (int64, error) {
	id, err := st.outboundMemoryStore.RecordSentAsUser(ctx, row)
	if err == nil {
		err = st.afterRecord()
	}
	return id, err
}

func TestAgentCommunicationRechecksAfterAudit(t *testing.T) {
	for _, change := range []string{"expired", "revoked", "disabled"} {
		t.Run(change, func(t *testing.T) {
			h, st, c, g := communicationFixture(t)
			boundary := &communicationAuditBoundaryStore{outboundMemoryStore: st, afterRecord: func() error {
				switch change {
				case "expired":
					g.Messages.Delegation.ExpiresAt = time.Now().Add(-time.Second)
					return st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}})
				case "revoked":
					return st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{}})
				default:
					return st.PutSetting(t.Context(), agentCommunicationKey, false)
				}
			}}
			h.Service.setStore(func() Store { return boundary })
			_, err := communicationSend(t, h, "oc_example_dm", "audit-boundary-"+change)
			if err == nil || !strings.Contains(err.Error(), change) || len(c.sentList()) != 0 {
				t.Fatalf("authorization %s after audit: err=%v sent=%d", change, err, len(c.sentList()))
			}
			if len(st.audit) != 1 {
				t.Fatalf("attempt audit=%d, want 1", len(st.audit))
			}
		})
	}
}

func TestAgentCommunicationReadRechecksPrivacyAfterFetch(t *testing.T) {
	h, _, _, g := communicationFixture(t)
	h.f.mu.Lock()
	h.f.inbox = nil
	h.f.mu.Unlock()
	h.f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) { return assistantwire.InboxConfig{}, nil })
	h.f.answerApp(AppInbox, assistantwire.InboxThreadPage, func(json.RawMessage) (any, error) {
		// AppCall holds f.mu around the handler; update the row directly, as setSessions would deadlock here.
		h.f.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "s1", Assistant: true, Space: SpaceHealth}}
		return connectorwire.ThreadPage{Chat: connectorwire.ThreadChat{ID: "oc_example_dm", Kind: "dm"}, Messages: []connectorwire.ThreadMessage{{ID: "new", Text: "New reply", At: g.GrantedAt.Add(time.Second)}}}, nil
	})
	out, err := h.Service.toolAgentCommunication(t.Context(), "server", "s1", standingJSON(t, map[string]any{"action": "read", "authorization_id": "sa_agent", "target": "oc_example_dm"}))
	if err == nil || !strings.Contains(err.Error(), "cannot read communication grant messages") || out != "" {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

func TestAgentCommunicationReadRechecksAfterVisibility(t *testing.T) {
	h, st, _, g := communicationFixture(t)
	h.f.mu.Lock()
	h.f.inbox = nil
	h.f.mu.Unlock()
	h.f.answerApp(AppInbox, assistantwire.InboxThreadPage, func(json.RawMessage) (any, error) {
		return connectorwire.ThreadPage{Chat: connectorwire.ThreadChat{ID: "oc_example_dm", Kind: "dm"}, Messages: []connectorwire.ThreadMessage{{ID: "new", Text: "New reply", At: g.GrantedAt.Add(time.Second)}}}, nil
	})
	h.f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) {
		g.Messages.Delegation.ExpiresAt = time.Now().Add(-time.Second)
		err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}})
		return assistantwire.InboxConfig{}, err
	})
	out, err := h.Service.toolAgentCommunication(t.Context(), "server", "s1", standingJSON(t, map[string]any{"action": "read", "authorization_id": "sa_agent", "target": "oc_example_dm"}))
	if err == nil || !strings.Contains(err.Error(), "expired") || out != "" {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

func TestAgentCommunicationUserRecipientCanonicalDM(t *testing.T) {
	h, st, c, g := communicationFixture(t)
	g.Messages.Delegation.Recipients = []string{"100001"}
	if err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}}); err != nil {
		t.Fatal(err)
	}
	c.prepareFn = func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
		if req.Target != "100001" {
			t.Fatalf("prepare target=%q", req.Target)
		}
		return connector.OutboundPrepareResult{Supported: true, CanonicalTarget: "200002", Options: []connector.OutboundOption{{
			OptionKey: "user", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeOwnerDM, ResolvedTarget: "200002",
		}}}, nil
	}
	if out, err := communicationSend(t, h, "100001", "user-dm"); err != nil || !strings.Contains(out, `"sent":true`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	sent := c.sentList()
	if len(sent) != 1 || sent[0].Target != "100001" || sent[0].ResolvedTarget != "200002" {
		t.Fatalf("sent=%+v", sent)
	}
	var auditTarget map[string]string
	if len(st.audit) != 1 || json.Unmarshal(st.audit[0].Target, &auditTarget) != nil || auditTarget["chat"] != "200002" || auditTarget["recipient"] != "100001" {
		t.Fatalf("audit=%+v", st.audit)
	}
}

func TestAgentCommunicationUserRecipientRejectsUnverifiedCanonical(t *testing.T) {
	for _, tc := range []struct {
		name      string
		canonical string
		resolved  string
		scope     connectorwire.OutboundChatScope
	}{
		{name: "not canonical", canonical: "other_chat", resolved: "200002", scope: connectorwire.OutboundChatScopeOwnerDM},
		{name: "group alias", canonical: "200002", resolved: "200002", scope: connectorwire.OutboundChatScopeGroup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, c, g := communicationFixture(t)
			g.Messages.Delegation.Recipients = []string{"100001"}
			if err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2, Authorizations: []StandingAuthorization{g}}); err != nil {
				t.Fatal(err)
			}
			c.prepareFn = func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{Supported: true, CanonicalTarget: tc.canonical, Options: []connector.OutboundOption{{
					OptionKey: "user", Identity: connectorwire.OutboundIdentityUser, ChatScope: tc.scope, ResolvedTarget: tc.resolved,
				}}}, nil
			}
			if _, err := communicationSend(t, h, "100001", "bad-"+tc.name); err == nil || !strings.Contains(err.Error(), "no verified sender") {
				t.Fatalf("err=%v", err)
			}
			if len(c.sentList()) != 0 {
				t.Fatalf("sent=%+v", c.sentList())
			}
		})
	}
}

func TestAgentCommunicationDelegationScopeAndLegacyTarget(t *testing.T) {
	now := time.Now().UTC()
	for _, target := range []string{"", agentCommunicationLegacyTarget} {
		g := StandingAuthorization{ID: "sa_agent", Actions: []string{"send"}, Conditions: []string{}, Quote: "owner scope", Source: "owner", GrantedAt: now, Reversible: true,
			Messages: &MessageAuthorization{Channel: "larkcli", Target: target, Scenario: "assistant_message", Identity: "bot", Delegation: &agentCommunicationScope{
				MachineID: "server", SessionID: "s1", Recipients: []string{"oc_exact"}, Topic: "example", ExpiresAt: now.Add(time.Hour),
			}}}
		stored := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
		if err := checkStandingGrant(g); err != nil {
			t.Fatalf("target=%q: %v", target, err)
		}
		if ruleMessageCovered(stored, MessageAuthorization{Channel: "larkcli", Target: "oc_other", Scenario: "assistant_message", Identity: "bot"}) {
			t.Fatalf("target=%q: narrow delegation covered a general rule", target)
		}
	}
	g := StandingAuthorization{ID: "sa_agent", Actions: []string{"send"}, Conditions: []string{}, Quote: "owner scope", Source: "owner", GrantedAt: now, Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Scenario: "assistant_message", Identity: "user", Delegation: &agentCommunicationScope{
			MachineID: "server", SessionID: "s1", Recipients: []string{"oc_exact"}, Topic: "example", ExpiresAt: now.Add(time.Hour),
		}}}
	before := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
	after, err := prepareStandingChange(before, before, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Authorizations) != 1 || after.Authorizations[0].ID != g.ID || after.Authorizations[0].Messages.Target != agentCommunicationLegacyTarget {
		t.Fatalf("unexpected normalized grant: %+v", after.Authorizations)
	}
	// The old reader's validation is exactly validMessageChat: neither the reserved value nor an empty target may be
	// interpreted as a valid exact chat. Empty was its explicit all-chats wildcard, hence the reserved non-oc_ value.
	if validMessageChat(agentCommunicationLegacyTarget) {
		t.Fatal("legacy reader would accept the delegation target as an exact chat")
	}
	bad := before
	bad.Authorizations = []StandingAuthorization{g}
	bad.Authorizations[0].ID = ""
	bad.Authorizations[0].GrantedAt = time.Time{}
	bad.Authorizations[0].Messages.Target = "oc_other_recipient"
	if _, err := prepareStandingChange(before, bad, now); err == nil {
		t.Fatal("an arbitrary delegation target was silently normalized")
	}
}
