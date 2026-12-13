package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// linkHostChildren links a child to its agent parent when that parent has a listed session, leaves a child without a
// listed ancestor alone, never makes two rows each other's side, and never links a pane to another host's. An Orca
// worker is no side (linkOrcaWorkers lists it as its coordinator's child).
func TestLinkHostChildren(t *testing.T) {
	pane := func(id string) string { return host.PaneRef{Kind: host.HerdrCore, ID: id}.String() }
	orca := func(id string) string { return host.PaneRef{Kind: host.Orca, ID: id}.String() }
	agent := func(paneID, parent string) host.Agent {
		a := host.Agent{PaneID: pane(paneID)}
		if parent != "" {
			a.ParentPaneID = pane(parent)
		}
		return a
	}
	list := []proto.Session{
		{SessionID: "lead", PaneID: pane("t1")},
		{SessionID: "child", PaneID: pane("t3")},
		{SessionID: "orphan", PaneID: pane("t4")},
		{SessionID: "loop-a", PaneID: pane("t5")},
		{SessionID: "loop-b", PaneID: pane("t6")},
		{SessionID: "kept", PaneID: pane("t7")},
		{SessionID: "orca-worker", PaneID: orca("t8")},
		{SessionID: "orca-other-host", PaneID: orca("t10")},
		{SessionID: "orca-lead", PaneID: orca("t11")},
	}
	list[5].SetParentAgentID("already")
	agents := map[string]host.Agent{
		"lead":   agent("t1", ""),
		"child":  agent("t3", "t1"),
		"orphan": agent("t4", "t9"), // t9 has no listed session
		"loop-a": agent("t5", "t6"),
		"loop-b": agent("t6", "t5"),
		"kept":   agent("t7", "t1"),
		// An Orca worker names its coordinator in Orca's panes, which links no side; nor does a herdr-core pane with the
		// same id, which is another pane.
		"orca-worker":     {PaneID: orca("t8"), ParentPaneID: orca("t11")},
		"orca-other-host": {PaneID: orca("t10"), ParentPaneID: orca("t1")},
		"orca-lead":       {PaneID: orca("t11")},
	}
	linkHostChildren(list, agents)
	got := map[string]string{}
	for i := range list {
		got[list[i].SessionID] = list[i].ParentAgentID()
	}
	want := map[string]string{"lead": "", "child": "lead", "orphan": "", "loop-a": "", "loop-b": "", "kept": "already",
		"orca-worker": "", "orca-other-host": "", "orca-lead": ""}
	for id, parent := range want {
		if got[id] != parent {
			t.Errorf("%s parent_agent_id = %q, want %q", id, got[id], parent)
		}
	}
}

// A pane no listed ancestor pane claims falls back to the session its starter declared: a lead with no terminal in the
// host (one in classic herdr) names its own session. The pane parent wins, a declared parent must be listed and other
// than the pane's own session, a declared loop links one side only, and an Orca pane's declaration is ignored.
func TestLinkHostChildrenDeclaredParent(t *testing.T) {
	pane := func(id string) string { return host.PaneRef{Kind: host.HerdrCore, ID: id}.String() }
	list := []proto.Session{
		{SessionID: "lead", PaneID: "wA:p1"}, // a classic herdr pane: no herdr-core terminal to be a parent
		{SessionID: "worker", PaneID: pane("t2")},
		{SessionID: "hc-lead", PaneID: pane("t3")},
		{SessionID: "both", PaneID: pane("t4")},
		{SessionID: "gone", PaneID: pane("t5")},
		{SessionID: "self", PaneID: pane("t6")},
		{SessionID: "loop-a", PaneID: pane("t7")},
		{SessionID: "loop-b", PaneID: pane("t8")},
		{SessionID: "orca", PaneID: host.PaneRef{Kind: host.Orca, ID: "t9"}.String()},
		{SessionID: "grandchild", PaneID: pane("t10")},
		{SessionID: "lead", PaneID: pane("t11")}, // the same id listed twice: still its own session
		{SessionID: "tree-child", PaneID: pane("t12"), ParentSessionID: "worker"},
		{SessionID: "asking", PaneID: pane("t13")},
	}
	list[len(list)-1].SetAskingParentSessionID("worker")
	agents := map[string]host.Agent{
		"lead":       {PaneID: "wA:p1"},
		"worker":     {PaneID: pane("t2"), ParentSessionID: "lead"},
		"hc-lead":    {PaneID: pane("t3")},
		"both":       {PaneID: pane("t4"), ParentPaneID: pane("t3"), ParentSessionID: "lead"},
		"gone":       {PaneID: pane("t5"), ParentSessionID: "not-listed"},
		"self":       {PaneID: pane("t6"), ParentSessionID: "self"},
		"loop-a":     {PaneID: pane("t7"), ParentSessionID: "loop-b"},
		"loop-b":     {PaneID: pane("t8"), ParentSessionID: "loop-a"},
		"orca":       {PaneID: host.PaneRef{Kind: host.Orca, ID: "t9"}.String(), ParentSessionID: "lead"},
		"grandchild": {PaneID: pane("t10"), ParentSessionID: "worker"},
		"tree-child": {PaneID: pane("t12"), ParentSessionID: "lead"},
		"asking":     {PaneID: pane("t13"), ParentSessionID: "lead"},
	}
	agents["lead"] = host.Agent{PaneID: pane("t11"), ParentSessionID: "lead"}
	linkHostChildren(list, agents)
	got := map[string]string{}
	for i := range list {
		got[list[i].SessionID] = list[i].ParentAgentID()
	}
	want := map[string]string{"lead": "", "worker": "lead", "hc-lead": "", "both": "hc-lead", "gone": "", "self": "",
		"loop-a": "loop-b", "loop-b": "", "orca": "", "grandchild": "worker",
		"tree-child": "", "asking": ""}
	for id, parent := range want {
		if got[id] != parent {
			t.Errorf("%s parent_agent_id = %q, want %q", id, got[id], parent)
		}
	}
	for i := range list {
		if list[i].ParentAgentID() != "" && !list[i].AgentIntroduced() {
			t.Errorf("%s linked under %q but not agent-introduced", list[i].SessionID, list[i].ParentAgentID())
		}
	}
}

// fromTerminal reads the declared parent session from the terminal's persona.parent_session label.
func TestFromTerminalDeclaredParentSession(t *testing.T) {
	tm := herdrcore.Terminal{Address: "t2", Labels: map[string]string{hcParentSessionLabel: " lead-session "}}
	if a := fromTerminal(tm); a.ParentSessionID != "lead-session" || a.ParentPaneID != "" {
		t.Fatalf("fromTerminal = parent session %q, parent pane %q", a.ParentSessionID, a.ParentPaneID)
	}
	if a := fromTerminal(herdrcore.Terminal{Address: "t3"}); a.ParentSessionID != "" {
		t.Fatalf("unlabelled terminal declared parent session %q", a.ParentSessionID)
	}
}
