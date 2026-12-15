package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/references"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSessionReferenceTools(t *testing.T) {
	hub := newFakeHub()
	s := New(Options{Hub: hub, Logf: testLogf(t)})
	ctx := t.Context()
	store := s.sessionTreeStore()
	const machine = "box"
	const parent = "parent-session"
	const left = "left-session"
	const right = "right-session"
	const worker = "worker-session"
	const cousin = "cousin-session"
	const quoted = "quoted-session"

	if _, err := store.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: machine, SessionID: parent}); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{parent, left}, {parent, right}, {left, worker}, {right, cousin}} {
		if _, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: machine, ParentSessionID: link[0], SessionID: link[1],
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{parent, left, right, worker, cousin, quoted} {
		hub.sessions[machine] = append(hub.sessions[machine], proto.Session{
			MachineID: machine, SessionID: id, Title: "Title of " + id, Agent: "claude", Status: proto.StatusIdle,
		})
	}
	hub.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Shared transcript text."})
	cfg := assistantwire.A2AConfig{Machines: []string{machine}}
	list := func(from string) string {
		t.Helper()
		raw, err := json.Marshal(s.a2aDiscover(ctx, cfg, a2aRef{machine, from}, ""))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := list(left); !strings.Contains(got, worker) || strings.Contains(got, right) || strings.Contains(got, cousin) || strings.Contains(got, parent) {
		t.Fatalf("listing leaked a hidden session or omitted a descendant: %s", got)
	}
	read := func(from, to string) (string, error) {
		return s.a2aRead(ctx, cfg, a2aRef{machine, from}, a2aRef{machine, to}, 1)
	}
	if out, err := read(left, right); err == nil || out != "" || strings.Contains(err.Error(), right) {
		t.Fatalf("hidden sibling read returned %q, %v", out, err)
	}
	if out, err := read(left, worker); err != nil || !strings.Contains(out, "Shared transcript text.") {
		t.Fatalf("descendant read returned %q, %v", out, err)
	}
	if err := s.a2aCanSendMessage(ctx, a2aRef{machine, left}, a2aRef{machine, worker}, "Continue the work"); err != nil {
		t.Fatalf("descendant message was refused: %v", err)
	}
	if err := s.a2aCanSendMessage(ctx, a2aRef{machine, left}, a2aRef{machine, parent}, "Read this"); err == nil {
		t.Fatal("a child sent a message to its parent outside tree_report")
	}
	spawn := json.RawMessage(`{"title":"New child","prompt":"Work on this","parent_session_id":"parent-session"}`)
	if result := s.agentTool(ctx, machine, quoted, "tree_spawn", spawn); !result.IsError || !strings.Contains(resultText(result), "tree_spawn") {
		t.Fatalf("a caller outside the tree could target another parent: %s", resultText(result))
	}
	allow := json.RawMessage(`{"session_id":"left-session","siblings":[{"machine_id":"box","session_id":"right-session"}]}`)
	if result := s.agentTool(ctx, machine, left, "tree_allow_siblings", allow); !result.IsError {
		t.Fatal("a child changed its own sibling permissions")
	}
	if result := s.agentTool(ctx, machine, parent, "tree_allow_siblings", allow); result.IsError {
		t.Fatalf("parent's sibling allowlist was refused: %s", resultText(result))
	}
	if got := list(left); !strings.Contains(got, right) || strings.Contains(got, cousin) {
		t.Fatalf("allowlisted sibling or hidden cousin has the wrong visibility: %s", got)
	}
	if err := s.a2aCanSendMessage(ctx, a2aRef{machine, left}, a2aRef{machine, right}, "Coordinate work"); err != nil {
		t.Fatalf("allowlisted sibling message was refused: %v", err)
	}

	quote := `<persona-context kind="context" title="Quoted" url="persona://session/box/quoted-session">Quote</persona-context>`
	report, err := json.Marshal(map[string]string{"kind": "progress", "text": quote})
	if err != nil {
		t.Fatal(err)
	}
	if result := s.agentTool(ctx, machine, left, "tree_report", report); result.IsError {
		t.Fatalf("report should reach the parent: %s", resultText(result))
	}
	if _, err := read(parent, quoted); err == nil {
		t.Fatal("agent report created a read grant")
	}
	if err := s.recordUserSessionMentions(ctx, assistantwire.SessionMentionSubmission{
		SessionRef: assistantwire.SessionRef{MachineID: machine, SessionID: left}, MessageID: "user-message", Text: quote,
	}); err != nil {
		t.Fatal(err)
	}
	if text, err := read(left, quoted); err != nil || !strings.Contains(text, "Shared transcript text.") {
		t.Fatalf("verified quote read returned %q, %v", text, err)
	}
	if err := s.a2aCanSendMessage(ctx, a2aRef{machine, left}, a2aRef{machine, quoted}, "A message"); err == nil {
		t.Fatal("a read-only grant authorized a message")
	}
	if _, err := read(worker, quoted); err == nil {
		t.Fatal("the user grant was inherited by a child")
	}
	if _, err := read(quoted, left); err != nil {
		t.Fatalf("non-tree caller changed behavior: %v", err)
	}
}

func referenceTestRoot(t *testing.T, s *Service, machine, id string) {
	t.Helper()
	if _, err := s.sessionTreeStore().SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
		MachineID: machine, SessionID: id,
	}); err != nil {
		t.Fatal(err)
	}
}

func referenceTestChild(t *testing.T, s *Service, parentMachine, parent, machine, id string) {
	t.Helper()
	if _, err := s.sessionTreeStore().SessionTreeSpawnChild(t.Context(), proto.SessionTreeSpawnRequest{
		ParentMachineID: parentMachine, ParentSessionID: parent, MachineID: machine, SessionID: id,
	}); err != nil {
		t.Fatal(err)
	}
}

func referenceTestAllow(t *testing.T, s *Service, child sessiontree.NodeKey, targets ...sessiontree.NodeKey) {
	t.Helper()
	decision, err := s.sessionTreeStore().SessionTreeSetReferenceAllowlist(t.Context(), sessiontree.NodeKey{}, child, targets)
	if err != nil || decision != sessiontree.ReferenceAllowed {
		t.Fatalf("allowlist: %v, %v", decision, err)
	}
}

func referenceTestReparent(t *testing.T, s *Service, machine, child, parent string) {
	t.Helper()
	if _, err := s.sessionTreeStore().SessionTreeReparent(t.Context(), proto.SessionTreeReparentRequest{
		MachineID: machine, SessionID: child, NewParentMachineID: machine, NewParentSessionID: parent,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionReferenceMergedMachineAlias(t *testing.T) {
	devices := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"former-box": "box"}}}
	logical := &logicalSpaceMemStore{fleetMem: newFleetMem(),
		logical: []db.LogicalConversation{{MachineID: "former-box", SessionID: "caller"}}}
	s := New(Options{Hub: newFakeHub(), Devices: devices, Logf: testLogf(t), Store: func() Store { return logical }})
	ctx := t.Context()
	if got := s.canonical("former-box"); got != "former-box" {
		t.Fatalf("the logical machine should retain its original ID, got %q", got)
	}
	referenceTestRoot(t, s, "former-box", "root")
	referenceTestChild(t, s, "former-box", "root", "former-box", "caller")
	referenceTestChild(t, s, "former-box", "caller", "former-box", "worker")
	referenceTestChild(t, s, "former-box", "root", "box", "sibling")
	for _, machine := range []string{"box", "former-box"} {
		if err := s.checkSessionReference(ctx, machine, "caller", "box", "sibling", sessiontree.ReferenceMessage); err == nil {
			t.Fatalf("caller on %s lost its tree restrictions", machine)
		}
		if err := s.checkSessionReference(ctx, machine, "caller", "box", "worker", sessiontree.ReferenceMessage); err != nil {
			t.Fatalf("caller on %s could not reach its descendant through the new ID: %v", machine, err)
		}
		if err := s.checkTreeReportParent(ctx, s.referenceKey(machine, "caller"), s.referenceKey("box", "root")); err != nil {
			t.Fatalf("caller on %s could not report to its original parent: %v", machine, err)
		}
	}
}

func TestSessionReferenceTreeSpawnUsesMergedMachine(t *testing.T) {
	devices := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"former-box": "box"}}}
	box := devices.add("box", "Computer")
	box.sessions = []proto.Session{{MachineID: "box", SessionID: "parent", Status: proto.StatusIdle, Cwd: "/work/project"}}
	f := newFakeHub()
	f.setSessions("box", box.sessions...)
	f.answerNode(DeviceSessionStart, func(machine string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{MachineID: machine, SessionID: "child", Starting: true}}, nil
	})
	s := New(Options{Hub: f, Devices: devices, Logf: testLogf(t)})
	ctx := t.Context()
	if _, err := s.sessionTreeStore().SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "former-box", SessionID: "parent", Workspace: proto.SessionWorkspaceBinding{Path: "/work/project"},
	}); err != nil {
		t.Fatal(err)
	}
	referenceTestChild(t, s, "former-box", "parent", "former-box", "worker")
	result := s.agentTool(ctx, "box", "parent", "tree_spawn", json.RawMessage(`{"title":"Child","prompt":"Read the project","launcher":"claude","parent_session_id":"worker"}`))
	if result.IsError {
		t.Fatal(resultText(result))
	}
	var spawned struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(resultText(result)), &spawned); err != nil || spawned.SessionID == "" {
		t.Fatalf("unexpected tree_spawn response: %s (%v)", resultText(result), err)
	}
	child, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", spawned.SessionID)
	if err != nil || child == nil || child.ParentMachineID != "former-box" || child.ParentSessionID != "worker" || child.Depth != 2 {
		t.Fatalf("child did not retain its link to the descendant parent: %+v, %v", child, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == DeviceSessionStart && call.Device == "box" {
			return
		}
	}
	t.Fatal("the live machine did not receive session.start")
}

func TestSessionReferenceReparentClearsOldSiblingPermission(t *testing.T) {
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t)})
	ctx := t.Context()
	referenceTestRoot(t, s, "box", "old")
	referenceTestRoot(t, s, "box", "new")
	referenceTestChild(t, s, "box", "old", "box", "a")
	referenceTestChild(t, s, "box", "old", "box", "b")
	a, b := s.referenceKey("box", "a"), s.referenceKey("box", "b")
	referenceTestAllow(t, s, a, b)
	referenceTestAllow(t, s, b, a)
	check := func(allowed bool) {
		t.Helper()
		for _, pair := range [][2]sessiontree.NodeKey{{a, b}, {b, a}} {
			err := s.checkSessionReference(ctx, "box", pair[0].SessionID, "box", pair[1].SessionID, sessiontree.ReferenceMessage)
			if (err == nil) != allowed {
				t.Fatalf("%s to %s, allow=%v: %v", pair[0].SessionID, pair[1].SessionID, allowed, err)
			}
		}
	}
	check(true)
	referenceTestReparent(t, s, "box", "a", "new")
	referenceTestReparent(t, s, "box", "b", "new")
	check(false)
	referenceTestReparent(t, s, "box", "a", "old")
	referenceTestReparent(t, s, "box", "b", "old")
	check(false)
}

func TestSessionReferenceDeniedExactMatchDoesNotUseVisiblePrefix(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := withToolCaller(t.Context(), "server", "caller")
	referenceTestRoot(t, s, "server", "root")
	referenceTestChild(t, s, "server", "root", "server", "caller")
	referenceTestChild(t, s, "server", "caller", "server", "hidden-id-worker")
	referenceTestChild(t, s, "server", "caller", "server", "alias-id-worker")
	aliased := proto.Session{SessionID: "other-hidden", Assistant: true}
	aliased.SetAliases([]string{"alias-id"})
	f.setSessions("server", proto.Session{SessionID: "hidden-id-worker", Assistant: true},
		proto.Session{SessionID: "alias-id-worker", Assistant: true}, proto.Session{SessionID: "hidden-id", Assistant: true}, aliased)
	for _, id := range []string{"hidden-id", "alias-id"} {
		if _, err := s.spaceConversationOnMachine(ctx, "server", id, nil); !isReferenceTestDenial(err) {
			t.Errorf("conversation %s: expected denial, got %v", id, err)
		}
		if _, _, err := s.findAgent(ctx, "server", id); !isReferenceTestDenial(err) {
			t.Errorf("agent %s: expected denial, got %v", id, err)
		}
	}
}

func isReferenceTestDenial(err error) bool {
	_, denied := errors.AsType[references.ReferenceDenial](err)
	return denied
}

func TestSessionReferenceRevokedConversationSendIsTerminal(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	const machine, from, to = "server", "caller", "receiver"
	referenceTestRoot(t, s, machine, "root")
	referenceTestChild(t, s, machine, "root", machine, from)
	referenceTestChild(t, s, machine, "root", machine, to)
	referenceTestAllow(t, s, s.referenceKey(machine, from), s.referenceKey(machine, to))
	msg := relayMsg{Tool: "conversation_send", FromMachine: machine, From: from, Text: "Queued text", At: time.Now()}
	if err := s.checkConversationRelayReference(t.Context(), machine, to, msg); err != nil {
		t.Fatal(err)
	}
	if count, err := s.queueRelayDurable(to, msg); err != nil || count != 1 {
		t.Fatalf("queue: %d, %v", count, err)
	}
	referenceTestAllow(t, s, s.referenceKey(machine, from))
	receiver := proto.Session{SessionID: to, MachineID: machine, Assistant: true, Status: proto.StatusIdle}
	f.setSessions(machine, receiver)
	s.drainRelays(machine, []proto.Session{receiver})
	waitFor(t, "revoked relay to leave the queue", func() bool { return s.queuedFor(to) == 0 })
	if got := f.noticesTo(to); len(got) != 0 {
		t.Fatalf("revoked message was sent: %q", got)
	}
}

func seedReferenceTestTodos(s *Service, todos ...Todo) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	s.todos.loaded = true
	s.todos.todos = make(map[string]*Todo)
	s.todos.activeBySession = make(map[[2]string]string)
	for _, todo := range todos {
		s.todos.todos[todo.ID] = &todo
		for _, a := range todo.Agents {
			s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}] = todo.ID
		}
	}
}

func TestSessionReferenceTaskReviewRejectsHiddenWorkerAndEscalation(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	const machine, parent, leader, worker = "server", "parent", "leader", "worker"
	f.setSessions(machine, proto.Session{SessionID: parent, Assistant: true},
		proto.Session{SessionID: leader, Agent: "claude"}, proto.Session{SessionID: worker, Agent: "claude"})
	seedReferenceTestTodos(s,
		Todo{ID: "leader-task", Origin: parent, Supervision: &Supervision{Supervisor: parent},
			Agents: []TodoAgent{{MachineID: machine, SessionID: leader, Source: sourceLeader}}},
		Todo{ID: "worker-task", Origin: leaderRef(machine, leader), Supervision: &Supervision{Supervisor: leaderRef(machine, leader)},
			Agents: []TodoAgent{{MachineID: machine, SessionID: worker, Source: sourceWorker, Via: "leader-task"}}})
	referenceTestRoot(t, s, machine, parent)
	referenceTestChild(t, s, machine, parent, machine, leader)
	check := func(args string, want sessiontree.ReferenceDecision) {
		t.Helper()
		result := s.mcpCall(ctx, machine, leader, "task_review", json.RawMessage(args), false)
		if !result.IsError || resultText(result) != s.referenceError(ctx, want).Error() {
			t.Fatalf("task_review returned %q, want denial %v", resultText(result), want)
		}
		if todo, _ := s.todoNow("worker-task"); len(todo.Supervision.Reviews) != 0 || todo.Supervision.State != "" {
			t.Fatalf("denied review changed the ledger: %+v", todo.Supervision)
		}
		if got := sendsTo(f, machine, worker); len(got) != 0 {
			t.Fatalf("review text was sent: %q", got)
		}
	}
	check(`{"todo_id":"worker-task","verdict":"rework","note":"Worker instructions"}`, sessiontree.ReferenceHidden)
	referenceTestChild(t, s, machine, leader, machine, worker)
	check(`{"todo_id":"worker-task","verdict":"needs_user","reason":"Review question"}`, sessiontree.ReferenceAncestor)
}

func TestSessionReferenceTransferAndDigestRequireMessageAccess(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.Leaders = "conv1", []string{"lead0001"}
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "lead0001", Assistant: true, Status: proto.StatusWorking})
	f.setSessions("box", boxAgent("work0001"))
	task := Todo{ID: "worker-task", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "work0001"}}}
	seedReferenceTestTodos(s, task)
	referenceTestRoot(t, s, "server", "conv1")
	referenceTestChild(t, s, "server", "conv1", "server", "lead0001")
	referenceTestChild(t, s, "server", "conv1", "box", "work0001")
	ix := askQuestion("pending-question", "work0001")
	ix.MachineID, ix.ToolName = "box", "AskUserQuestion"
	s.fleet.mu.Lock()
	s.fleet.interactions = map[string]*pending{ix.ID: {ix: ix, route: &askRoute{todo: task.ID, ladder: []string{"conv1"}}}}
	s.fleet.mu.Unlock()
	caller := withToolCaller(ctx, "server", "conv1")
	if _, err := s.toolAgentTransfer(caller, "conv1", transferArgs("box", "work0001", "lead0001")); !isReferenceTestDenial(err) {
		t.Fatalf("transfer of hidden card: %v", err)
	}
	if current, _ := s.todoNow(task.ID); current.Supervision.Supervisor != "conv1" {
		t.Fatalf("refused transfer changed the supervisor: %+v", current.Supervision)
	}
	lead, worker := s.referenceKey("server", "lead0001"), s.referenceKey("box", "work0001")
	if err := s.sessionTreeStore().SessionTreeRecordUserReferences(ctx, lead, "owner-quote", []sessiontree.NodeKey{worker}); err != nil {
		t.Fatal(err)
	}
	if err := s.checkSessionReference(ctx, lead.MachineID, lead.SessionID, worker.MachineID, worker.SessionID, sessiontree.ReferenceRead); err != nil {
		t.Fatalf("expected transcript access: %v", err)
	}
	if _, err := s.toolAgentTransfer(caller, "conv1", transferArgs("box", "work0001", "lead0001")); !isReferenceTestDenial(err) {
		t.Fatalf("transfer with only transcript access: %v", err)
	}
	referenceTestAllow(t, s, lead, worker)
	if _, err := s.toolAgentTransfer(caller, "conv1", transferArgs("box", "work0001", "lead0001")); err != nil {
		t.Fatalf("allowed transfer: %v", err)
	}
	cards := s.heldAsks(task.ID, "lead0001")
	if len(cards) != 1 {
		t.Fatalf("expected to see the transferred card, got %+v", cards)
	}
	main := s.referenceKey("server", "conv1")
	fallback := s.heldAsksFor(ctx, task.ID, lead.SessionID, main)
	if len(fallback) != 1 {
		t.Fatalf("main lost its fallback question despite having message access: %+v", fallback)
	}
	if err := s.checkRenderedSupervisionReferences(ctx, main, []superviseSignal{{Kind: sigAsk, To: lead.SessionID, Cards: fallback}}); err != nil {
		t.Fatalf("dispatch to the main fallback: %v", err)
	}
	referenceTestAllow(t, s, lead)
	if got := s.heldAsks(task.ID, "lead0001"); len(got) != 0 {
		t.Fatalf("revoked card appeared in a new digest: %+v", got)
	}
	// A payload rendered before revocation must also be refused at dispatch.
	msg := relayMsg{Tool: superviseTool, Text: "Queued question", Signals: encodeDigestSignals([]superviseSignal{{Kind: sigAsk, Cards: cards}})}
	if _, _, err := s.sendRelay(context.WithoutCancel(ctx), "server", "lead0001", msg); !errors.Is(err, errDigestQuestionsChanged) {
		t.Fatalf("already rendered read-only card did not request a digest rebuild: %v", err)
	}
	if got := f.noticesTo("lead0001"); len(got) != 0 {
		t.Fatalf("hidden card reached the new supervisor: %q", got)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/references", strings.NewReader(`{"machine_id":"server","session_id":"lead0001","siblings":[]}`))
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("clear allowlist: HTTP %d %s", response.Code, response.Body)
	}
	if _, pending := s.pendingIx(ix.ID); pending {
		t.Fatal("ordinary question stayed pending with a read-only supervisor")
	}
}

func TestSessionReferenceQuestionRouteWriters(t *testing.T) {
	// Each writer must call its authorization step. Restore and initial routing
	// share askLadder, while advancement and parking recheck the current ladder.
	writers := map[string]struct {
		check  string
		writes int
	}{
		"routeAsk":              {"askLadder", 2},
		"restoreRoute":          {"askLadder", 2},
		"handNonOwnerCard":      {"checkCardReviewerReference", 2},
		"transferPendingAsks":   {"transferableAskIDs", 3},
		"askTick":               {"questionRungAccess", 1},
		"escalateCardWake":      {"questionRungAccess", 1},
		"tryEscalateTodoToTier": {"nextEscalationTarget", 2},
		"escalateStandaloneAsk": {"nextEscalationTarget", 3},
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	positions := token.NewFileSet()
	seen := map[string]int{}
	for _, file := range files {
		name := file.Name()
		if file.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(positions, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range tree.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Body == nil {
				continue
			}
			writer, checked := writers[f.Name.Name], false
			recordWrite := func(pos token.Pos) {
				seen[f.Name.Name]++
				if writer.check == "" {
					t.Errorf("%s writes an ask route without a reviewer check", positions.Position(pos))
				}
			}
			ast.Inspect(f.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if call, ok := n.Fun.(*ast.SelectorExpr); ok && call.Sel.Name == writer.check {
						checked = true
					}
				case *ast.CompositeLit:
					if kind, ok := n.Type.(*ast.Ident); ok {
						switch kind.Name {
						case "askRoute":
							if len(n.Elts) > 0 {
								recordWrite(n.Pos())
							}
						case "pending":
							for _, elt := range n.Elts {
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "route" {
										recordWrite(elt.Pos())
									}
								}
							}
						}
					}
				case *ast.AssignStmt:
					for i, lhs := range n.Lhs {
						var rhs ast.Expr
						if i < len(n.Rhs) {
							rhs = n.Rhs[i]
						}
						if questionRouteWrite(lhs, rhs, f.Name.Name) {
							recordWrite(lhs.Pos())
						}
					}
				case *ast.IncDecStmt:
					if questionRouteWrite(n.X, nil, f.Name.Name) {
						recordWrite(n.Pos())
					}
				}
				return true
			})
			if writer.check != "" && !checked {
				t.Errorf("%s: %s no longer calls %s", name, f.Name.Name, writer.check)
			}
		}
	}
	for name, writer := range writers {
		if seen[name] != writer.writes {
			t.Errorf("%s has %d ask route writes, expected %d checked writes", name, seen[name], writer.writes)
		}
	}
}

func questionRouteWrite(lhs, rhs ast.Expr, fn string) bool {
	if star, ok := lhs.(*ast.StarExpr); ok {
		lhs = star.X
	}
	if index, ok := lhs.(*ast.IndexExpr); ok {
		lhs = index.X
	}
	field, ok := lhs.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch field.Sel.Name {
	case "route":
		value, _ := rhs.(*ast.Ident)
		return value == nil || value.Name != "nil"
	case "ladder":
		// Copying a route for a read-only snapshot (finished, 73d16be691) clones the same ladder: not a route write.
		if call, ok := rhs.(*ast.CallExpr); ok && len(call.Args) == 1 {
			if clone, ok := call.Fun.(*ast.SelectorExpr); ok && clone.Sel.Name == "Clone" {
				if from, ok := call.Args[0].(*ast.SelectorExpr); ok && from.Sel.Name == "ladder" {
					return false
				}
			}
		}
		return true
	case "step":
		// The progress tracker also has a step field for its plan checklist.
		receiver, _ := field.X.(*ast.Ident)
		return fn != "progressReported" || receiver == nil || receiver.Name != "w"
	}
	return false
}

func TestSessionReferenceQuestionAssignmentRoutes(t *testing.T) {
	for _, name := range []string{"new question", "restored question", "timer advancement", "wake advancement"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.setSessions("server",
				proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking},
				proto.Session{SessionID: "lead0001", Assistant: true, Status: proto.StatusWorking})
			f.setSessions("box", boxAgent("work0001"))
			s := New(Options{Hub: f, Logf: testLogf(t)})
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) {
				v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead0001"}
			})
			seedReferenceTestTodos(s, Todo{ID: "task", Origin: "lead0001", Supervision: &Supervision{Supervisor: "lead0001", SupervisorSource: "explicit"},
				Agents: []TodoAgent{{MachineID: "box", SessionID: "work0001"}}})
			referenceTestRoot(t, s, "server", "conv1")
			referenceTestChild(t, s, "server", "conv1", "server", "lead0001")
			referenceTestChild(t, s, "server", "conv1", "box", "work0001")
			lead, worker := s.referenceKey("server", "lead0001"), s.referenceKey("box", "work0001")
			if err := s.sessionTreeStore().SessionTreeRecordUserReferences(ctx, lead, "owner-quote", []sessiontree.NodeKey{worker}); err != nil {
				t.Fatal(err)
			}
			ix := askQuestion("native-question", worker.SessionID)
			ix.MachineID, ix.ToolName = worker.MachineID, "AskUserQuestion"
			now := time.Now()
			p := &pending{ix: ix, done: make(chan proto.Resolution, 1)}
			if name == "timer advancement" || name == "wake advancement" {
				p.route = &askRoute{todo: "task", machine: lead.MachineID, ladder: []string{"conv1", lead.SessionID},
					since: now.Add(-askHoldFor), held: now.Add(-askHoldFor)}
			}
			s.fleet.mu.Lock()
			s.ixMapLocked()[ix.ID] = p
			s.fleet.mu.Unlock()
			switch name {
			case "new question":
				s.routeAsk(ix)
			case "restored question":
				s.restoreRoute(ctx, ix)
			case "timer advancement":
				s.askTick(now)
			case "wake advancement":
				msg := routedCardRelay(ix, cardAgentQuestion, now.Add(-askHoldFor), prompts.RoutedCard{Supervisory: true})
				s.escalateCardWake(ctx, lead.MachineID, cardWake{To: "conv1", Msg: msg})
			}
			s.fleet.mu.Lock()
			reviewer := p.route.at()
			s.fleet.mu.Unlock()
			if reviewer == lead.SessionID {
				t.Fatal("a transcript grant assigned the question to a reviewer who could not answer")
			}
		})
	}
}

func TestSessionReferenceRebuildsUnsentMixedDigest(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["lead0001"] = true
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead0001"}
	})
	f.setSessions("server", proto.Session{SessionID: "lead0001", Assistant: true})
	referenceTestRoot(t, s, "server", "conv1")
	referenceTestChild(t, s, "server", "conv1", "server", "lead0001")
	referenceTestChild(t, s, "server", "conv1", "box", "sibling")
	referenceTestChild(t, s, "server", "lead0001", "box", "child")
	lead, sibling := s.referenceKey("server", "lead0001"), s.referenceKey("box", "sibling")
	referenceTestAllow(t, s, lead, sibling)
	if err := s.sessionTreeStore().SessionTreeRecordUserReferences(ctx, lead, "owner-quote", []sessiontree.NodeKey{sibling}); err != nil {
		t.Fatal(err)
	}
	seedReferenceTestTodos(s, Todo{ID: "task", Origin: lead.SessionID, Supervision: &Supervision{Supervisor: lead.SessionID, SupervisorSource: "explicit"}})
	now := time.Now()
	s.fleet.mu.Lock()
	for _, id := range []string{"sibling", "child"} {
		ix := askQuestion(id+"-question", id)
		ix.MachineID, ix.ToolName = "box", "AskUserQuestion"
		s.ixMapLocked()[ix.ID] = &pending{ix: ix, route: &askRoute{todo: "task", machine: lead.MachineID, ladder: []string{lead.SessionID}, held: now}}
	}
	s.fleet.mu.Unlock()
	g := superviseSignal{Kind: sigAsk, Todo: "task", To: lead.SessionID, Key: "child-question@0"}
	e, ok := s.digestEntryRecheck(ctx, g, "", false, lead)
	if !ok || len(e.Asks) != 2 {
		t.Fatalf("expected two rendered cards: %+v", e.Asks)
	}
	g.Cards = e.Asks
	msg := relayMsg{Tool: superviseTool, At: now, Text: s.renderQueuedDigest(ctx, lead.SessionID, []prompts.SuperviseEntry{e}),
		Signals: encodeDigestSignals([]superviseSignal{g})}
	s.queueRelay(lead.SessionID, msg)
	referenceTestAllow(t, s, lead)
	b := &s.relays
	b.mu.Lock()
	head := b.st.Queue[lead.SessionID][0]
	b.mu.Unlock()
	previous, wait, err := s.tryQueuedRelay(ctx, lead.MachineID, lead.SessionID, &head)
	if err != nil || wait == 0 || !previous.TriedAt.IsZero() || len(f.noticesTo(lead.SessionID)) != 0 {
		t.Fatalf("late revocation reached dispatch or made an unsent digest uncertain: %v, wait %v, tried %v", err, wait, previous.TriedAt)
	}
	b.mu.Lock()
	b.st.Queue[lead.SessionID][0] = previous // commit the drain's retry state
	b.mu.Unlock()
	next, stale, keep := s.recheckQueuedDigest(ctx, lead.SessionID, previous)
	signals, _ := decodeDigestSignals(next.Signals)
	if stale || keep || len(signals) != 1 || len(signals[0].Cards) != 1 || signals[0].Cards[0].ID != "child-question" ||
		strings.Contains(next.Text, "sibling-question") || !strings.Contains(next.Text, "child-question") {
		t.Fatalf("rebuilt digest must retain the child question only: %+v", next)
	}
	if err := s.deliverRelay(ctx, lead.MachineID, lead.SessionID, next); err != nil {
		t.Fatalf("deliver the rebuilt digest: %v", err)
	}
	if notices := f.noticesTo(lead.SessionID); len(notices) != 1 || !strings.Contains(notices[0], "child-question") {
		t.Fatalf("eligible question did not reach the supervisor: %q", notices)
	}
}

func TestSessionReferenceRenderedDigestLeavesOrdinarySupervisorAlone(t *testing.T) {
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t)})
	ctx := t.Context()
	recipient := s.referenceKey("server", "supervisor")
	signals := []superviseSignal{{Kind: sigAsk, To: recipient.SessionID,
		Cards: []prompts.SuperviseAsk{{ID: "old-question", Kind: proto.IxQuestion}}}}
	if err := s.checkRenderedSupervisionReferences(ctx, recipient, signals); err != nil {
		t.Fatalf("session references changed an ordinary supervisor's digest: %v", err)
	}
	referenceTestRoot(t, s, recipient.MachineID, recipient.SessionID)
	if err := s.checkRenderedSupervisionReferences(ctx, recipient, signals); !errors.Is(err, errDigestQuestionsChanged) {
		t.Fatalf("a stale question for a tree supervisor should trigger a digest rebuild: %v", err)
	}
}

func TestSessionReferenceStandaloneQuestionAfterTransfer(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["lead0001"] = true
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead0001"}
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "lead0001", Assistant: true, Status: proto.StatusWorking})
	f.setSessions("box", boxAgent("work0001"))
	seedReferenceTestTodos(s, Todo{ID: "worker-task", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "work0001"}}})
	referenceTestRoot(t, s, "server", "conv1")
	referenceTestChild(t, s, "server", "conv1", "server", "lead0001")
	referenceTestChild(t, s, "server", "conv1", "box", "work0001")
	if _, err := s.toolAgentTransfer(withToolCaller(ctx, "server", "conv1"), "conv1", transferArgs("box", "work0001", "lead0001")); err != nil {
		t.Fatal(err)
	}
	raise := func(t *testing.T, id string) <-chan proto.Resolution {
		t.Helper()
		ix := askQuestion(id, "work0001")
		ix.MachineID, ix.ToolName = "box", "ask_user"
		done := make(chan proto.Resolution, 1)
		s.fleet.mu.Lock()
		if s.fleet.interactions == nil {
			s.fleet.interactions = map[string]*pending{}
		}
		s.fleet.interactions[id] = &pending{ix: ix, done: done}
		s.fleet.mu.Unlock()
		if !s.handNonOwnerCard(ix) {
			t.Fatal("internal question fell through to the owner route")
		}
		return done
	}
	queued := func(id string) (relayMsg, bool) {
		s.relays.mu.Lock()
		defer s.relays.mu.Unlock()
		for _, msg := range s.relays.st.Queue["lead0001"] {
			if msg.Card == id && msg.standalonePermission() {
				return msg, true
			}
		}
		return relayMsg{}, false
	}
	assertDismissed := func(t *testing.T, id string, done <-chan proto.Resolution) {
		t.Helper()
		select {
		case res := <-done:
			if !res.Dismiss || res.AnsweredBy != "" || len(res.Answers) != 0 || res.Reason != "internal_reviewer_unavailable" {
				t.Fatalf("question resolution = %+v, want unanswered dismissal", res)
			}
		default:
			t.Fatal("question was left pending")
		}
		if _, pending := s.pendingIx(id); pending {
			t.Fatal("dismissed question still occupies its pending slot")
		}
	}
	lead, worker := s.referenceKey("server", "lead0001"), s.referenceKey("box", "work0001")
	t.Run("hidden source", func(t *testing.T) {
		const id = "hidden-question"
		assertDismissed(t, id, raise(t, id))
		if msg, ok := queued(id); ok {
			t.Fatalf("hidden question was routed: %+v", msg)
		}
	})
	if err := s.sessionTreeStore().SessionTreeRecordUserReferences(ctx, lead, "owner-quote", []sessiontree.NodeKey{worker}); err != nil {
		t.Fatal(err)
	}
	t.Run("transcript grant alone", func(t *testing.T) {
		const id = "read-only-question"
		if err := s.checkSessionReference(ctx, lead.MachineID, lead.SessionID, worker.MachineID, worker.SessionID, sessiontree.ReferenceRead); err != nil {
			t.Fatalf("expected the reviewer to retain transcript access: %v", err)
		}
		assertDismissed(t, id, raise(t, id))
		if msg, ok := queued(id); ok {
			t.Fatalf("transcript grant queued a question the reviewer cannot answer: %+v", msg)
		}
	})
	t.Run("revoked before dispatch", func(t *testing.T) {
		const id = "queued-question"
		referenceTestAllow(t, s, lead, worker)
		done := raise(t, id)
		msg, ok := queued(id)
		if !ok {
			t.Fatal("question with message access was not queued")
		}
		cards := s.heldAsks("worker-task", lead.SessionID)
		if len(cards) != 1 || cards[0].ID != id {
			t.Fatalf("question with message access was absent from the digest: %+v", cards)
		}
		referenceTestAllow(t, s, lead)
		if cards := s.heldAsks("worker-task", lead.SessionID); len(cards) != 0 {
			t.Fatalf("transcript grant exposed the revoked question in a digest: %+v", cards)
		}
		if _, _, err := s.sendRelay(ctx, lead.MachineID, lead.SessionID, msg); !errors.Is(err, errStandalonePermissionStale) {
			t.Fatalf("revoked queued question returned %v", err)
		}
		assertDismissed(t, id, done)
		if got := f.noticesTo(lead.SessionID); len(got) != 0 {
			t.Fatalf("question reached the supervisor: %q", got)
		}
	})
	t.Run("revoked after delivery", func(t *testing.T) {
		const id = "delivered-question"
		referenceTestAllow(t, s, lead, worker)
		done := raise(t, id)
		msg, ok := queued(id)
		if !ok {
			t.Fatal("question with message access was not queued")
		}
		if err := s.deliverRelay(ctx, lead.MachineID, lead.SessionID, msg); err != nil {
			t.Fatalf("question with message access was not delivered: %v", err)
		}
		s.recheckRoutedQuestions(ctx, time.Now())
		if _, pending := s.pendingIx(id); !pending {
			t.Fatal("question with current message access was settled")
		}
		referenceTestAllow(t, s, lead)
		s.recheckRoutedQuestions(ctx, time.Now())
		assertDismissed(t, id, done)
	})
	t.Run("allowlist update settles immediately", func(t *testing.T) {
		const id = "revoked-by-user-question"
		referenceTestAllow(t, s, lead, worker)
		done := raise(t, id)
		if _, ok := queued(id); !ok {
			t.Fatal("question with message access was not queued")
		}
		request := httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/references", strings.NewReader(`{"machine_id":"server","session_id":"lead0001","siblings":[]}`))
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Fatalf("clear allowlist: HTTP %d %s", response.Code, response.Body)
		}
		assertDismissed(t, id, done)
	})
}

func TestSessionReferenceTreeReportStaysWithDirectParent(t *testing.T) {
	f := newFakeHub().withMachine()
	devices := newFleetDevs()
	server := devices.add("server", "Server")
	cwd := identity.AssistantDir(server.home)
	devices.setSessions("server", []proto.Session{
		{SessionID: "parent", Cwd: cwd, MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		{SessionID: "supervisor", Cwd: cwd, MachineID: "server", Assistant: true, Status: proto.StatusWorking},
	})
	s := New(Options{Hub: f, Devices: devices, Logf: testLogf(t)})
	ctx := t.Context()
	seedReferenceTestTodos(s, Todo{ID: "task", Origin: "supervisor", Supervision: &Supervision{Supervisor: "supervisor", SupervisorSource: "explicit"}})
	referenceTestRoot(t, s, "server", "root")
	referenceTestChild(t, s, "server", "root", "server", "parent")
	referenceTestChild(t, s, "server", "root", "server", "supervisor")
	if _, err := s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "server", ParentSessionID: "parent", SessionID: "worker", TodoID: "task",
	}); err != nil {
		t.Fatal(err)
	}
	report := s.agentTool(ctx, "server", "worker", "tree_report", json.RawMessage(`{"kind":"question","text":"A question for my parent"}`))
	if report.IsError {
		t.Fatal(resultText(report))
	}
	s.supervise.mu.Lock()
	var signal superviseSignal
	for _, g := range s.supervise.pending {
		if g.Kind == sigReport {
			signal = g
		}
	}
	s.supervise.mu.Unlock()
	if signal.To != "parent" || s.recheckDigestTarget(ctx, s.settings(ctx), signal) != "parent" {
		t.Fatalf("the report did not bind to the parent: %+v", signal)
	}
	if err := s.checkSupervisionSignalReference(ctx, s.referenceKey("server", "supervisor"), signal); err == nil {
		t.Fatal("the unrelated task supervisor could receive the bound report")
	}
	if err := s.checkSupervisionSignalReference(ctx, s.referenceKey("server", "parent"), signal); err != nil {
		t.Fatalf("the direct parent could not receive the report: %v", err)
	}
	msg := relayMsg{Tool: superviseTool, Text: signal.Detail, Signals: encodeDigestSignals([]superviseSignal{signal})}
	if _, err := s.queueRelayDurable("parent", msg); err != nil {
		t.Fatal(err)
	}
	referenceTestReparent(t, s, "server", "worker", "supervisor")
	s.relays.mu.Lock()
	msg = s.relays.st.Queue["parent"][0]
	s.relays.mu.Unlock()
	if _, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, "parent", msg); !stale || keep {
		t.Fatalf("report still eligible after reparent: stale=%v keep=%v", stale, keep)
	}
	if _, _, err := s.sendRelay(ctx, "server", "supervisor", msg); err == nil {
		t.Fatal("reparenting forwarded the queued report to the new parent")
	}
}

func TestSessionReferenceTreeReportDoesNotWriteAfterReparent(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	const machine = "server"
	store := s.sessionTreeStore()
	for _, parent := range []string{"former-parent", "new-parent"} {
		if _, err := store.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: machine, SessionID: parent,
			Policy: &proto.SessionTreePolicy{AllowWrite: true}}); err != nil {
			t.Fatal(err)
		}
	}
	child, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: machine, ParentSessionID: "former-parent", SessionID: "worker",
		Policy: &proto.SessionTreePolicy{AllowWrite: true}, Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/work/worker"}})
	if err != nil {
		t.Fatal(err)
	}
	f.answerNode("git.status", func(string, json.RawMessage) (any, error) {
		referenceTestReparent(t, s, machine, child.SessionID, "new-parent")
		return json.RawMessage(`{"is_repo":true,"files":[{"path":"file.go","worktree":"M","added":1}]}`), nil
	})
	result := s.agentTool(ctx, machine, child.SessionID, "tree_report", json.RawMessage(`{"kind":"done","text":"Completed the changes"}`))
	if !result.IsError || resultText(result) != s.referenceError(ctx, sessiontree.ReferenceReportParent).Error() {
		t.Fatalf("report returned %s", resultText(result))
	}
	current, err := store.SessionTreeGet(ctx, machine, child.SessionID)
	if err != nil || current == nil || current.ParentSessionID != "new-parent" || current.State != child.State ||
		current.ArtifactSummary != child.ArtifactSummary || current.Workspace.Dirty != child.Workspace.Dirty {
		t.Fatalf("rejected report wrote to the child: %+v, %v", current, err)
	}
}

// The runner should reach the authorization boundary before it tries any mutation.
type referenceSwitchStore struct{ logicalSwitchStore }

func (referenceSwitchStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

func (referenceSwitchStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func TestSessionReferenceQueuedSwitchesRejectRevocation(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	const machine, from, to = "server", "requester", "receiver"
	referenceTestRoot(t, s, machine, "root")
	referenceTestChild(t, s, machine, "root", machine, from)
	referenceTestChild(t, s, machine, "root", machine, to)
	caller, target := s.referenceKey(machine, from), s.referenceKey(machine, to)
	referenceTestAllow(t, s, caller, target)
	row := proto.Session{MachineID: machine, SessionID: to, Launcher: "claude", Agent: "claude", Status: proto.StatusIdle}
	s.queueSwitch(withToolCaller(ctx, machine, from), &switchItem{m: Device{ID: machine}, c: row},
		switchTarget{Launcher: "alternate"}, from)
	queueKey := switchKey(machine, to)
	s.switchQ.mu.Lock()
	item := s.switchQ.items[queueKey]
	s.switchQ.mu.Unlock()
	var restored queuedSwitch
	raw, _ := json.Marshal(item)
	if err := json.Unmarshal(raw, &restored); err != nil || restored.ByMachine != machine || restored.By != from || restored.Requester != switchRequesterAgent {
		t.Fatalf("queued Agent switch lost the caller: %+v, %v", restored, err)
	}

	row.Assistant = true
	f.setSessions(machine, row)
	before := conversationExecutionNow(machine, row, nil)
	batch := conversationSwitchBatch{RequestedBy: caller, Items: []conversationSwitchItem{{
		Machine: machine, ConversationID: to, ExpectedEpoch: 1, Before: before,
		Target: conversationExecution{Machine: machine, Launcher: "alternate"}, Outcome: conversationSwitchQueued,
	}}}
	var restoredBatch conversationSwitchBatch
	raw, _ = json.Marshal(batch)
	if err := json.Unmarshal(raw, &restoredBatch); err != nil || restoredBatch.RequestedBy != caller {
		t.Fatalf("queued conversation switch lost the caller: %+v, %v", restoredBatch, err)
	}
	referenceTestAllow(t, s, caller)
	s.runQueuedSwitch(ctx, item, row)
	if got := s.queuedSwitchOf(machine, to); got != "" {
		t.Fatalf("revoked Agent switch is still queued: %s", got)
	}
	queued := &restoredBatch.Items[0]
	if !s.runConversationSwitchItem(ctx, referenceSwitchStore{}, &conversationSwitchState{}, &restoredBatch, queued) ||
		queued.Outcome != conversationSwitchRefused || queued.Reason != s.referenceError(ctx, sessiontree.ReferenceHidden).Error() {
		t.Fatalf("revoked conversation switch: %+v", queued)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		switch c.Method {
		case DeviceSessionModes, DeviceSessionSwitch, DeviceSessionSend, DeviceAssistantSend:
			t.Fatalf("a revoked switch reached the node: %+v", c)
		}
	}
}

func TestSessionReferenceLegacyQueuedSwitchesRetireUnknownRequesters(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	const machine, target = "server", "target"
	row := proto.Session{MachineID: machine, SessionID: target, Launcher: "claude", Agent: "claude", Status: proto.StatusIdle}
	var agent queuedSwitch
	if err := json.Unmarshal([]byte(`{"machine":"server","session":"target","from":"claude","launcher":"alternate","by":"requester"}`), &agent); err != nil {
		t.Fatal(err)
	}
	agent.At = time.Now().UTC()
	s.switchQ.items = map[string]queuedSwitch{switchKey(machine, target): agent}
	s.runQueuedSwitch(ctx, agent, row)
	if got := s.queuedSwitchOf(machine, target); got != "" {
		t.Fatalf("legacy Agent switch is still queued: %s", got)
	}
	var legacy conversationSwitchBatch
	if err := json.Unmarshal([]byte(`{"items":[{"machine":"server","conversation_id":"target","operation_id":"queued-op","outcome":"queued"}]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	item := &legacy.Items[0]
	if !s.runConversationSwitchItem(ctx, referenceSwitchStore{}, &conversationSwitchState{}, &legacy, item) ||
		item.Outcome != conversationSwitchRefused || item.Reason != i18n.T(s.lang(ctx), "assistant-session_references.switch_requester_unknown") {
		t.Fatalf("legacy conversation switch: %+v", item)
	}
	for _, known := range []conversationSwitchBatch{{Requester: switchRequesterOwner}, {Requester: switchRequesterSystem}, {FirstTurn: true}} {
		if ready, changed := s.queuedConversationSwitchAuthorized(ctx, &known, item); !ready || changed {
			t.Fatalf("known requester was rejected: %+v", known)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Method == DeviceSessionSwitch {
			t.Fatalf("legacy switch reached the node: %+v", c)
		}
	}
}

func TestSessionReferenceAllowlistAPIRole(t *testing.T) {
	s := New(Options{Hub: newFakeHub(), Logf: testLogf(t)})
	request := httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/references", strings.NewReader(`{}`))
	request.Header.Set(RoleHeader, roleExtension)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("extension status %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestSessionReferenceProjectTreeAndMainRoot(t *testing.T) {
	requireProjects(t)
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "mgr-alpha", Status: proto.StatusIdle, Cwd: "/work/alpha"},
		proto.Session{MachineID: "server", SessionID: "mgr-beta", Status: proto.StatusIdle, Cwd: "/work/beta"},
		proto.Session{MachineID: "server", SessionID: "w1", Status: proto.StatusIdle, Cwd: "/work/alpha"},
		proto.Session{MachineID: "server", SessionID: "w2", Status: proto.StatusIdle, Cwd: "/work/alpha"},
		proto.Session{MachineID: "server", SessionID: "w3", Status: proto.StatusIdle, Cwd: "/work/beta"},
		proto.Session{MachineID: "server", SessionID: "unfiled", Status: proto.StatusIdle, Cwd: "/work/other"},
	)
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	pstore := s.projectStore()
	if err := pstore.InitializeProjectTree(ctx, "server", "main-chat"); err != nil {
		t.Fatal(err)
	}
	alpha, err := pstore.CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "alpha", Name: "Alpha", Status: "active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	beta, err := pstore.CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "beta", Name: "Beta", Status: "active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bind live manager handles on "server" for both projects.
	for _, pair := range [][2]string{{alpha.NodeKey, "mgr-alpha"}, {beta.NodeKey, "mgr-beta"}} {
		key := projects.ProjectNodeKey(pair[0])
		node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
		if err != nil || node == nil {
			t.Fatalf("project node %s missing: %v", pair[0], err)
		}
		handle := pair[1]
		no := false
		if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: key.MachineID, Session: key.SessionID, Hibernated: &no, ResumeHandle: &handle,
		}, node.UpdatedAt); err != nil {
			t.Fatal(err)
		}
	}
	fileSession := func(id string, pid assistantwire.ProjectID) {
		t.Helper()
		// A session filed before any node has seen it is a dormant placeholder since 3d94814233; these are running.
		if err := s.registerSessionTreeRows(ctx, []proto.Session{{MachineID: "server", SessionID: id}}); err != nil {
			t.Fatal(err)
		}
		subject := testProjectSubject(t, "session", runtimeListID("server", id))
		if _, err := pstore.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: pid, State: "assigned", Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	fileSession("w1", alpha.ID)
	fileSession("w2", alpha.ID)
	fileSession("w3", beta.ID)

	// Project manager (via live handle) can read/message its descendants, cannot see sibling project or Main.
	if err := s.checkSessionReference(ctx, "server", "mgr-alpha", "server", "w1", sessiontree.ReferenceMessage); err != nil {
		t.Fatalf("project manager could not message descendant worker: %v", err)
	}
	if err := s.checkSessionReference(ctx, "server", "mgr-alpha", "server", "w3", sessiontree.ReferenceRead); err == nil {
		t.Fatal("project manager could read another project's worker")
	}
	if err := s.checkSessionReference(ctx, "server", "mgr-alpha", "server", "main-chat", sessiontree.ReferenceRead); err == nil {
		t.Fatal("project manager could read Main root")
	}
	// Worker cannot message sibling or parent project until allow-listed by the project manager.
	w1Ctx := withToolCaller(ctx, "server", "w1")
	if err := s.projectSendRefusal(w1Ctx, "server", "w2"); err == nil {
		t.Fatal("worker could message hidden sibling in project")
	}
	if err := s.projectSendRefusal(w1Ctx, "server", "mgr-alpha"); err == nil {
		t.Fatal("worker could message parent project manager handle")
	}
	// Project manager allow-lists w2 for w1 using its live manager handle.
	res := s.agentTool(ctx, "server", "mgr-alpha", "tree_allow_siblings", json.RawMessage(`{"machine_id":"server","session_id":"w1","siblings":[{"machine_id":"server","session_id":"w2"}]}`))
	if res.IsError {
		t.Fatalf("project manager tree_allow_siblings failed: %s", resultText(res))
	}
	if err := s.projectSendRefusal(w1Ctx, "server", "w2"); err != nil {
		t.Fatalf("allow-listed sibling was still blocked by projectSendRefusal: %v", err)
	}
	// Filing w1 into Beta clears its prior Alpha sibling allowlist.
	fileSession("w1", beta.ID)
	if err := s.projectSendRefusal(w1Ctx, "server", "w2"); err == nil {
		t.Fatal("filing across projects kept prior sibling allowlist")
	}
	// Main root can reference projects, workers, and unfiled sessions, and is not blocked by requireUngovernedSession.
	for _, target := range []string{"mgr-alpha", "w1", "w3", "unfiled"} {
		if err := s.checkSessionReference(ctx, "server", "main-chat", "server", target, sessiontree.ReferenceMessage); err != nil {
			t.Fatalf("main root could not message %s: %v", target, err)
		}
	}
	if err := s.requireUngovernedSession(ctx, "server", "main-chat", sessiontree.ReferenceSpawnDescendant); err != nil {
		t.Fatalf("main root was blocked as a governed non-root session: %v", err)
	}
	// User @ mention sent via POST /api/v1/projects/{id}/messages grants read-only access to mgr-alpha.
	quote := `<persona-context kind="context" url="persona://session/server/w3">summary</persona-context>` + "\nCheck w3"
	body, _ := json.Marshal(map[string]string{"text": quote, "client_msg_id": "proj-msg-1"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/alpha/messages", bytes.NewReader(body))
	req.Header.Set(RoleHeader, roleFull)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("project message status %d: %s", rec.Code, rec.Body.String())
	}
	// Delivering the message starts Alpha's real leader, which may replace the bound handle.
	alphaKey := projects.ProjectNodeKey(alpha.NodeKey)
	alphaNode, err := s.sessionTreeStore().SessionTreeGet(ctx, alphaKey.MachineID, alphaKey.SessionID)
	if err != nil || alphaNode == nil || alphaNode.ResumeHandle == "" {
		t.Fatalf("alpha manager node after message: %+v, %v", alphaNode, err)
	}
	mgrAlpha := alphaNode.ResumeHandle
	if err := s.checkSessionReference(ctx, "server", mgrAlpha, "server", "w3", sessiontree.ReferenceRead); err != nil {
		t.Fatalf("project @ mention did not grant read access to manager: %v", err)
	}
	// The real manager is an Assistant conversation: it reaches what the Assistant reaches (another project's
	// worker, Main) and starts work as the Assistant does, where a bare handle on the node above stayed fenced.
	for _, target := range []string{"w3", "main-chat", "unfiled"} {
		if err := s.checkSessionReference(ctx, "server", mgrAlpha, "server", target, sessiontree.ReferenceMessage); err != nil {
			t.Fatalf("project manager could not message %s as the Assistant does: %v", target, err)
		}
	}
	if err := s.requireUngovernedSession(ctx, "server", mgrAlpha, sessiontree.ReferenceSpawnDescendant); err != nil {
		t.Fatalf("project manager was refused the Assistant's starts: %v", err)
	}
	for _, tool := range []string{"task_plan", "agent_start", "conversation_new", "message_send"} {
		if err := s.projectToolRefusal(ctx, "server", mgrAlpha, tool); err != nil {
			t.Fatalf("project manager was refused %s: %v", tool, err)
		}
	}
	if err := s.requireUngovernedSession(ctx, "server", "w1", sessiontree.ReferenceSpawnDescendant); err == nil {
		t.Fatal("a project's worker was let start sessions outside tree_spawn")
	}
	// Grandchild below w2 (Alpha -> w2 -> gc) reports to its direct parent w2, not skipping to Alpha.
	if _, err := s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "server", ParentSessionID: "w2", MachineID: "server", SessionID: "gc",
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	beforeSends := len(f.sentOnce)
	f.mu.Unlock()
	rep := s.agentTool(ctx, "server", "gc", "tree_report", json.RawMessage(`{"kind":"progress","text":"Grandchild update"}`))
	if rep.IsError {
		t.Fatalf("grandchild tree_report failed: %s", resultText(rep))
	}
	f.mu.Lock()
	afterSends := len(f.sentOnce)
	f.mu.Unlock()
	if afterSends != beforeSends {
		t.Fatalf("grandchild tree_report skipped direct parent w2 and sent directly to project manager (%d -> %d)", beforeSends, afterSends)
	}

	// Moving a subtree to Unsorted preserves references inside it while dropping project access.
	subject := testProjectSubject(t, "session", runtimeListID("server", "w2"))
	if _, err := pstore.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		State: "held_out", Source: "user", Locked: true, UpdatedAt: time.Now(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	view, err := s.SessionTreeGet(ctx, "server", "w2")
	if err != nil || view.Node.ParentSessionID != "main-chat" || view.Projection.ProjectPath != "held_out" {
		t.Fatalf("held-out root did not move below Main: %+v, %v", view, err)
	}
	for _, tc := range []struct {
		from, to string
		allowed  bool
	}{
		{"w2", "gc", true},
		{"main-chat", "gc", true},
		{mgrAlpha, "gc", true}, // the manager keeps the Assistant's reach after the subtree leaves its project
		{"w2", mgrAlpha, false},
		{"w2", "main-chat", false},
	} {
		if err := s.checkSessionReference(ctx, "server", tc.from, "server", tc.to, sessiontree.ReferenceMessage); (err == nil) != tc.allowed {
			t.Errorf("message %s to %s, allowed=%v: %v", tc.from, tc.to, tc.allowed, err)
		}
	}
}

func TestSessionReferenceHandoverCarriesAllowlistAndGrants(t *testing.T) {
	s := New(Options{Hub: newFakeHub().withMachine(), Logf: testLogf(t)})
	ctx := t.Context()
	store := s.sessionTreeStore()
	if _, err := store.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "server", SessionID: "root"}); err != nil {
		t.Fatal(err)
	}
	pred, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "server", ParentSessionID: "root", SessionID: "pred"})
	if err != nil {
		t.Fatal(err)
	}
	sib, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "server", ParentSessionID: "root", SessionID: "sib"})
	if err != nil {
		t.Fatal(err)
	}
	rootKey := sessiontree.NodeKey{MachineID: "server", SessionID: "root"}
	predKey := sessiontree.KeyOf(pred)
	sibKey := sessiontree.KeyOf(sib)
	outsideKey := sessiontree.NodeKey{MachineID: "server", SessionID: "outside"}
	if dec, err := store.SessionTreeSetReferenceAllowlist(ctx, rootKey, predKey, []sessiontree.NodeKey{sibKey}); err != nil || dec != sessiontree.ReferenceAllowed {
		t.Fatalf("allow pred->sib: %v, %v", dec, err)
	}
	if dec, err := store.SessionTreeSetReferenceAllowlist(ctx, rootKey, sibKey, []sessiontree.NodeKey{predKey}); err != nil || dec != sessiontree.ReferenceAllowed {
		t.Fatalf("allow sib->pred: %v, %v", dec, err)
	}
	handleOutsideKey := sessiontree.NodeKey{MachineID: "server", SessionID: "outside-via-handle"}
	resumeHandle := "pred-live-handle"
	pred, err = store.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "server", Session: "pred", ResumeHandle: &resumeHandle,
	}, pred.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SessionTreeRecordUserReferences(ctx, predKey, "msg-1", []sessiontree.NodeKey{outsideKey}); err != nil {
		t.Fatal(err)
	}
	if err := store.SessionTreeRecordUserReferences(ctx, sessiontree.NodeKey{MachineID: "server", SessionID: resumeHandle}, "msg-2", []sessiontree.NodeKey{handleOutsideKey}); err != nil {
		t.Fatal(err)
	}
	yes := true
	hibernated, err := store.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "server", Session: "pred", HandoverPending: &yes, Hibernated: &yes,
	}, pred.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	succ, err := store.SessionTreeContinueNode(ctx, "server", "pred", hibernated.UpdatedAt, assistantwire.SessionTreeLaunchReservation{
		OperationID: "op-cont", Target: "succ", MachineCap: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.checkSessionReference(ctx, "server", succ.SessionID, "server", "sib", sessiontree.ReferenceMessage); err != nil {
		t.Fatalf("successor lost sibling allowlist: %v", err)
	}
	if err := s.checkSessionReference(ctx, "server", "sib", "server", succ.SessionID, sessiontree.ReferenceMessage); err != nil {
		t.Fatalf("sibling lost allowlist entry for successor: %v", err)
	}
	if err := s.checkSessionReference(ctx, "server", succ.SessionID, "server", "outside", sessiontree.ReferenceRead); err != nil {
		t.Fatalf("successor lost durable user @ read grant: %v", err)
	}
	if err := s.checkSessionReference(ctx, "server", succ.SessionID, "server", "outside-via-handle", sessiontree.ReferenceRead); err != nil {
		t.Fatalf("successor lost handle-keyed user @ read grant: %v", err)
	}
}

func TestSessionReferenceOutsideTreeReportsStillMerge(t *testing.T) {
	first := superviseSignal{Todo: "todo-1", Kind: sigReport, Key: "r1", Machine: "box", Session: "agent-a", Report: upReportQuestion, Detail: "First question"}
	second := superviseSignal{Todo: "todo-1", Kind: sigReport, Key: "r2", Machine: "box", Session: "agent-b", Report: upReportQuestion, Detail: "Second question"}
	merged := joinReports(first, second)
	if !strings.Contains(merged.Detail, "First question") || !strings.Contains(merged.Detail, "Second question") {
		t.Fatalf("outside-tree reports from two agents did not merge: %q", merged.Detail)
	}
	treeFirst := first
	treeFirst.ReferenceRecipient = sessiontree.NodeKey{MachineID: "box", SessionID: "parent"}
	treeSecond := second
	treeSecond.ReferenceRecipient = sessiontree.NodeKey{MachineID: "box", SessionID: "parent"}
	treeMerged := joinReports(treeFirst, treeSecond)
	if strings.Contains(treeMerged.Detail, "First question") {
		t.Fatalf("tree reports from different children should not merge across sources: %q", treeMerged.Detail)
	}
}

func TestSessionReferenceQuotedReadHonorsA2AConfigAndAssistantPrivacy(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "root-s1", Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "child-s1", Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "private-asst", Assistant: true, Status: proto.StatusIdle},
	)
	f.setSessions("box-b",
		proto.Session{MachineID: "box-b", SessionID: "remote-agent", Status: proto.StatusIdle},
	)
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{{Kind: "user", Text: "secret"}}}, nil
	})
	s := New(Options{Hub: f, Logf: testLogf(t)})
	ctx := t.Context()
	store := s.sessionTreeStore()
	if _, err := store.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "server", SessionID: "root-s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "server", ParentSessionID: "root-s1", SessionID: "child-s1"}); err != nil {
		t.Fatal(err)
	}
	childKey := sessiontree.NodeKey{MachineID: "server", SessionID: "child-s1"}
	if err := store.SessionTreeRecordUserReferences(ctx, childKey, "m1", []sessiontree.NodeKey{
		{MachineID: "box-b", SessionID: "remote-agent"},
		{MachineID: "server", SessionID: "private-asst"},
	}); err != nil {
		t.Fatal(err)
	}
	// Restrict A2A to "server" only; the @ grant for box-b must NOT bypass agents.a2a.machines.
	cfg := assistantwire.A2AConfig{Machines: []string{"server"}}
	if _, err := s.a2aRead(ctx, cfg, a2aRef{"server", "child-s1"}, a2aRef{"box-b", "remote-agent"}, 5); !errors.Is(err, errA2AUnavailable) {
		t.Fatalf("quoted read bypassed agents.a2a.machines: got %v, want errA2AUnavailable", err)
	}
	// An @ grant for an assistant conversation must NOT bypass assistant-conversation privacy on a2a_read.
	if _, err := s.a2aRead(ctx, cfg, a2aRef{"server", "child-s1"}, a2aRef{"server", "private-asst"}, 5); !errors.Is(err, errA2AReadAssistant) {
		t.Fatalf("quoted read bypassed assistant privacy on a2a_read: got %v, want errA2AReadAssistant", err)
	}
}

func TestSessionReferenceQueuedProjectReportRetiresAfterRefiling(t *testing.T) {
	ctx := t.Context()
	st := &eventStore{memStore: &memStore{}}
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "mgr-alpha", Status: proto.StatusWorking},
		proto.Session{MachineID: "server", SessionID: "mgr-beta", Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "worker-c", Status: proto.StatusIdle},
	)
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	pstore := s.projectStore()
	if err := pstore.InitializeProjectTree(ctx, "server", "main-chat"); err != nil {
		t.Fatal(err)
	}
	alpha, err := s.projects().CreateProjectWithManager(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "alpha", Name: "Alpha", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	beta, err := s.projects().CreateProjectWithManager(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "beta", Name: "Beta", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][3]string{{alpha.NodeKey, "mgr-alpha", alpha.MasterDirectionID.String()}, {beta.NodeKey, "mgr-beta", beta.MasterDirectionID.String()}} {
		if err := s.recordLeaderSession(ctx, pair[2], proto.Session{MachineID: "server", SessionID: pair[1]}, nil); err != nil {
			t.Fatal(err)
		}
		key := projects.ProjectNodeKey(pair[0])
		node, _ := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
		handle := pair[1]
		no := false
		if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: key.MachineID, Session: key.SessionID, Hibernated: &no, ResumeHandle: &handle,
		}, node.UpdatedAt); err != nil {
			t.Fatal(err)
		}
	}
	fileTo := func(pid assistantwire.ProjectID) {
		t.Helper()
		if err := s.registerSessionTreeRows(ctx, []proto.Session{{MachineID: "server", SessionID: "worker-c"}}); err != nil { // see fileSession above
			t.Fatal(err)
		}
		subject := testProjectSubject(t, "session", runtimeListID("server", "worker-c"))
		if _, err := pstore.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: pid, State: "assigned", Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	fileTo(alpha.ID)
	// Worker reports while Alpha's manager is busy, queuing a durable agent_events row.
	rep := s.agentTool(ctx, "server", "worker-c", "tree_report", json.RawMessage(`{"kind":"progress","text":"Sensitive Alpha report"}`))
	if rep.IsError {
		t.Fatalf("tree_report failed: %s", resultText(rep))
	}
	alphaKey := projects.ProjectNodeKey(alpha.NodeKey)
	// Delivery starts Alpha's real leader, which replaces the bound handle; address its current one.
	alphaManager := func() string {
		t.Helper()
		n, err := s.sessionTreeStore().SessionTreeGet(ctx, alphaKey.MachineID, alphaKey.SessionID)
		if err != nil || n == nil || n.ResumeHandle == "" {
			t.Fatalf("alpha manager node: %+v, %v", n, err)
		}
		return n.ResumeHandle
	}
	waiting, err := st.WaitingAgentEvents(ctx, alphaKey.MachineID, alphaKey.SessionID, 10)
	if err != nil || len(waiting) != 1 {
		t.Fatalf("expected 1 queued project report, got %d (%v)", len(waiting), err)
	}
	evID := waiting[0].ID

	// User refiles worker-c under Beta before Alpha goes idle.
	fileTo(beta.ID)
	idle := func(_, _ string, age time.Duration) agentevent.Target { return agentevent.Idle(age) }
	if _, err := s.flushAgentEventBatch(ctx, st, alphaKey.MachineID, alphaKey.SessionID, idle); err != nil {
		t.Fatalf("flushAgentEventBatch: %v", err)
	}
	f.mu.Lock()
	sends := len(f.sentOnce)
	f.mu.Unlock()
	if sends != 0 {
		t.Fatalf("retired project report was still delivered to former parent Alpha (%d sends)", sends)
	}
	remaining, err := st.WaitingAgentEvents(ctx, alphaKey.MachineID, alphaKey.SessionID, 10)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("retired project report remained queued: %d (%v)", len(remaining), err)
	}
	// show_event also refuses the retired report for Alpha's manager.
	if _, err := s.toolShowEvent(ctx, "server", alphaManager(), json.RawMessage(`{"id":"`+evID+`"}`)); err == nil {
		t.Fatal("former project manager could read retired report via show_event")
	}

	// Legacy pre-upgrade queued project child reports (plain event_key without tree-report| prefix)
	// recover source binding from session_tree_events when present, retire unverifiable reports, and
	// preserve identifiable system alerts (SessionTreeEventErrorFinal).
	fileTo(alpha.ID)
	legacyReportEv := proto.SessionTreeEvent{
		EventKey:   "ste_legacy_report",
		Kind:       proto.SessionTreeEventReport,
		ParentRef:  proto.EntityRef(alpha.NodeKey),
		NodeRef:    proto.SessionEntityRef("server", "worker-c"),
		ReportKind: "progress",
		Text:       "Legacy pre-upgrade report",
		CreatedAt:  time.Now().UTC(),
	}
	if err := s.sessionTreeStore().SessionTreeAddEvent(ctx, legacyReportEv); err != nil {
		t.Fatal(err)
	}
	legacyQueued, _, err := st.PutAgentEvent(ctx, db.AgentEvent{
		ID: newAgentEventID(), Machine: alphaKey.MachineID, Session: alphaKey.SessionID,
		Source: agentevent.SourceChildReport.String(), IdemKey: legacyReportEv.EventKey,
		Body: "Legacy pre-upgrade report", Queued: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.toolShowEvent(ctx, "server", alphaManager(), json.RawMessage(`{"id":"`+legacyQueued.ID+`"}`)); err != nil || got != "Legacy pre-upgrade report" {
		t.Fatalf("current parent could not read the legacy report: %q, %v", got, err)
	}
	unverifiableQueued, _, err := st.PutAgentEvent(ctx, db.AgentEvent{
		ID: newAgentEventID(), Machine: alphaKey.MachineID, Session: alphaKey.SessionID,
		Source: agentevent.SourceChildReport.String(), IdemKey: "legacy-missing-event-key",
		Body: "Unverifiable legacy report", Queued: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyAlertEv := proto.SessionTreeEvent{
		EventKey:  "ste_legacy_alert",
		Kind:      proto.SessionTreeEventErrorFinal,
		ParentRef: proto.EntityRef(alpha.NodeKey),
		NodeRef:   proto.SessionEntityRef("server", "worker-c"),
		Text:      "Worker failed permanently",
		CreatedAt: time.Now().UTC(),
	}
	if err := s.sessionTreeStore().SessionTreeAddEvent(ctx, legacyAlertEv); err != nil {
		t.Fatal(err)
	}
	legacyAlert, _, err := st.PutAgentEvent(ctx, db.AgentEvent{
		ID: newAgentEventID(), Machine: alphaKey.MachineID, Session: alphaKey.SessionID,
		Source: agentevent.SourceChildReport.String(), IdemKey: legacyAlertEv.EventKey,
		Body: "Worker failed permanently", Queued: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Refile worker-c to Beta before flushing Alpha: both legacy reports retire, while the system alert delivers.
	fileTo(beta.ID)
	if _, err := s.flushAgentEventBatch(ctx, st, alphaKey.MachineID, alphaKey.SessionID, idle); err != nil {
		t.Fatalf("flushAgentEventBatch legacy: %v", err)
	}
	f.mu.Lock()
	sends = len(f.sentOnce)
	var sentText string
	if sends > 0 {
		sentText, _ = f.sentOnce[sends-1]["text"].(string)
	}
	f.mu.Unlock()
	if sends != 1 || !strings.Contains(sentText, "Worker failed permanently") || strings.Contains(sentText, "Legacy pre-upgrade report") || strings.Contains(sentText, "Unverifiable legacy report") {
		t.Fatalf("expected only system alert delivered, got sends=%d text=%q", sends, sentText)
	}
	mgrAlpha := alphaManager()
	if _, err := s.toolShowEvent(ctx, "server", mgrAlpha, json.RawMessage(`{"id":"`+legacyQueued.ID+`"}`)); err == nil {
		t.Fatal("former project manager could read legacy refiled report via show_event")
	}
	if _, err := s.toolShowEvent(ctx, "server", mgrAlpha, json.RawMessage(`{"id":"`+unverifiableQueued.ID+`"}`)); err == nil {
		t.Fatal("project manager could read unverifiable legacy report via show_event")
	}
	if got, err := s.toolShowEvent(ctx, "server", mgrAlpha, json.RawMessage(`{"id":"`+legacyAlert.ID+`"}`)); err != nil || got != "Worker failed permanently" {
		t.Fatalf("project manager could not read legacy system alert via show_event: %q, %v", got, err)
	}

	// Post-activation race: worker-c is still under Alpha before activation, then gets refiled to Beta
	// during activation/readiness check before sending. Revalidation retires the report before send.
	fileTo(alpha.ID)
	rep2 := s.agentTool(ctx, "server", "worker-c", "tree_report", json.RawMessage(`{"kind":"progress","text":"Race window report"}`))
	if rep2.IsError {
		t.Fatalf("second tree_report failed: %s", resultText(rep2))
	}
	refileDuringActivation := func(_, _ string, age time.Duration) agentevent.Target {
		fileTo(beta.ID)
		return agentevent.Idle(age)
	}
	if _, err := s.flushAgentEventBatch(ctx, st, alphaKey.MachineID, alphaKey.SessionID, refileDuringActivation); err != nil {
		t.Fatalf("flushAgentEventBatch activation race: %v", err)
	}
	f.mu.Lock()
	sendsAfterRace := len(f.sentOnce)
	f.mu.Unlock()
	if sendsAfterRace != sends {
		t.Fatalf("report refiling during activation still delivered (%d -> %d sends)", sends, sendsAfterRace)
	}
}

func TestSessionReferenceHandoverCarriesAliasGrants(t *testing.T) {
	ctx := t.Context()
	devices := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"old-box": "new-box"}}}
	devices.add("new-box", "Computer")
	f := newFakeHub()
	f.treeLifecycle = true
	f.setSessions("new-box", proto.Session{MachineID: "new-box", SessionID: "pred", Status: proto.StatusIdle})
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"stopped": true}, nil
	})
	f.answerNode(DeviceSessionStart, func(machine string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{MachineID: machine, SessionID: "live-successor", Starting: true}}, nil
	})
	s := New(Options{Hub: f, Devices: devices, Logf: testLogf(t)})
	store := s.sessionTreeStore()
	if _, err := store.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "new-box", SessionID: "root"}); err != nil {
		t.Fatal(err)
	}
	pred, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		MachineID: "new-box", SessionID: "pred", ParentMachineID: "new-box", ParentSessionID: "root",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		MachineID: "new-box", SessionID: "hidden", ParentMachineID: "new-box", ParentSessionID: "root",
	}); err != nil {
		t.Fatal(err)
	}
	// The grant was recorded through the old computer ID.
	if err := store.SessionTreeRecordUserReferences(ctx,
		sessiontree.NodeKey{MachineID: "old-box", SessionID: "pred"},
		"m-alias",
		[]sessiontree.NodeKey{{MachineID: "old-box", SessionID: "hidden"}},
	); err != nil {
		t.Fatal(err)
	}
	yes := true
	handle := "pred"
	hibernated, err := store.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "new-box", Session: "pred", Hibernated: &yes, HandoverPending: &yes, ResumeHandle: &handle,
	}, pred.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	succ, err := s.treeHandover().FinishHandover(ctx, hibernated)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.checkSessionReference(ctx, "new-box", succ.SessionID, "new-box", "hidden", sessiontree.ReferenceRead); err != nil {
		t.Fatalf("successor lost alias-keyed user @ read grant after handover: %v", err)
	}
	if err := s.checkSessionReference(ctx, "new-box", succ.SessionID, "new-box", "hidden", sessiontree.ReferenceMessage); err == nil {
		t.Fatal("handover expanded the alias-keyed read grant to message access")
	}
}

func TestProjectLeaderSessionNodeAndDriftedHandleAccess(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "agy-leader-new", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "agy-leader-old", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "worker-child", Status: proto.StatusIdle},
	)
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	if err := st.PutSetting(ctx, settingsKey, Settings{MachineID: "server", Main: "main-chat"}); err != nil {
		t.Fatal(err)
	}
	if err := s.projectStore().InitializeProjectTree(ctx, "server", "main-chat"); err != nil {
		t.Fatal(err)
	}
	alpha, err := s.projects().CreateProjectWithManager(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "alpha",
			Name:              "Alpha",
			Status:            "active",
			MasterDirectionID: "agy-leader-new",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recordLeaderSession(ctx, "agy-leader-new", proto.Session{MachineID: "server", SessionID: "agy-leader-new"}, nil); err != nil {
		t.Fatal(err)
	}
	alphaKey := projects.ProjectNodeKey(alpha.NodeKey)
	projNode, err := s.sessionTreeStore().SessionTreeGet(ctx, alphaKey.MachineID, alphaKey.SessionID)
	if err != nil || projNode == nil {
		t.Fatalf("alpha project node missing: %+v, %v", projNode, err)
	}
	// Simulate drifted resume_handle pointing to the old leader session.
	stale := "agy-leader-old"
	no := false
	rm := wireids.MachineID("server")
	if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: alphaKey.MachineID, Session: alphaKey.SessionID, Hibernated: &no, ResumeHandle: &stale, RuntimeMachine: &rm,
	}, projNode.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	// Simulate both the active leader and a regular worker filed as depth-2 kind=session rows under pn_...
	now := time.Now().UTC()
	for _, sid := range []string{"agy-leader-new", "worker-child"} {
		child := proto.SessionTreeNode{
			MachineID:       "server",
			SessionID:       sid,
			ParentMachineID: alphaKey.MachineID,
			ParentSessionID: alphaKey.SessionID,
			RootMachineID:   "server",
			RootSessionID:   "main-chat",
			Depth:           2,
			Kind:            proto.SessionTreeKindSession,
			State:           proto.SessionTreeStateActive,
			Observed:        true,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if _, err := s.nodeGraph().UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(child, false)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.nodeGraph().PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID("server", sid),
			Dst:    nodegraphwire.SessionNodeID(alphaKey.MachineID, alphaKey.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Active project leader is allowed both project tools and messaging Main (conversation_send).
	for _, tool := range []string{"task_plan", "agent_start", "task_spawn", "conversation_new", "message_send"} {
		if err := s.projectToolRefusal(ctx, "server", "agy-leader-new", tool); err != nil {
			t.Fatalf("active project leader refused %s: %v", tool, err)
		}
	}
	if err := s.checkSessionReference(ctx, "server", "agy-leader-new", "server", "main-chat", sessiontree.ReferenceMessage); err != nil {
		t.Fatalf("active project leader blocked from messaging main: %v", err)
	}

	// Regular project child worker stays isolated on both paths.
	for _, tool := range []string{"task_plan", "agent_start", "task_spawn", "conversation_new", "message_send"} {
		if err := s.projectToolRefusal(ctx, "server", "worker-child", tool); err == nil {
			t.Fatalf("regular project worker was allowed %s", tool)
		}
	}
	if err := s.checkSessionReference(ctx, "server", "worker-child", "server", "main-chat", sessiontree.ReferenceMessage); err == nil {
		t.Fatal("regular project worker was allowed to message main")
	}

	// Reconciliation repairs the drifted resume_handle back to the active leader.
	if err := s.reconcileProjectManagers(ctx); err != nil {
		t.Fatalf("reconcileProjectManagers: %v", err)
	}
	repaired, err := s.sessionTreeStore().SessionTreeGet(ctx, alphaKey.MachineID, alphaKey.SessionID)
	if err != nil || repaired == nil {
		t.Fatalf("repaired project node missing: %+v, %v", repaired, err)
	}
	if repaired.ResumeHandle != "agy-leader-new" {
		t.Fatalf("repaired ResumeHandle = %q, want agy-leader-new", repaired.ResumeHandle)
	}
}
