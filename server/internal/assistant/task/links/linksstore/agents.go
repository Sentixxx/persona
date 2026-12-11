package linksstore

import (
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type agentIdentity struct{ task, machine, session string }
type agentBindingMetadata struct {
	Source          *string
	Via, StartError string
	Snapshot        *db.TodoAgentSnapshot
	History         []db.TodoAgentSnapshot
}

// ProjectTodoAgents is the single read policy for startup, write reconciliation,
// tools and reports. Governed execution fields determine active membership.
func (Policy) ProjectTodoAgents(input db.TodoAgentProjection) db.TodoAgentProjectionResult {
	result := db.TodoAgentProjectionResult{Agents: make([]db.TodoAgentRow, 0)}
	nodes := make(map[string]proto.SessionTreeNode, len(input.Nodes))
	for _, n := range input.Nodes {
		nodes[db.SessionTreeTodoLinkRef(n.MachineID, n.SessionID)] = n
	}
	quarantined := map[string]bool{}
	agents := make(map[agentIdentity]db.TodoAgentRow)
	order := make([]agentIdentity, 0)
	add := func(a db.TodoAgentRow) {
		key := agentIdentity{a.TodoID, a.MachineID, a.SessionID}
		old, found := agents[key]
		if !found {
			order = append(order, key)
		}
		if !found || a.LinkedAt.After(old.LinkedAt) || (a.LinkedAt.Equal(old.LinkedAt) && a.ReleasedAt != nil) {
			agents[key] = storedAgentTimes(a)
		}
	}
	for _, l := range input.Links {
		if l.Kind != "session_tree_node" {
			continue
		}
		execution := (Policy{}).DecodeTodoNodeExecution(l)
		if !execution.Valid {
			result.MalformedLinks++
			if execution.Quarantined && !quarantined[l.TaskID] {
				quarantined[l.TaskID] = true
				result.QuarantinedTasks = append(result.QuarantinedTasks, l.TaskID)
			}
			continue
		}
		meta, bad := readAgentDisplay(l.MetaJSON)
		if bad {
			result.MalformedLinks++
		}
		if l.Role != db.TaskLinkDelivery() && meta.Snapshot == nil {
			continue
		}
		machine, session := execution.MachineID, execution.SessionID
		a := db.TodoAgentRow{Title: l.Label, LinkedAt: l.CreatedAt, Source: "binding"}
		if meta.Snapshot != nil {
			a = meta.Snapshot.TodoAgentRow
		} else if n, ok := nodes[l.ExternalRef]; ok {
			if a.Title == "" {
				a.Title = n.Title
			}
			a.Cwd = n.Workspace.Path
			if a.Cwd == "" {
				a.Cwd = n.Workspace.BaseCWD
			}
		}
		a.TodoID, a.MachineID, a.SessionID = l.TaskID, machine, session
		a.LinkedAt, a.ReleasedAt, a.DismissedAt = execution.LinkedAt, execution.ReleasedAt, execution.DismissedAt
		if meta.Source != nil {
			a.Source = *meta.Source
		}
		a.Via, a.StartError = meta.Via, meta.StartError
		if execution.Active || meta.Snapshot == nil || !meta.Snapshot.ProjectionRemoved {
			add(a)
		}
		for _, snapshot := range meta.History {
			old := snapshot.TodoAgentRow
			if snapshot.ProjectionRemoved {
				continue
			}
			if old.MachineID == machine && old.SessionID == session {
				continue
			}
			old.TodoID = l.TaskID
			// History never participates in routing, even after an older peer writes a
			// malformed snapshot without its retirement timestamp.
			if old.ReleasedAt == nil {
				at := l.UpdatedAt
				old.ReleasedAt = &at
			}
			add(old)
		}
	}
	for _, key := range order {
		result.Agents = append(result.Agents, agents[key])
	}
	return result
}

// GroupTodoAgents retains empty task memberships so reconciliation clears stale
// routing entries as well as installing the projected agents.
func GroupTodoAgents(rows []db.TodoAgentRow, ids ...string) map[string][]db.TodoAgentRow {
	out := make(map[string][]db.TodoAgentRow, len(ids))
	for _, id := range ids {
		out[id] = []db.TodoAgentRow{}
	}
	for _, a := range rows {
		out[a.TodoID] = append(out[a.TodoID], a)
	}
	return out
}

// AgentTitle is a session's title as a to-do's agent snapshot keeps it: without the status mark a terminal
// title starts with while the agent works or waits (Claude Code's turning quarter circle or braille dot, ✳). Nodes
// strip it from the panes they list (stripSpinner in internal/node), but an older node or another engine may not:
// compared as sent, every frame of the animation was a new title, so a working agent rewrote its stored snapshot
// and pushed {"type":"todos"} on every session list, and every app read the whole list again each time.
func AgentTitle(title string) string {
	r := []rune(strings.TrimSpace(title))
	if len(r) >= 2 && r[1] == ' ' && r[0] > unicode.MaxASCII && !unicode.IsLetter(r[0]) && !unicode.IsDigit(r[0]) {
		return strings.TrimSpace(string(r[2:]))
	}
	return string(r)
}

// Postgres compatibility timestamps have microsecond precision; metadata JSON
// may retain nanoseconds from a transaction's clock. Keep wire bytes unchanged.
func storedAgentTimes(a db.TodoAgentRow) db.TodoAgentRow {
	a.LinkedAt = a.LinkedAt.UTC().Truncate(time.Microsecond)
	if a.ReleasedAt != nil {
		at := a.ReleasedAt.UTC().Truncate(time.Microsecond)
		a.ReleasedAt = &at
	}
	if a.DismissedAt != nil {
		at := a.DismissedAt.UTC().Truncate(time.Microsecond)
		a.DismissedAt = &at
	}
	return a
}
