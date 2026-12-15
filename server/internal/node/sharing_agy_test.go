package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func listAgyShareCompanion(n *Node, session, incarnation string) {
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready, companion.hello.Runtime = true, agyRuntimeID
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: session, Agent: agyAgent}})
	if incarnation != "" {
		n.state.put(session, sessionState{Incarnation: incarnation})
	}
}

func agyFullTestFile(t *testing.T, root, id, contents string) string {
	t.Helper()
	file := filepath.Join(root, "brain", id, filepath.FromSlash(agyFullTranscriptPath))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, file, contents)
	return file
}

func shareProjectionCall(t *testing.T, n *Node, req devicewire.ShareProjectionRequest) devicewire.ShareProjection {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := n.shareProjection(context.Background(), raw)
	if err != nil {
		t.Fatalf("shareProjection error: %v", err)
	}
	return got
}

func TestShareProjectionAgyCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: home, state: newState()}

	const (
		cliConvID    = "a0000000-0000-4000-8000-000000000001"
		cliSessionID = "agy-" + cliConvID
		inc          = "synthetic-incarnation-1"
	)

	turn1 := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nSynthetic prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic answer one"}`,
	}, "\n") + "\n"
	cliPath := agyFullTestFile(t, n.agyDataRoot(), cliConvID, turn1)
	listAgyShareCompanion(n, cliSessionID, inc)

	// 1. Companion CLI session ID (agy-<uuid>) resolves transcript_full.jsonl under ~/.gemini/antigravity-cli.
	first := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   cliSessionID,
		Incarnation: inc,
	})
	if !first.Complete || first.Frontier.Adapter != "agy-jsonl.v1" || len(first.Messages) != 1 || first.Messages[0].Message.Text != "Synthetic answer one" {
		t.Fatalf("companion CLI projection: %+v", first)
	}

	// 3. CLI append + post-frontier rewind + same-length rewrite.
	turn2 := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Synthetic answer two"}` + "\n"
	agyTestAppend(t, cliPath, turn2)
	second := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   cliSessionID,
		Incarnation: inc,
		Previous:    &first.Frontier,
	})
	if !second.Complete || len(second.Messages) != 2 || second.Messages[1].FirstSeen < first.Frontier.EOF {
		t.Fatalf("appended CLI projection: %+v", second)
	}
	agyTestAppend(t, cliPath, `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Rewound answer"}`+"\n")
	rewound := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   cliSessionID,
		Incarnation: inc,
		Previous:    &second.Frontier,
	})
	if rewound.Complete || rewound.Reason != "branch_changed" {
		t.Fatalf("expected branch_changed on CLI rewind, got: %+v", rewound)
	}
	rawBytes, err := os.ReadFile(cliPath)
	if err != nil {
		t.Fatal(err)
	}
	rawBytes[15] = 'X'
	if err := os.WriteFile(cliPath, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rewritten := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   cliSessionID,
		Incarnation: inc,
		Previous:    &second.Frontier,
	})
	if rewritten.Complete || rewritten.Reason != "source_changed" {
		t.Fatalf("expected source_changed on CLI rewrite, got: %+v", rewritten)
	}

	// 4. Inspect recovers recorded incarnation; non-inspect mismatch returns source_changed.
	const convID2 = "a0000000-0000-4000-8000-000000000002"
	const sessionID2 = "agy-" + convID2
	agyFullTestFile(t, n.agyDataRoot(), convID2, turn1)
	listAgyShareCompanion(n, sessionID2, "recorded-inc")
	inspected := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		Inspect:     true,
		SessionID:   sessionID2,
		Incarnation: "probe-inc",
	})
	if !inspected.Complete || inspected.Frontier.Incarnation != "recorded-inc" {
		t.Fatalf("inspect did not recover recorded incarnation: %+v", inspected)
	}
	mismatch := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   sessionID2,
		Incarnation: "wrong-inc",
	})
	if mismatch.Complete || mismatch.Reason != "source_changed" {
		t.Fatalf("expected source_changed on incarnation mismatch, got: %+v", mismatch)
	}

	// 5. Live herdr pane running agy CLI resolves via agyConversation + extra multi-account root.
	const paneConvID = "a0000000-0000-4000-8000-000000000003"
	extraRoot := filepath.Join(t.TempDir(), "account-2")
	agyFullTestFile(t, extraRoot, paneConvID, turn1)
	n.agyRoots.extra = []string{extraRoot}
	agent := host.Agent{
		Agent:  agyAgent,
		PaneID: agyTestPane,
		AgentSession: &host.AgentSession{
			Source: "herdr:antigravity_cli",
			Agent:  agyAgent,
			Kind:   "id",
			Value:  paneConvID,
		},
	}
	paneSessionID := otherSession(agent)
	n.agents = map[string]host.Agent{paneSessionID: agent}
	n.hostAgents = map[string][]host.Agent{"herdr": {agent}}

	paneProj := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{
		SessionID:   paneSessionID,
		Incarnation: "pane-inc",
		Inspect:     true,
	})
	if !paneProj.Complete || paneProj.Frontier.Adapter != "agy-jsonl.v1" || len(paneProj.Messages) != 1 || paneProj.Messages[0].Message.Text != "Synthetic answer one" {
		t.Fatalf("live agy pane projection: %+v", paneProj)
	}

	overrideCLI := filepath.Join(t.TempDir(), "custom-cli")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", overrideCLI)
	const overrideCLIID = "a0000000-0000-4000-8000-000000000020"
	agyFullTestFile(t, overrideCLI, overrideCLIID, turn1)
	listAgyShareCompanion(n, "agy-"+overrideCLIID, "inc")
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "agy-" + overrideCLIID, Incarnation: "inc"}); !got.Complete {
		t.Fatalf("ANTIGRAVITY_CLI_CONFIG_DIR override failed: %+v", got)
	}
}

func TestShareAgyDirectPaneReceipt(t *testing.T) {
	agent := agyRow(agyTestPane, hookConvA)
	node := agyNode(t, map[string][]host.Agent{host.Herdr: {agent}})
	node.state = newState()
	session := otherSession(agent)
	agyFullTestFile(t, node.agyDataRoot(), hookConvA, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","content":"Answer"}`+"\n")
	if _, err := node.creationResult(&proto.Session{SessionID: session, PaneID: agyTestPane, Starting: true}, nil, "", "creation", "inc"); err != nil {
		t.Fatal(err)
	}
	state, ok := node.state.get(session)
	if !ok || state.CreationConversation != hookConvA {
		t.Fatalf("missing creation conversation: %+v", state)
	}
	request := devicewire.ShareProjectionRequest{SessionID: session, Incarnation: "inc", AgyConversation: state.CreationConversation}
	if got := shareProjectionCall(t, node, request); !got.Complete || got.AgyConversation != hookConvA {
		t.Fatalf("direct pane projection: %+v", got)
	}
}

func TestShareAgyPinsFirstResolvedCreationBeforeProjection(t *testing.T) {
	agent := agyRow(agyTestPane, "")
	node := agyNode(t, map[string][]host.Agent{host.Herdr: {agent}})
	node.state = newState()
	session := otherSession(agent)
	if _, err := node.creationResult(&proto.Session{SessionID: session, PaneID: agyTestPane, Starting: true}, nil, "", "creation", "inc"); err != nil {
		t.Fatal(err)
	}
	node.bindAgyCreation(session, agyTestPane, "other", "inc", hookConvB)
	node.bindAgyCreation(session, agyTestPane, "creation", "other", hookConvB)
	if row, ok := node.state.get(session); !ok || row.CreationConversation != "" {
		t.Fatalf("unresolved creation changed: %+v", row)
	}
	for _, conversation := range []string{hookConvA, hookConvB} {
		agyFullTestFile(t, node.agyDataRoot(), conversation, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","content":"Answer"}`+"\n")
		next := agyRow(agyTestPane, conversation)
		node.agents[session] = next
		node.hostAgents[host.Herdr] = []host.Agent{next}
		if got := node.agyConversation(session, agyTestPane); got != conversation {
			t.Fatalf("resolved %q, want %q", got, conversation)
		}
		if row, _ := node.state.get(session); row.CreationConversation != hookConvA {
			t.Fatalf("creation followed the pane: %+v", row)
		}
	}
	got := shareProjectionCall(t, node, devicewire.ShareProjectionRequest{SessionID: session, Incarnation: "inc", BindPane: true})
	if got.Complete || got.Reason != "source_changed" || len(got.Messages) != 0 {
		t.Fatalf("first projection followed a resumed pane: %+v", got)
	}
}

func TestShareProjectionAgyPaneRequiresClaimedConversation(t *testing.T) {
	agent := agyRow(agyTestPane, hookConvA)
	node := agyNode(t, map[string][]host.Agent{host.Herdr: {agent}})
	node.state = newState()
	session := otherSession(agent)
	node.state.put(session, sessionState{CreationID: "creation", Incarnation: "inc"})
	for _, conversation := range []string{hookConvA, hookConvB} {
		agyFullTestFile(t, node.agyDataRoot(), conversation, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","content":"Answer"}`+"\n")
	}
	request := devicewire.ShareProjectionRequest{SessionID: session, Incarnation: "inc", ClaimCreationID: "creation"}
	claim := shareProjectionCall(t, node, request)
	if !claim.Complete || !claim.ReceiptVerified || claim.AgyConversation != hookConvA {
		t.Fatalf("claim did not identify its conversation: %+v", claim)
	}
	request.ClaimCreationID = ""
	if got := shareProjectionCall(t, node, request); got.Complete || got.Reason != "source_changed" || len(got.Messages) != 0 {
		t.Fatalf("unbound pane projection: %+v", got)
	}
	request.BindPane = true
	if got := shareProjectionCall(t, node, request); !got.Complete || got.AgyConversation != hookConvA {
		t.Fatalf("legacy pane projection: %+v", got)
	}
	request.BindPane = false
	request.AgyConversation = claim.AgyConversation
	if got := shareProjectionCall(t, node, request); !got.Complete || got.AgyConversation != hookConvA {
		t.Fatalf("bound pane projection: %+v", got)
	}
	other := agyRow(agyTestPane, hookConvB)
	node.agents[session] = other
	node.hostAgents[host.Herdr] = []host.Agent{other}
	for _, previous := range []*devicewire.ShareFrontier{nil, &claim.Frontier} {
		request.Previous = previous
		if got := shareProjectionCall(t, node, request); got.Complete || got.Reason != "source_changed" || len(got.Messages) != 0 {
			t.Fatalf("pane followed another conversation: %+v", got)
		}
	}
}

func TestShareProjectionAgyCompanionRequiresListedState(t *testing.T) {
	const session = "agy-" + hookConvA
	for _, name := range []string{"disk_only", "unlisted", "missing_state", "empty_incarnation", "pane_alias", "assistant"} {
		t.Run(name, func(t *testing.T) {
			node := agyNode(t, map[string][]host.Agent{})
			node.state = newState()
			agyFullTestFile(t, node.agyDataRoot(), hookConvA, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","content":"Private"}`+"\n")
			if name != "disk_only" && name != "unlisted" {
				listAgyShareCompanion(node, session, "")
			}
			switch name {
			case "unlisted":
				node.state.put(session, sessionState{Incarnation: "inc"})
			case "empty_incarnation":
				node.state.put(session, sessionState{Launcher: agyAgent})
			case "pane_alias":
				node.state.put(session, sessionState{Incarnation: "inc"})
				agent := agyRow(agyTestPane, hookConvA)
				node.agents[otherSession(agent)] = agent
				node.hostAgents[host.Herdr] = []host.Agent{agent}
			case "assistant":
				node.state.put(session, sessionState{Incarnation: "inc", RuntimeAssistant: true})
			}
			for _, inspect := range []bool{true, false} {
				got := shareProjectionCall(t, node, devicewire.ShareProjectionRequest{SessionID: session, Incarnation: "inc", Inspect: inspect})
				if got.Complete || got.Reason == "" || got.AgyConversation != "" || len(got.Messages) != 0 {
					t.Fatalf("unverified conversation projected (inspect=%v): %+v", inspect, got)
				}
			}
		})
	}
}

func TestShareProjectionAgyRefusals(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: home, state: newState()}

	turn := `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic answer"}` + "\n"

	// 1. Compact transcript.jsonl ONLY (no transcript_full.jsonl) fails as source_incomplete.
	const compactCLIID = "b0000000-0000-4000-8000-000000000001"
	agyTestFile(t, n.agyDataRoot(), compactCLIID, turn)
	listAgyShareCompanion(n, "agy-"+compactCLIID, "inc-1")
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "agy-" + compactCLIID, Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("compact-only CLI transcript accepted: %+v", got)
	}
	// 2. transcript_full.jsonl containing truncated_fields fails as source_incomplete.
	const truncatedID = "b0000000-0000-4000-8000-000000000002"
	listAgyShareCompanion(n, "agy-"+truncatedID, "inc-1")
	agyFullTestFile(t, n.agyDataRoot(), truncatedID,
		`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Clipped","truncated_fields":["content"]}`+"\n")
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "agy-" + truncatedID, Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("truncated transcript_full accepted: %+v", got)
	}

	// 3. Symlinked transcript_full.jsonl fails as source_unsupported.
	const symlinkID = "b0000000-0000-4000-8000-000000000003"
	listAgyShareCompanion(n, "agy-"+symlinkID, "inc-1")
	compactFile := agyTestFile(t, n.agyDataRoot(), symlinkID, turn)
	symlinkFull := filepath.Join(filepath.Dir(compactFile), "transcript_full.jsonl")
	if err := os.Symlink(compactFile, symlinkFull); err != nil {
		t.Fatal(err)
	}
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "agy-" + symlinkID, Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("symlinked transcript_full accepted: %+v", got)
	}

	// 5. Unknown runtime session ID remains source_unsupported.
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: "opencode-synthetic-1", Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("unknown runtime accepted: %+v", got)
	}

	// 6. Scoped node denies unscoped agy CLI records as source_unsupported.
	const scopedID = "b0000000-0000-4000-8000-000000000005"
	agyFullTestFile(t, n.agyDataRoot(), scopedID, turn)
	scoped := &Node{home: home, state: newState(), sessionScope: &nodeSessionScope{dir: t.TempDir()}}
	if got := shareProjectionCall(t, scoped, devicewire.ShareProjectionRequest{SessionID: "agy-" + scopedID, Incarnation: "inc-1"}); got.Complete || got.Reason != "source_unsupported" {
		t.Fatalf("scoped node exposed agy CLI transcript: %+v", got)
	}
	// 7. Live agy pane with unresolved conversation fails as source_incomplete.
	unresolved := host.Agent{Agent: agyAgent, PaneID: "w2:p2"}
	unresolvedID := otherSession(unresolved)
	n.agents = map[string]host.Agent{unresolvedID: unresolved}
	n.hostAgents = map[string][]host.Agent{"herdr": {unresolved}}
	if got := shareProjectionCall(t, n, devicewire.ShareProjectionRequest{SessionID: unresolvedID, Incarnation: "inc-1"}); got.Complete || got.Reason != "source_incomplete" {
		t.Fatalf("unresolved agy pane: %+v", got)
	}
}
