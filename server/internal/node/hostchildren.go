package node

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// linkHostChildren draws each session running in a host's pane that another pane started under the session of the
// nearest listed ancestor pane (host.Agent.ParentPaneID): a herdr-core terminal another terminal started (its
// terminal.parent). They are side sessions (ParentAgentID): each keeps its own state, unread and sends, and the
// manager folds it under that session's row. A chain with no listed agent session above it (another machine's
// terminal, or only shells) links nothing, and a loop links nothing. Pane ids carry their host (host.PaneRef), so a
// pane never links across hosts. An Orca worker its coordinator dispatched (worktree.ps's parentPaneKey) is no side:
// linkOrcaWorkers lists it as its coordinator's child (orcaworkers.go, #25242).
//
// A pane no listed ancestor pane claims falls back to the session its starter declared (host.Agent.ParentSessionID):
// a lead with no terminal in the host (one in classic herdr, for instance) cannot be the worker's terminal.parent, so
// it names its own session instead. That links only to a listed session other than the pane's own, and never into a
// loop.
func linkHostChildren(list []proto.Session, agents map[string]host.Agent) {
	if len(list) == 0 || len(agents) == 0 {
		return
	}
	parent := make(map[string]string, len(agents))
	declared := map[string]string{}
	for _, a := range agents {
		if a.PaneID != "" && a.ParentPaneID != "" && host.ParsePane(a.ParentPaneID).Kind != host.Orca {
			parent[a.PaneID] = a.ParentPaneID
		}
		if a.PaneID != "" && a.ParentSessionID != "" && host.ParsePane(a.PaneID).Kind != host.Orca {
			declared[a.PaneID] = a.ParentSessionID
		}
	}
	linkPaneParents(list, parent)
	linkDeclaredParents(list, declared)
}

// linkPaneParents draws each listed pane under the session of its nearest listed ancestor pane (parent: pane -> the
// pane that started it).
func linkPaneParents(list []proto.Session, parent map[string]string) {
	if len(parent) == 0 {
		return
	}
	byPane := make(map[string]int, len(list))
	for i := range list {
		if list[i].PaneID == "" {
			continue
		}
		if _, ok := byPane[list[i].PaneID]; !ok {
			byPane[list[i].PaneID] = i
		}
	}
	for i := range list {
		s := &list[i]
		if s.PaneID == "" || s.ParentAgentID() != "" || loopsBack(s.PaneID, parent) {
			continue
		}
		seen := map[string]bool{s.PaneID: true}
		for p := parent[s.PaneID]; p != "" && !seen[p]; p = parent[p] {
			seen[p] = true
			if j, ok := byPane[p]; ok && j != i {
				s.SetParentAgentID(list[j].SessionID)
				s.SetAgentIntroduced(true)
				break
			}
		}
	}
}

// linkDeclaredParents draws each listed pane still without a parent under the session its starter declared (declared:
// pane -> session id), when that session is listed, is not the pane's own, and does not already hang under it.
func linkDeclaredParents(list []proto.Session, declared map[string]string) {
	if len(declared) == 0 {
		return
	}
	bySession := make(map[string]int, len(list))
	for i := range list {
		if id := list[i].SessionID; id != "" {
			if _, ok := bySession[id]; !ok {
				bySession[id] = i
			}
		}
	}
	for i := range list {
		s := &list[i]
		// A row that already has a parent of any kind keeps it: the declaration is only a fallback.
		if s.PaneID == "" || s.ParentAgentID() != "" || s.ParentSessionID != "" || s.AskingParentSessionID() != "" {
			continue
		}
		id := declared[s.PaneID]
		j, ok := bySession[id]
		if !ok || j == i || id == s.SessionID || hangsUnder(list, bySession, j, i) {
			continue
		}
		s.SetParentAgentID(list[j].SessionID)
		s.SetAgentIntroduced(true)
	}
}

// hangsUnder reports whether row from is row target or one of its descendants by ParentAgentID: linking target under
// from would close a loop.
func hangsUnder(list []proto.Session, bySession map[string]int, from, target int) bool {
	for cur, steps := from, 0; steps <= len(list); steps++ {
		if cur == target {
			return true
		}
		next, ok := bySession[list[cur].ParentAgentID()]
		if !ok {
			return false
		}
		cur = next
	}
	return true
}
