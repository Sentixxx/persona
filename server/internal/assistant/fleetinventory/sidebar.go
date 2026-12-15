package fleetinventory

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AppendConversations keeps the assistant view's scope and deletion rules, including archived history when requested.
func AppendConversations(out []proto.Session, rows []proto.Session, machine, space string, withArchived bool, rowSpace func(proto.Session) (string, bool)) []proto.Session {
	if len(out) == 0 && len(rows) > 0 {
		out = make([]proto.Session, 0, len(rows))
	}
	for _, c := range rows {
		if !c.Assistant || c.IsDeleted() || c.IsAgentIntroduced() || (!withArchived && c.Archived) {
			continue
		}
		sp, known := rowSpace(c)
		if !known || sp != space {
			continue
		}
		c.MachineID, c.Space = cmp.Or(c.MachineID, machine), sp
		out = append(out, c)
	}
	return out
}

func UniqueConversations(rows []proto.Session, manager, main, mainMachine string) []proto.Session {
	seen := make(map[string]int, len(rows))
	unique := rows[:0]
	for _, row := range rows {
		if row.Manager != "" && row.Manager != manager {
			continue
		}
		if index, exists := seen[row.SessionID]; exists {
			if row.SessionID == main && row.MachineID == mainMachine {
				unique[index] = row
			}
			continue
		}
		seen[row.SessionID] = len(unique)
		unique = append(unique, row)
	}
	return unique
}

// SidebarCount counts each available Persona chat once, including the main chat but not side chats or spaces.
func SidebarCount(rows []proto.Session, manager string) assistantwire.Sidebar {
	seen := make(map[string]bool, len(rows))
	total := 0
	for _, c := range rows {
		if !c.Assistant || c.SessionID == "" || seen[c.SessionID] || c.Space != "" || c.Manager != "" && c.Manager != manager {
			continue
		}
		seen[c.SessionID] = true
		if !c.Archived && !c.IsDeleted() && !c.IsAgentIntroduced() && c.Origin != "aside" {
			total++
		}
	}
	return assistantwire.Sidebar{UnarchivedChatCount: total}
}

// SidebarCountPtr supplies the optional snapshot field without omitting an explicit zero.
func SidebarCountPtr(rows []proto.Session, manager string) *assistantwire.Sidebar {
	count := SidebarCount(rows, manager)
	return &count
}
