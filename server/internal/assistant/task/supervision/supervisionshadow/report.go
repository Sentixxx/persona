// Package supervisionshadow measures tree-derived supervision without changing routing.
//
//persona:layer application
package supervisionshadow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// SnapshotStore supplies one read-only, repeatable-read snapshot. Implementations
// must not register nodes, apply migrations, or change assignments while reading.
type SnapshotStore interface {
	SupervisorShadowSnapshot(context.Context, string) (db.SupervisorShadowSnapshot, error)
}

// Report lists EVERY open to-do, including unbound ones. It has no logging,
// registration, migration, backfill or route-resolution side effects.
func Report(ctx context.Context, store SnapshotStore) ([]supervisionwire.EntryRecord, error) {
	snapshot, err := store.SupervisorShadowSnapshot(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]supervisionwire.EntryRecord, 0, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		entry, _, err := measure(snapshot, task.ID, task.Supervisor, task.Source)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

func measure(snapshot db.SupervisorShadowSnapshot, id, stored, source string) (supervisionwire.EntryRecord, []supervisionwire.NodeRecord, error) {
	entry := supervisionwire.EntryRecord{TodoID: wireids.TodoID(id), Stored: stored, Source: source, LegacyEffective: stored, Class: assignmentClass(source)}
	var cfg struct {
		MachineID   string   `json:"machine_id"`
		Main        string   `json:"main"`
		MainMachine string   `json:"main_machine_id"`
		Leaders     []string `json:"leaders"`
	}
	if raw := snapshot.Settings["assistant"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return entry, nil, fmt.Errorf("read shadow assistant identities: %w", err)
		}
	}
	if cfg.MainMachine == "" {
		cfg.MainMachine = cfg.MachineID
	}
	if entry.LegacyEffective == "" {
		entry.LegacyEffective = cfg.Main
	}
	directions := map[string]struct {
		Machine string `json:"machine_id"`
		Session string `json:"session_id"`
	}{}
	if raw := snapshot.Settings["assistant.directions"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &directions); err != nil {
			return entry, nil, fmt.Errorf("read shadow direction identities: %w", err)
		}
	}
	roles := map[string]string{}
	if raw := snapshot.Settings["assistant.supervision_roles"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &roles); err != nil {
			return entry, nil, fmt.Errorf("read shadow assistant roles: %w", err)
		}
	}
	known := map[[2]string]string{}
	for _, name := range cfg.Leaders {
		d := directions[name]
		if d.Machine != "" && d.Session != "" {
			known[[2]string{d.Machine, d.Session}] = name
		}
	}
	for key, role := range roles {
		if role != "main" && role != "leader" && role != "background" && role != "side" {
			continue
		}
		prefix, rest, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(prefix)
		if err != nil || n <= 0 || n >= len(rest) {
			continue
		}
		ref := [2]string{rest[:n], rest[n:]}
		if known[ref] == "" {
			known[ref] = ref[1]
		}
	}
	leaders := map[string]bool{}
	aliases := map[string][]string{}
	input := supervisionadapt.Record{}
	invalidBinding := false
	for _, link := range snapshot.Links {
		execution := (linksstore.Policy{}).DecodeTodoNodeExecution(link)
		var meta struct {
			Source  string            `json:"source"`
			History []json.RawMessage `json:"agent_history"`
		}
		// Optional display history cannot remove a valid current execution identity.
		var fields map[string]json.RawMessage
		if json.Unmarshal(link.MetaJSON, &fields) == nil {
			_ = json.Unmarshal(fields["source"], &meta.Source)
			_ = json.Unmarshal(fields["agent_history"], &meta.History)
		}
		if link.State == "confirmed" && link.Role == db.TaskLinkDelivery() && link.SourceKind == "binding" {
			if meta.Source == "leader" {
				leaders[link.ExternalRef] = true
			}
			if execution.Valid {
				aliases[link.ExternalRef] = append(aliases[link.ExternalRef], execution.MachineID+"/"+execution.SessionID)
			}
			for _, raw := range meta.History {
				var old db.TodoAgentRow
				if json.Unmarshal(raw, &old) == nil && old.MachineID != "" && old.SessionID != "" {
					aliases[link.ExternalRef] = append(aliases[link.ExternalRef], old.MachineID+"/"+old.SessionID)
				}
			}
		}
		if link.TaskID != id {
			continue
		}
		if execution.Quarantined {
			invalidBinding = true
		}
		if execution.Valid && execution.Active {
			machine, session, ok := strings.Cut(link.ExternalRef, "/")
			if !ok {
				invalidBinding = true
				continue
			}
			input.Bound = append(input.Bound, [2]string{machine, session})
		}
	}
	for _, n := range snapshot.Nodes {
		row := supervisionwire.NodeRecord{SessionTreeNode: n, SupervisorAliases: aliases[db.SessionTreeTodoLinkRef(n.MachineID, n.SessionID)]}
		if row.RuntimeMachine == "" {
			row.RuntimeMachine = wireids.MachineID(n.MachineID)
			if n.MachineID == "assistant" {
				row.RuntimeMachine = wireids.MachineID(n.RootMachineID)
			}
		}
		if leaders[db.SessionTreeTodoLinkRef(n.MachineID, n.SessionID)] {
			row.Assistant = true
			row.Supervisor = n.MachineID + "/" + n.SessionID
		}
		for _, key := range [][2]string{{n.MachineID, n.SessionID}, {string(row.RuntimeMachine), n.ResumeHandle}} {
			var model struct {
				Assistant bool   `json:"runtime_assistant"`
				StartID   string `json:"assistant_start_id"`
			}
			if json.Unmarshal(snapshot.Settings["node_model."+key[0]+"."+key[1]], &model) == nil && (model.Assistant || model.StartID != "") {
				row.Assistant = true
				if row.Supervisor == "" {
					row.Supervisor = n.SessionID
				}
			}
			if name := known[key]; name != "" {
				row.Assistant = true
				row.SupervisorAliases = append(row.SupervisorAliases, name)
				row.Supervisor = name
			}
		}
		if n.Kind == proto.SessionTreeKindProject && sessiontree.IsProjectSessionID(n.SessionID) {
			row.Assistant = true
			row.Supervisor = n.SessionID
		}
		if nodeMatches(row, cfg.MainMachine, cfg.Main) && cfg.Main != "" {
			row.Assistant = true
			row.Supervisor = cfg.Main
		}
		input.Nodes = append(input.Nodes, row)
	}
	if invalidBinding {
		entry.TreeStatus = "invalid_binding"
	} else {
		result, err := supervisionadapt.TreeSupervisor(input)
		if err != nil {
			return entry, nil, err
		}
		entry.Tree, entry.TreeMachine, entry.TreeSession, entry.TreeStatus = result.Supervisor, wireids.MachineID(result.Machine), wireids.SessionID(result.Session), result.Status
	}
	entry.Different = !equivalent(entry.LegacyEffective, entry.Tree, input.Nodes)
	return entry, input.Nodes, nil
}

func assignmentClass(source string) string {
	switch {
	case source == "plan":
		return "a_dispatch_default"
	case IsExplicitTransfer(source):
		return "b_explicit_override"
	default:
		return "c_other"
	}
}

func nodeMatches(n supervisionwire.NodeRecord, machine, session string) bool {
	return session != "" && ((n.MachineID == machine && n.SessionID == session) || (string(n.RuntimeMachine) == machine && n.ResumeHandle == session))
}

func equivalent(a, b string, nodes []supervisionwire.NodeRecord) bool {
	canonical := func(value string) string {
		if value == "" {
			return ""
		}
		var candidates []string
		machine, session, qualified := strings.Cut(value, "/")
		for _, n := range nodes {
			if qualified && n.MachineID == machine && n.SessionID == session {
				return n.MachineID + "/" + n.SessionID
			}
		}
		for _, n := range nodes {
			if slices.Contains(n.SupervisorAliases, value) || qualified && nodeMatches(n, machine, session) || !qualified && (n.Supervisor == value || n.SessionID == value || n.ResumeHandle == value) {
				candidates = append(candidates, n.MachineID+"/"+n.SessionID)
			}
		}
		slices.Sort(candidates)
		candidates = slices.Compact(candidates)
		if len(candidates) == 1 {
			return candidates[0]
		}
		return value
	}
	return canonical(a) == canonical(b)
}
