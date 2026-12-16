package node

import (
	"errors"
	"slices"
	"strings"
)

// A conversation's role preset (docs/assistant/role-presets.md) carries a local execution level the manager sends as
// workspace_exec. The Persona tools are decided per call by the manager whatever the runtime; here the node only
// narrows Claude Code's built-in tool allow-list (--tools) for a read-only or no-local-tools role. Nothing else of the
// start changes: its MCP servers stay, and another runtime (Codex, the TRAE CLI, an external adapter) starts as before
// with the manager's per-call gate as its only limit.
const (
	workspaceExecNone     = "none"
	workspaceExecReadonly = "readonly"
)

// workspaceReadonlyBuiltinTools reads, searches the web and loads skills: no shell (a command can write anything), no
// edits, no sub-agents. ToolSearch stays for the deferred MCP tools.
const workspaceReadonlyBuiltinTools = "Read,Skill,WebFetch,WebSearch,ToolSearch"

// workspaceNoneBuiltinTools keeps only the tool that loads deferred MCP tools.
const workspaceNoneBuiltinTools = "ToolSearch"

// workspaceExecClass is the clipping a level asks for: none or readonly, "" for anything else (no preset,
// isolated_write, or a word this node does not know).
func workspaceExecClass(level string) string {
	switch level {
	case workspaceExecNone, workspaceExecReadonly:
		return level
	default:
		return ""
	}
}

// workspaceExecOf is the level a start of conversation id runs with: the send's when it carries an execution, else
// the level the conversation last ran with.
func (n *Node) workspaceExecOf(id string, options ...modelExecution) string {
	if len(options) > 0 {
		return executionOption(options).WorkspaceExec
	}
	if n.state != nil && id != "" {
		if st, ok := n.state.get(id); ok {
			return st.WorkspaceExec
		}
	}
	return ""
}

// errAssistantWorkspaceExecBusy refuses a send whose role now allows fewer local tools than the busy process it would
// go into; the manager retries once the process is idle.
var errAssistantWorkspaceExecBusy = errors.New("conversation role's local tools were narrowed while the previous assistant process is busy")

// workspaceExecRank orders the clipping classes by how many built-ins they leave: none, readonly, unclipped.
func workspaceExecRank(level string) int {
	switch workspaceExecClass(level) {
	case workspaceExecNone:
		return 0
	case workspaceExecReadonly:
		return 1
	default:
		return 2
	}
}

// workspaceExecNarrower says whether level leaves fewer built-ins than than.
func workspaceExecNarrower(level, than string) bool {
	return workspaceExecRank(level) < workspaceExecRank(than)
}

// clipWorkspaceExec narrows the --tools allow-list of a Claude conversation's flags (claudeAssistantMCPAndToolsFor) to
// what level allows of it: a list that already lacks a tool (a supervision round's) never gains it. Flags are
// unchanged without clipping.
func clipWorkspaceExec(flags []string, level string) []string {
	allowed := ""
	switch workspaceExecClass(level) {
	case workspaceExecNone:
		allowed = workspaceNoneBuiltinTools
	case workspaceExecReadonly:
		allowed = workspaceReadonlyBuiltinTools
	default:
		return flags
	}
	keep := strings.Split(allowed, ",")
	for i := 0; i+1 < len(flags); i++ {
		if flags[i] == "--tools" {
			var narrowed []string
			for _, t := range strings.Split(flags[i+1], ",") {
				if slices.Contains(keep, strings.TrimSpace(t)) {
					narrowed = append(narrowed, strings.TrimSpace(t))
				}
			}
			out := append([]string(nil), flags...)
			out[i+1] = strings.Join(narrowed, ",")
			return out
		}
	}
	return append(flags, "--tools", allowed)
}
