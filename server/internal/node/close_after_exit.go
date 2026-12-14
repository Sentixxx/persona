package node

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// samePaneDir reports whether a pane's directory matches the session's recorded directory, allowing symlink spellings
// (such as /var vs /private/var on macOS) to agree without relaxing distinct directories.
func samePaneDir(pane, cwd string) bool {
	if pane == "" || cwd == "" {
		return false
	}
	cleanPane, cleanCwd := filepath.Clean(pane), filepath.Clean(cwd)
	return cleanPane == cleanCwd || realPath(cleanPane) == realPath(cleanCwd)
}

// closeAfterExit finishes an explicit Close or after-exit retire whose Agent exited before lookup.
// Its caller holds the session's recovery and typing locks. It returns closed true when it closed the kept terminal
// (or confirmed it vanished during close).
func (n *Node) closeAfterExit(ctx context.Context, id string, st sessionState, beforeClose func() error) (bool, error) {
	pane := st.Pane
	if pane == "" {
		if p, ok := n.keptPane(id); ok {
			pane = p.PaneID // A discovery hint, never authority to close it.
		}
	}
	if pane == "" {
		return false, nil // Preserve idempotent Close for older state with no terminal identity.
	}
	if host.ParsePane(pane).Kind == host.Orca {
		h, ref, err := n.paneHost(pane)
		if err != nil {
			return false, err
		}
		o, ok := h.(*orcaHost)
		if !ok {
			return false, unsupported(h)
		}
		return n.closeStoppedOrca(ctx, o, id, ref.String(), st, beforeClose)
	}
	if host.ParsePane(pane).Kind != host.Herdr {
		return false, nil
	}
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return false, err
	}
	hh, ok := h.(*herdrHost)
	if !ok {
		return false, unsupported(h)
	}
	target, err := hh.target(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	busy := terminalChangedRefusal
	owned := func() (host.Agent, bool, error) {
		// Host.Snapshot can reuse a disconnected named session's cached layout.
		// Read the selected server directly, including when proving absence.
		snap, err := target.c.Snapshot(ctx)
		if err != nil {
			return host.Agent{}, false, err
		}
		if snap.InventoryIncomplete {
			return host.Agent{}, false, busy()
		}
		for _, a := range fromHerdrAgents(target.session, snap.Agents) {
			if a.PaneID == pane || a.SessionID() == id {
				return host.Agent{}, false, busy()
			}
		}
		if current, _ := n.state.get(id); current.Pane != "" && current.Pane != pane {
			return host.Agent{}, false, busy()
		}
		n.mu.Lock()
		_, running := n.agents[id]
		inUse := running || n.panes[pane] != "" && n.panes[pane] != id
		for _, a := range n.agents {
			inUse = inUse || a.PaneID == pane
		}
		n.mu.Unlock()
		if inUse {
			return host.Agent{}, false, busy()
		}
		for _, p := range fromHerdrAgents(target.session, snap.Panes) {
			if p.PaneID != pane {
				continue
			}
			if p.RestoreFailed || p.Agent != "" || p.Tokens[personaTabToken] != id || p.TabID == "" || p.WorkspaceID == "" ||
				st.Cwd != "" && !samePaneDir(paneDir(p), st.Cwd) {
				return host.Agent{}, false, busy()
			}
			return p, true, nil
		}
		return host.Agent{}, false, nil // The target server confirms the pane is gone.
	}
	before, present, err := owned()
	if err != nil || !present {
		return false, err
	}
	confirmGone := func(err error) (bool, error) {
		if !herdr.IsPaneNotFound(err) {
			return false, err
		}
		if err := n.confirmHerdrPaneGone(ctx, id, pane); err != nil {
			return false, err
		}
		n.forgetFinishedPane(pane)
		return true, nil
	}
	recheck := func() (bool, error) {
		rest, err := hh.PaneShellAtRest(ctx, ref)
		if err != nil {
			return false, err
		}
		if !rest {
			return false, busy()
		}
		after, present, err := owned()
		if err != nil || !present {
			return false, err
		}
		if after.TabID != before.TabID || after.WorkspaceID != before.WorkspaceID || paneDir(after) != paneDir(before) {
			return false, busy()
		}
		return true, nil
	}
	if ready, err := recheck(); !ready {
		return confirmGone(err)
	}
	if err := n.saveFinishedTerminalTail(ctx, hh, ref, id); err != nil {
		return confirmGone(err)
	}
	if ready, err := recheck(); !ready {
		return confirmGone(err)
	}
	// Snapshot checks and close are separate calls, not an atomic engine claim.
	// Close just this pane; Herdr removes its parent tab only if it becomes empty.
	if beforeClose != nil {
		if err := beforeClose(); err != nil {
			return false, err
		}
	}
	if err := target.c.PaneClose(ctx, target.id); err != nil {
		return confirmGone(err)
	}
	n.forgetFinishedPane(pane)
	return true, nil
}

func (n *Node) forgetFinishedPane(pane string) {
	n.mu.Lock()
	delete(n.finishedSince, pane)
	delete(n.herdrTabMarks, pane)
	n.mu.Unlock()
}
