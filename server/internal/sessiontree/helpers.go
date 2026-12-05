package sessiontree

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ValidFilingNodeKey mirrors the storage limits for legacy sessions before a node insert.
func ValidFilingNodeKey(key NodeKey) bool {
	return utf8.RuneCountInString(key.MachineID) >= 1 && utf8.RuneCountInString(key.MachineID) <= 128 &&
		utf8.RuneCountInString(key.SessionID) >= 1 && utf8.RuneCountInString(key.SessionID) <= 256 &&
		!strings.ContainsRune(key.MachineID, 0) && !strings.ContainsRune(key.SessionID, 0) &&
		!IsProjectSessionID(key.SessionID)
}

// StoppedAgent reports whether a session snapshot represents a permanently stopped process.
func StoppedAgent(c proto.Session) bool {
	if c.SourceKind == "codex_history" {
		return c.Capabilities != nil && !c.Capabilities.Send && c.Capabilities.Read && c.Capabilities.Terminal && !c.IsSubagent
	}
	if c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted {
		return false
	}
	if c.SourceKind == "" {
		return c.Capabilities == nil || !c.Capabilities.Send
	}
	return false
}

// ReadyRegisteredSession reports whether s is a live non-assistant session eligible for tree registration.
func ReadyRegisteredSession(s proto.Session) bool {
	return s.SessionID != "" && !s.Assistant && !s.IsDeleted() && !s.Archived &&
		s.Status != proto.StatusOffline && !StoppedAgent(s) && !IsProjectSessionID(s.SessionID)
}

// SessionReadyForBrief reports whether s can receive a queued startup brief.
func SessionReadyForBrief(sess proto.Session) bool {
	if sess.Starting || sess.PendingInteractions > 0 || sess.State == proto.StateNeedsYou || sess.Status == proto.StatusBlocked {
		return false
	}
	if sess.Status == proto.StatusOffline || StoppedAgent(sess) {
		return false
	}
	return true
}

// SortNodesByDepth orders tree nodes deterministically by depth, creation time, machine, and session ID.
func SortNodesByDepth(out []proto.SessionTreeNode) {
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := cmp.Compare(a.Depth, b.Depth); c != 0 {
			return c
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
}

// SortNodesDesc orders tree nodes newest-first by UpdatedAt, then machine and session ID.
func SortNodesDesc(out []proto.SessionTreeNode) {
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
}

// FilterNodesByRoot returns all nodes under (rootMachine, rootSession) sorted by depth.
func FilterNodesByRoot(nodes []proto.SessionTreeNode, rootMachine, rootSession string) []proto.SessionTreeNode {
	var out []proto.SessionTreeNode
	for _, n := range nodes {
		if n.RootMachineID == rootMachine && n.RootSessionID == rootSession {
			out = append(out, n)
		}
	}
	SortNodesByDepth(out)
	return out
}

// MachineLiveCount returns how many non-root live tree sessions are running on machine.
func MachineLiveCount(nodes []proto.SessionTreeNode, machine string) int {
	count := 0
	for _, n := range nodes {
		if RuntimeMachine(n) == machine && n.Depth > 0 && n.ResumeHandle != "" && (!n.Hibernated || n.Hibernating) {
			count++
		}
	}
	return count
}

// BuildBrief joins prompt and instructions into a startup brief message.
func BuildBrief(prompt, instructions string) string {
	p := strings.TrimSpace(prompt)
	ins := strings.TrimSpace(instructions)
	switch {
	case p != "" && ins != "":
		return ins + "\n\n" + p
	case p != "":
		return p
	default:
		return ins
	}
}

// OperationID deterministically hashes parts into a tree operation identifier.
func OperationID(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("tree-%x", sha256.Sum256(data))
}

// SpawnID derives a deterministic UUID-shaped session ID from an operation ID.
func SpawnID(op string) string {
	id := sha256.Sum256([]byte(op))
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

// NodeOperation formats the node-level op_id for writer vs non-writer spawns.
func NodeOperation(op string, writer bool) string {
	if writer {
		return "tree-writer-" + strings.TrimPrefix(op, "tree-")
	}
	return op
}

// ApplyPermission sets permission_mode on launch params according to write capability.
func ApplyPermission(params map[string]any, write bool) {
	if !write {
		params["permission_mode"] = "plan"
	} else {
		// A tree policy authorizes work in the new checkout, with prompts for privileged operations.
		params["permission_mode"] = "default"
	}
}

// HandoverMarker returns the marker prefix expected in a handover snapshot reply.
func HandoverMarker(n proto.SessionTreeNode) string {
	return "tree-handover:" + n.SessionID + ":" + strconv.Itoa(n.HandoverCount+1)
}

// HandoverReply extracts a handover snapshot body when text starts with the node's handover marker.
func HandoverReply(n proto.SessionTreeNode, text string) (string, bool) {
	line, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
	body = strings.TrimSpace(body)
	return body, !n.State.Terminal() && n.State != proto.SessionTreeStateInReview && n.HandoverPending && !n.Hibernated && !n.Hibernating && line == HandoverMarker(n) && body != ""
}

// HandoverFence returns the handover fence timestamp token for n, or empty when none applies.
func HandoverFence(n proto.SessionTreeNode) string {
	if n.HandoverArtifact == "" || n.HibernatedAt.IsZero() {
		return ""
	}
	return n.HibernatedAt.UTC().Format(time.RFC3339Nano)
}

// RetryAnchor formats a deterministic deduplication key for a turn error observation.
func RetryAnchor(sess proto.Session, turnErr, turnKind, turnCode string) string {
	e := strings.Join(strings.Fields(turnErr), " ")
	if len(e) > 80 {
		e = e[:80]
	}
	return fmt.Sprintf("rev:%d|up:%d|k:%s|c:%s|e:%s",
		sess.Rev, sess.UpdatedAt.UTC().UnixNano(), turnKind, turnCode, e)
}
