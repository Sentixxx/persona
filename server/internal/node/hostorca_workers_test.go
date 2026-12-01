package node

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// orcaWorker is a worktree.ps agent row of a worker its coordinator in pane coordinator dispatched (parentPaneKey).
func orcaWorker(paneKey, coordinator, agentType, state string) map[string]any {
	row := orcarttest.Agent(paneKey, agentType, state)
	row["parentPaneKey"] = coordinator
	return row
}

// Orca's workers fold under the coordinator Orca names for them (#4575): each worker's row names its coordinator's
// session in parent_agent_id, siblings name the same one and a worker a worker dispatched names that worker. A worker
// whose coordinator is not listed here, and a row left from an earlier agent in the pane, link nothing. A worker stays
// what it was: no subagent, no parent session.
func TestOrcaWorkersFoldUnderTheirCoordinator(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	ids := []string{sidA, sidB, sidC, sidD, sidE, sidF}
	for i, id := range ids {
		writeTranscript(t, home, orcaCwd, id, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
		writeClaudePID(t, home, 5000+i, id)
	}
	o.SetTerminals(
		orcaTerm("term_1", "tab1", "leaf1", "claude"), // the coordinator
		orcaTerm("term_2", "tab2", "leaf2", "claude"), // two of its workers
		orcaTerm("term_3", "tab2", "leaf3", "claude"),
		orcaTerm("term_4", "tab3", "leaf4", "claude"), // a worker the first worker dispatched
		orcaTerm("term_5", "tab4", "leaf5", "claude"), // a worker of a coordinator not listed here
		orcaTerm("term_6", "tab5", "leaf6", "claude"), // a new claude in a pane whose row is an earlier worker's
	)
	stale := orcaWorker("tab5:leaf6", "tab1:leaf1", "claude", "done")
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "claude", "working"),
		orcaWorker("tab2:leaf2", "tab1:leaf1", "claude", "working"),
		orcaWorker("tab2:leaf3", "tab1:leaf1", "claude", "waiting"),
		orcaWorker("tab3:leaf4", "tab2:leaf2", "claude", "working"),
		orcaWorker("tab4:leaf5", "tab9:leaf9", "claude", "done"),
		stale,
	))
	for i, pane := range []string{"tab1:leaf1", "tab2:leaf2", "tab2:leaf3", "tab3:leaf4", "tab4:leaf5"} {
		procs.set(pane, orcaProc{pid: 5000 + i, agent: "claude"})
	}
	// Started after the row was last updated (updatedAt 1): the row is the earlier agent's.
	procs.set("tab5:leaf6", orcaProc{pid: 5005, agent: "claude", start: time.Now()})

	m := byID(listSessions(t, n))
	want := map[string]string{sidA: "", sidB: sidA, sidC: sidA, sidD: sidB, sidE: "", sidF: ""}
	for id, parent := range want {
		s, ok := m[id]
		if !ok {
			t.Fatalf("%s not listed: %v", id, ids)
		}
		if s.ParentAgentID() != parent {
			t.Errorf("%s (%s) parent_agent_id = %q, want %q", id, s.PaneID, s.ParentAgentID(), parent)
		}
		if s.IsSubagent || s.ParentSessionID != "" || s.RootSessionID != "" {
			t.Errorf("%s became a subagent: %+v", id, s)
		}
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
}

// A coordinator's pane is the node's key for it: a terminal this host made that Orca re-keyed since (#5547) is the
// key it was made under. A row naming its own pane, an empty or null field, and an Orca that leaves the field out name
// no coordinator.
func TestOrcaWorkerParentPane(t *testing.T) {
	term := func(tab, leaf string) orcart.Terminal { return orcart.Terminal{Handle: "h", TabID: tab, LeafID: leaf} }
	view := func(rows ...orcart.AgentRow) *orcaView {
		v := &orcaView{procsKnown: true, procs: map[string][]orcaProc{}, rows: map[string]orcart.AgentRow{},
			rekeyed: map[string]string{"tab1:leaf1": "pty:wt@@1"}}
		for _, r := range rows {
			v.rows[r.PaneKey] = r
			v.procs[r.PaneKey] = []orcaProc{{pid: 1, agent: "claude"}}
		}
		return v
	}
	row := func(pane, parent string) orcart.AgentRow {
		return orcart.AgentRow{PaneKey: pane, ParentPaneKey: parent, AgentType: "claude", State: "working"}
	}
	v := view(row("tab2:leaf2", "pty:wt@@1"), row("tab3:leaf3", "tab3:leaf3"), row("tab4:leaf4", "tab2:leaf2"))
	for _, c := range []struct {
		term orcart.Terminal
		want string
	}{
		{term("tab2", "leaf2"), "orca:tab1:leaf1"}, // its coordinator was re-keyed
		{term("tab3", "leaf3"), ""},                // itself
		{term("tab4", "leaf4"), "orca:tab2:leaf2"},
	} {
		if a := v.agent(c.term); a.Agent != "claude" || a.ParentPaneID != c.want {
			t.Errorf("%s: ParentPaneID %q, want %q (%+v)", c.term.PaneKey(), a.ParentPaneID, c.want, a)
		}
	}
	for _, raw := range []string{
		`{"paneKey":"tab5:leaf5","agentType":"claude","state":"working"}`, // an Orca before the field
		`{"paneKey":"tab5:leaf5","parentPaneKey":null,"agentType":"claude","state":"working"}`,
		`{"paneKey":"tab5:leaf5","parentPaneKey":"","agentType":"claude","state":"working"}`,
	} {
		var r orcart.AgentRow
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		if a := view(r).agent(term("tab5", "leaf5")); a.Agent != "claude" || a.ParentPaneID != "" {
			t.Errorf("%s: ParentPaneID %q", raw, a.ParentPaneID)
		}
	}
}
