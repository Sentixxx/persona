package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

// Conversations whose agy CLI exited outside Persona are offline history (#21257). The Antigravity companion lists the
// recent conversations in agy's store whoever ran them, also those an agy in a terminal ran and has since left: its
// pane closed, agy quit, or another conversation started in it. Nothing said those had stopped, so they stayed done
// or idle, and under By Project each one's folder became a project of its own, where a Claude Code pane closed the
// same way is offline.
//
// The companion says which rows are conversations Persona neither started nor continued (agy_native; one Persona sends
// a message to is Persona's from then on, docs/integrations/runtimes.md "Antigravity CLI"). Such a row that is not
// running is listed offline when agy's presence lock (agypresence.go) is free: the file exists, so an agy CLI had the
// conversation open, and no process holds it, so that CLI has left it. Without a lock file only a conversation whose
// folder is gone is offline. A held lock, one the node cannot read, and a missing one in a folder that is still there
// leave the row as the companion says. So does a terminal with the conversation's brain directory open (#23231).
// Each list reads the locks once: a conversation an agy CLI opens right after the read can be offline in that list,
// and the next list reads its lock held. The lock is never taken (#14561), and the
// stop cause stays unknown, as for a Claude Code pane that closed: nothing says the user ended it.
//
// The row stays the companion's: its history and search keep it, and a message to it goes to the companion as before,
// which makes the conversation Persona's.

// markAgyExited lists the companion's rows whose agy CLI exited as offline (above).
func (n *Node) markAgyExited(list []proto.Session) {
	native := n.runtimes.agyNativeRows()
	if len(native) == 0 {
		return
	}
	root := n.agyDataRoot()
	var rows []int
	var conversations, locks []string
	for i := range list {
		s := &list[i]
		if !native[s.SessionID] || s.PaneID != "" || s.StartedByPersona || s.Starting || !agyAtRest(s.Status) ||
			s.Assistant || n.runtimeAssistant(s.SessionID) {
			continue
		}
		conversation, ok := agyConversationID(s.SessionID)
		if !ok {
			continue
		}
		rows = append(rows, i)
		conversations = append(conversations, conversation)
		locks = append(locks, filepath.Join(root, "presence", conversation+".lock"))
	}
	if len(rows) == 0 {
		return
	}
	for k, state := range agyPresenceLockSweep(locks) {
		s := &list[rows[k]]
		switch state {
		case agyLockFree:
		case agyLockMissing:
			// The conversation must be in this data directory, so the missing file is its own.
			if !agyHasConversation(root, conversations[k]) || !folderGone(s.Cwd) {
				continue
			}
		default:
			continue
		}
		s.Status = proto.StatusOffline
		s.Background = nil // its tasks ended with the agy that ran them
	}
}

// agyAtRest: the companion lists the row as not running (done, idle, or a state it cannot tell).
func agyAtRest(status string) bool {
	return status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown
}

// folderGone: dir no longer exists. A row without a folder says nothing about one.
func folderGone(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}
