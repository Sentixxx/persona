//persona:layer library
package screencard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// NativePermission identifies the shared app-server's permission cards. Other
// Codex interactions, including rollout questions, have their own pickup rules.
func NativePermission(ix proto.Interaction) bool {
	return ix.Agent == "codex" && ix.Kind == proto.IxPermission && strings.HasPrefix(ix.ID, "codex-") &&
		ix.ToolName != "request_user_input" && !strings.HasPrefix(ix.ToolName, "mcp__")
}

// CoversApproval reports whether an app-server permission and the captured
// command confirmation belong to the same pane. Follow Codex's runtime ancestry
// only while the child has no pane of its own.
func CoversApproval(native, captured proto.Interaction, approval *screen.CodexApprovalDialog, rows map[string]*proto.Session) bool {
	if native.MachineID != captured.MachineID || native.ToolName != "Bash" || approval == nil ||
		approval.Command == "" || strings.TrimSpace(approval.Command) != strings.TrimSpace(native.Summary) {
		return false
	}
	if native.SessionID == captured.SessionID {
		return true
	}
	terminal := rows[captured.SessionID]
	if terminal == nil || terminal.Agent != "codex" || terminal.PaneID == "" {
		return false
	}
	seen := map[string]bool{}
	for id := native.SessionID; id != "" && !seen[id]; {
		if id == terminal.SessionID {
			return true
		}
		row := rows[id]
		if row == nil || row.Agent != "codex" || row.ParentMachineID() != "" && row.ParentMachineID() != native.MachineID {
			return false
		}
		if row.PaneID != "" {
			return row.PaneID == terminal.PaneID
		}
		seen[id] = true
		id = row.ParentSessionID
		if rows[id] == nil && row.RootSessionID == terminal.SessionID {
			return true
		}
	}
	return false
}

// SessionIndex indexes one machine's snapshot for pane ownership checks.
func SessionIndex(list []proto.Session) map[string]*proto.Session {
	rows := make(map[string]*proto.Session, len(list))
	for i := range list {
		rows[list[i].SessionID] = &list[i]
	}
	return rows
}
