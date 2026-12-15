package transcript

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyRFC3339Pattern = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`

var agyToolResultHeaderRe = lazyre.New(`^(?:Created At: ` + agyRFC3339Pattern + `\r?\nCompleted At: ` + agyRFC3339Pattern + `(?:\r?\n|$))+`)

// StripToolResultTimestampHeaders removes one or more leading Antigravity
// Created At / Completed At RFC3339 wrapper header pairs (and an immediately
// following Output: line when preceded by those headers) while leaving ordinary
// text untouched.
func StripToolResultTimestampHeaders(text string) string {
	if !strings.HasPrefix(text, "Created At: ") {
		return text
	}
	loc := agyToolResultHeaderRe.FindStringIndex(text)
	if loc == nil {
		return text
	}
	rest := text[loc[1]:]
	if strings.HasPrefix(rest, "Output:\n") {
		return rest[len("Output:\n"):]
	}
	if strings.HasPrefix(rest, "Output:\r\n") {
		return rest[len("Output:\r\n"):]
	}
	return rest
}

// HasUserVisibleAction reports a successful Persona tool action that already answered
// or reached the owner directly, as it would be recognized in a folded work row.
func HasUserVisibleAction(items []proto.Item) bool {
	uses := pairedToolUses(items)
	return supervisionUserAction(items, uses)
}

func pairedToolUses(items []proto.Item) map[string]proto.Item {
	uses := make(map[string]proto.Item)
	for _, it := range items {
		if it.Kind == proto.KindToolUse {
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

// CompletedSilentSupervisionRound reports the narrow disposition that may retire
// a main-conversation round into Background activity. The input must be a
// supervision message, a paired finish result must have succeeded with
// visibility=silent, and no explicit promotion may appear anywhere in the round.
// Tool names, arguments, timestamps and an unpaired result prove nothing by themselves.
func CompletedSilentSupervisionRound(items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	source := prompts.ItemSource(items[0])
	if source == nil || source.Kind != proto.SourceSupervision {
		return false
	}
	uses := pairedToolUses(items)
	if promotedSupervisionRound(items, uses) {
		return false
	}
	silent := false
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			return false
		}
		if it.Kind != proto.KindToolResult || it.IsError || it.ToolUseID == "" {
			continue
		}
		if use, ok := uses[it.ToolUseID]; ok {
			name, _ := supervisionToolCall(use)
			silent = silent || silentSupervisionFinish(name, it)
		}
	}
	return silent
}

func promotedSupervisionRound(items []proto.Item, uses map[string]proto.Item) bool {
	if supervisionUserAction(items, uses) {
		return true
	}
	for _, it := range items {
		if it.SupervisionUser || it.Fold != nil && it.Fold.SupervisionUser {
			return true
		}
		in := it.Injected
		if in == nil {
			in = prompts.ParseInjected(it.Text)
		}
		if in != nil && in.State == "supervise" && in.Level == "user" {
			return true
		}
	}
	return false
}

var supervisionTools = []string{"notify_user", "ask_user", "supervision_finish", "task_review", "ask_escalate"}

// ToolUseMayAffectSupervision reports whether a call can affect a supervision
// round's visibility, including a dispatcher call with an incomplete stored item.
func ToolUseMayAffectSupervision(use proto.Item) bool {
	if use.Stored != nil && !use.Stored.Complete && compat.IsFoldMetaTool(use.ToolName) {
		return true
	}
	name, _ := supervisionToolCall(use)
	return slices.Contains(supervisionTools, name)
}

func supervisionToolCall(use proto.Item) (string, json.RawMessage) {
	if name, input, ok := compat.FoldInnerCall(use.ToolName, use.ToolInput); ok {
		if slices.Contains(supervisionTools, name) {
			return name, input
		}
		return "", nil
	}
	return supervisionToolName(use.ToolName), use.ToolInput
}

func supervisionToolName(name string) string {
	name = compat.CanonicalMCPToolName(name)
	if !strings.HasPrefix(name, "mcp__") {
		return name
	}
	server, tool, ok := strings.Cut(strings.TrimPrefix(name, "mcp__"), "__")
	if !ok || tool == "" || !compat.IsMCPServer(strings.TrimPrefix(server, "plugin_")) || !slices.Contains(supervisionTools, tool) {
		return "" // A similarly named tool on another MCP server is not Persona's user action.
	}
	return tool
}

func supervisionFinishVisibility(result proto.Item) string {
	var disposition struct {
		Visibility string `json:"visibility"`
	}
	if json.Unmarshal([]byte(StripToolResultTimestampHeaders(result.Text)), &disposition) != nil {
		return ""
	}
	return disposition.Visibility
}

func silentSupervisionFinish(toolName string, result proto.Item) bool {
	return !result.IsError && toolName == "supervision_finish" &&
		supervisionFinishVisibility(result) == "silent"
}

var internalEscalation = lazyre.New(`^Escalated (?:card \S+ to \S+ for review, with your reason and recommendation\. Wait for their decision or follow-up\.|[1-9]\d* card\(s\) of task \S+ to \S+ for review, with your reason and recommendation\.)$`)

func internalAskEscalateResult(result proto.Item) bool {
	text := StripToolResultTimestampHeaders(result.Text)
	if internalEscalation.MatchString(text) {
		return true
	}
	var receipt struct {
		Background bool            `json:"background"`
		Message    json.RawMessage `json:"message"`
	}
	if jsonv2.Unmarshal([]byte(text), &receipt, jsonv2.RejectUnknownMembers(true)) != nil || !receipt.Background {
		return false
	}
	return len(receipt.Message) == 0 || receipt.Message[0] == '"'
}

// supervisionUserAction keeps successful explicit user actions visible even when
// their tool calls and results are replaced by a server-side work fold.
func supervisionUserAction(run []proto.Item, uses map[string]proto.Item) bool {
	for _, result := range run {
		if result.Kind != proto.KindToolResult || result.IsError {
			continue
		}
		use, ok := uses[result.ToolUseID]
		if !ok {
			continue
		}
		name, input := supervisionToolCall(use)
		switch name {
		case "notify_user", "ask_user":
			return true
		case "ask_escalate":
			if !internalAskEscalateResult(result) {
				return true
			}
		case "supervision_finish":
			if supervisionFinishVisibility(result) == "user" {
				return true
			}
		case "task_review":
			var review struct {
				Verdict   string `json:"verdict"`
				UserCheck bool   `json:"user_check"`
			}
			if json.Unmarshal(input, &review) != nil {
				continue
			}
			internalAccepted := false
			if review.Verdict == "accepted" && !review.UserCheck {
				var disposition struct {
					Background bool `json:"background"`
				}
				internalAccepted = json.Unmarshal([]byte(StripToolResultTimestampHeaders(result.Text)), &disposition) == nil && disposition.Background
			}
			if (review.Verdict == "accepted" || review.Verdict == "needs_user") && !internalAccepted {
				return true
			}
		}
	}
	return false
}
