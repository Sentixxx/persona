package node

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// larkPreviewMaxBodyRunes caps the previewed body when no custom cap is configured. A longer body is cut and
	// flagged Truncated, never passed off as complete.
	larkPreviewMaxBodyRunes = proto.MaxApprovalPreviewChars
	// larkPreviewMaxMentions bounds the mention chips of one preview.
	larkPreviewMaxMentions = 20
	// larkPreviewMaxMentionRunes bounds one mention label.
	larkPreviewMaxMentionRunes = 80
)

var (
	// larkAtTagRe matches `<at user_id="ou_x">Name</at>` and returns the display name.
	larkAtTagRe = regexp.MustCompile(`<at\b[^>]*>([^<]*)</at>`)
	// larkAtNameRe matches a plain `@name` that starts the text or follows whitespace, so addresses such as
	// `a@b.example` are not read as mentions.
	larkAtNameRe = regexp.MustCompile(`(?:^|\s)@([\p{L}\p{N}_.\-]{1,64})`)
)

// larkPreviewVerdictEligible reports whether v is exactly one gated call and nothing else, so the whole command is
// that one message and no other command can ride along unseen. It only gates a display; it decides nothing.
func larkPreviewVerdictEligible(v larkVerdict) bool {
	return len(v.calls) == 1 && v.deny == "" && !v.other && !v.unsure && !v.unparsed && !v.unknown && !v.dynamic &&
		len(v.unread) == 0 && !v.nonCallMentionsGateOrCLI && !v.executableEnv
}

func larkPreviewEnabled(cfg proto.AssistantLark) bool {
	return cfg.ApprovalInlinePreview == nil || *cfg.ApprovalInlinePreview
}

func larkPreviewSingleCommand(command string, parsed larkCall) bool {
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false
	}
	stmt := tree.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) != 0 || len(call.Assigns) != 0 {
		return false
	}
	words, ok := literalOnlyWords(call.Args)
	if !ok || len(words) < 2 {
		return false
	}
	if parsed.CLI {
		return isLarkCLI(words[0]) && slices.Equal(words[1:], parsed.Args)
	}
	return slices.Contains(words, parsed.Body)
}

// larkMessagePreviewForCalls previews the single call, or nil when inline preview is disabled, there is not
// exactly one call, or it cannot be parsed unambiguously. contexts are the call-aligned metadata lookups of
// larkCardContexts.
func larkMessagePreviewForCalls(cfg proto.AssistantLark, calls []larkCall, contexts []larkCardContext) *proto.ApprovalMessagePreview {
	if !larkPreviewEnabled(cfg) || len(calls) != 1 {
		return nil
	}
	var meta larkCardContext
	if len(contexts) == 1 {
		meta = contexts[0]
	}
	return larkMessagePreviewWithLimit(calls[0], meta, cfg.ApprovalInlinePreviewMaxChars)
}

func larkMessagePreviewForVerdict(cfg proto.AssistantLark, command string, verdict larkVerdict, contexts []larkCardContext) *proto.ApprovalMessagePreview {
	if !larkPreviewEnabled(cfg) || !larkPreviewVerdictEligible(verdict) || !larkPreviewSingleCommand(command, verdict.calls[0]) {
		return nil
	}
	return larkMessagePreviewForCalls(cfg, verdict.calls, contexts)
}

// larkPreviewCallStatic rejects calls whose text could differ between the card and the send.
func larkPreviewCallStatic(c larkCall) bool {
	return !c.fileBody && !c.opaqueBody && !c.queryUnknown && !c.dataInQuery && !c.unverified && !c.relFile
}

// larkMessagePreview extracts what one message call would send using the default body rune cap.
func larkMessagePreview(c larkCall, meta larkCardContext) *proto.ApprovalMessagePreview {
	return larkMessagePreviewWithLimit(c, meta, larkPreviewMaxBodyRunes)
}

// larkMessagePreviewWithLimit extracts what one message call would send. It returns nil for anything that is not a
// plain send/reply it can read unambiguously, in which case the card keeps its ordinary detail view.
func larkMessagePreviewWithLimit(c larkCall, meta larkCardContext, maxBodyRunes int) *proto.ApprovalMessagePreview {
	if !larkPreviewCallStatic(c) {
		return nil
	}
	var (
		body, id, kind string
		mentions       []string
		topic          bool
	)
	if c.CLI {
		var ok bool
		if body, id, ok = larkCLIMessageParts(c); !ok {
			return nil
		}
	} else {
		parsed, ok := parseCleanLarkMessage(c)
		if !ok {
			return nil
		}
		_, chatID, messageID, ok := larkEffectiveTarget(c, parsed)
		if !ok {
			return nil
		}
		body, id, mentions, topic = parsed.Text, chatID, parsed.Mentions, parsed.InTopic
		if id == "" {
			id = messageID
		}
	}
	if !safeGatePathID(id) || strings.TrimSpace(body) == "" || hasUnsafeDisplay(body, true) {
		return nil
	}
	topic = topic || meta.InTopic
	switch {
	case topic:
		kind = "topic"
	case strings.HasPrefix(id, "oc_"):
		kind = "group"
	case strings.HasPrefix(id, "ou_"):
		kind = "dm"
	}
	p := &proto.ApprovalMessagePreview{
		TargetName: larkExcerpt(meta.Chat, 120),
		TargetID:   id,
		TargetKind: kind,
		Mentions:   larkPreviewMentions(mentions, body),
	}
	p.Body, p.Truncated = larkPreviewBody(body, maxBodyRunes)
	return p
}

// larkPreviewBody keeps the body's newlines and cuts only past maxRunes, reporting the cut.
func larkPreviewBody(body string, maxRunes int) (string, bool) {
	maxRunes = proto.ApprovalInlinePreviewMaxChars(maxRunes)
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > maxRunes {
		return string(r[:maxRunes]), true
	}
	return body, false
}

// larkPreviewMentions merges the explicit mention list with `<at>` tags and plain `@name` words in the text,
// without duplicates, bounded in count and length.
func larkPreviewMentions(explicit []string, body string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label string) {
		label = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(label), "@"))
		if label == "" || len(out) >= larkPreviewMaxMentions {
			return
		}
		label = larkExcerpt(label, larkPreviewMaxMentionRunes)
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	for _, m := range explicit {
		add(m)
	}
	for _, m := range larkAtTagRe.FindAllStringSubmatch(body, larkPreviewMaxMentions) {
		add(m[1])
	}
	for _, m := range larkAtNameRe.FindAllStringSubmatch(body, larkPreviewMaxMentions) {
		add(m[1])
	}
	return out
}

// larkCLIMessageParts reads the text and target of a static `lark-cli im +messages-send|+messages-reply` call.
// ok is false for any other command, a dynamic ($) argument, or a body it cannot read as plain text.
func larkCLIMessageParts(c larkCall) (body, target string, ok bool) {
	var send bool
	switch c.Path {
	case "/im/+messages-send":
		send = true
	case "/im/+messages-reply":
	default:
		return "", "", false
	}
	seen := make(map[string]bool)
	for args := c.Args; len(args) > 0; {
		if len(args) >= 2 && args[0] == "im" && "/im/"+args[1] == c.Path && !seen["im"] {
			seen["im"] = true
			args = args[2:]
			continue
		}
		name, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if seen[name] {
			return "", "", false
		}
		seen[name] = true
		if name == "--confirm-send" && !inline {
			continue
		}
		if !inline {
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				return "", "", false
			}
			value, args = args[0], args[1:]
		}
		if strings.TrimSpace(value) == "" || strings.Contains(value, "$") || hasUnsafeDisplay(value, true) {
			return "", "", false
		}
		switch name {
		case "--text", "--markdown", "--content":
			if body != "" {
				return "", "", false
			}
			body = value
			if name == "--content" {
				if !strings.HasPrefix(strings.TrimSpace(value), "{") {
					return "", "", false
				}
				body, ok = parseCleanContentText([]byte(value))
				if !ok {
					return "", "", false
				}
			}
		case "--chat-id", "--user-id", "--message-id":
			if target != "" || send == (name == "--message-id") {
				return "", "", false
			}
			target = value
		case "--as":
			if value != "user" {
				return "", "", false
			}
		case "--msg-type":
			if value != "text" {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return body, target, body != "" && target != ""
}
