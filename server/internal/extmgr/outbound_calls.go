package extmgr

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Bounds for outbound prepare fan-out and single-channel dispatch. Variables
// so tests can tighten timeouts deterministically without sleeping.
var (
	outboundPrepareTimeout = 4 * time.Second
	outboundSendTimeout    = 30 * time.Second
)

const (
	maxOutboundOptionsPerConnector = 16
	maxOutboundOptionKeyBytes      = 128
	maxOutboundResolvedTargetBytes = 256
	maxOutboundLabelRunes          = 80
	maxOutboundDetailRunes         = 160
	maxOutboundResolvedNameRunes   = 120
	maxOutboundReasonRunes         = 200
	maxOutboundHintRunes           = 200
	maxOutboundActionBytes         = 200
	maxOutboundTargetEntries       = 16
	maxOutboundTargetKeyBytes      = 64
	maxOutboundTargetValueBytes    = 200
)

func outboundChannelFamily(channel string) string {
	switch strings.TrimSpace(channel) {
	case "larkcli", "lark":
		return "lark"
	default:
		return strings.TrimSpace(channel)
	}
}

// outboundPrepare fans out read-only PrepareOutbound calls concurrently across
// every enabled connector declaring CapOutboundSend. A single connector failing
// or timing out degrades only that connector's option to disabled and never
// blocks other connectors.
func (h *Manager) outboundPrepare(ctx context.Context, p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	channel := outboundChannelFamily(p.Channel)
	target := strings.TrimSpace(p.Target)
	if channel == "" || target == "" {
		return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare requires channel and target")
	}
	if h.connectors == nil {
		return assistantwire.InboxOutboundPrepareResult{}, nil
	}

	type candidate struct {
		conn   connector.Connector
		sender connector.OutboundSender
	}
	var candidates []candidate
	for _, c := range h.connectors.All() {
		if c == nil || !h.connectors.Enabled(c.ID()) {
			continue
		}
		if s, ok := connector.OutboundSenderOf(c); ok {
			candidates = append(candidates, candidate{conn: c, sender: s})
		}
	}
	if len(candidates) == 0 {
		return assistantwire.InboxOutboundPrepareResult{}, nil
	}

	prepCtx, cancel := context.WithTimeout(ctx, outboundPrepareTimeout)
	defer cancel()
	if p.DefaultIdentity.Valid() {
		prepCtx = connectorwire.WithPreferredOutboundIdentity(prepCtx, p.DefaultIdentity)
	}

	req := connectorwire.OutboundPrepare{
		Channel:  channel,
		Target:   target,
		Text:     p.Text,
		Mentions: p.Mentions,
	}

	perConnector := make([][]assistantwire.InboxOutboundOption, len(candidates))
	var wg sync.WaitGroup
	for i, cand := range candidates {
		wg.Add(1)
		go func(idx int, cand candidate) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					if h != nil && h.opts.Logf != nil {
						h.logf("extmgr: outbound prepare panicked in connector %s: %T", cand.conn.ID(), rec)
					}
					perConnector[idx] = []assistantwire.InboxOutboundOption{
						degradedOutboundOption(cand.conn, errors.New("sender preparation failed unexpectedly")),
					}
				}
			}()
			res, err := cand.sender.PrepareOutbound(prepCtx, req)
			if err != nil {
				perConnector[idx] = []assistantwire.InboxOutboundOption{degradedOutboundOption(cand.conn, err)}
				return
			}
			if !res.Supported {
				return
			}
			perConnector[idx] = sanitizePreparedOptions(cand.conn, res.Options)
		}(i, cand)
	}
	wg.Wait()

	var all []assistantwire.InboxOutboundOption
	for _, opts := range perConnector {
		all = append(all, opts...)
	}
	sortOutboundOptions(all)
	return assistantwire.InboxOutboundPrepareResult{Options: all}, nil
}

// outboundSend dispatches one owner-approved message strictly to the single
// chosen (connector, option_key). It never falls back to another connector or
// identity on failure.
func (h *Manager) outboundSend(ctx context.Context, p assistantwire.InboxOutboundSendParams) (assistantwire.InboxOutboundSendResult, error) {
	connID := strings.TrimSpace(p.Connector)
	optKey := strings.TrimSpace(p.OptionKey)
	reqKey := strings.TrimSpace(p.RequestKey)
	channel := outboundChannelFamily(p.Channel)
	target := strings.TrimSpace(p.Target)
	if connID == "" || optKey == "" || reqKey == "" || channel == "" || target == "" || strings.TrimSpace(p.Text) == "" {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires connector, option_key, request_key, channel, target and text",
		}, nil
	}
	if h.connectors == nil || !h.connectors.Enabled(connID) {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  "the selected sender connector is unavailable",
		}, nil
	}
	c := h.connectorOf(connID)
	sender, ok := connector.OutboundSenderOf(c)
	if !ok {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  "the selected sender connector does not support outbound sending",
		}, nil
	}

	sendCtx, cancel := context.WithTimeout(ctx, outboundSendTimeout)
	defer cancel()

	res, err := h.invokeOutboundSendSafe(sendCtx, connID, sender, connectorwire.OutboundSend{
		RequestKey:     reqKey,
		OptionKey:      optKey,
		Channel:        channel,
		Target:         target,
		ResolvedTarget: sanitizeOutboundToken(p.ResolvedTarget, maxOutboundResolvedTargetBytes),
		Text:           p.Text,
		Mentions:       p.Mentions,
	})
	if err != nil {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  sanitizeOutboundDisplay(err.Error(), maxOutboundReasonRunes),
		}, nil
	}
	outcome := res.Outcome
	if !outcome.Valid() {
		outcome = connectorwire.OutboundOutcomeUnknown
	}
	out := assistantwire.InboxOutboundSendResult{
		Outcome: outcome,
		Reason:  sanitizeOutboundDisplay(res.Reason, maxOutboundReasonRunes),
	}
	if outcome == connectorwire.OutboundOutcomeSent || outcome == connectorwire.OutboundOutcomeAlreadyDelivered {
		out.MessageRef = proto.CleanMessageRef(res.MessageRef)
		out.RecallAction = sanitizeOutboundRecallAction(res.RecallAction)
		out.Target = sanitizeOutboundTargetMap(res.Target)
	}
	return out, nil
}

func (h *Manager) invokeOutboundSendSafe(ctx context.Context, connID string, sender connector.OutboundSender, req connectorwire.OutboundSend) (res connectorwire.OutboundSendResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			if h != nil && h.opts.Logf != nil {
				h.logf("extmgr: outbound send panicked in connector %s: %T", connID, rec)
			}
			res = connectorwire.OutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeUnknown,
				Reason:  "could not confirm whether the message was sent",
			}
			err = nil
		}
	}()
	return sender.SendOutbound(ctx, req)
}

func degradedOutboundOption(c connector.Connector, err error) assistantwire.InboxOutboundOption {
	connID := c.ID()
	label := sanitizeOutboundDisplay(c.Name(), maxOutboundLabelRunes)
	if label == "" {
		label = connID
	}
	optKey := "unavailable"
	identity := connectorwire.OutboundIdentityUser
	if connID == "larkcli" {
		optKey = "bot"
		identity = connectorwire.OutboundIdentityBot
	}
	reason := "sender is unavailable right now"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "timed out checking sender availability"
	} else if msg := sanitizeOutboundDisplay(err.Error(), maxOutboundReasonRunes); msg != "" {
		reason = msg
	}
	return assistantwire.InboxOutboundOption{
		Key:               proto.SenderKey(connID + ":" + optKey),
		Connector:         connID,
		OptionKey:         optKey,
		Label:             label,
		Identity:          identity,
		ChatScope:         connectorwire.OutboundChatScopeUnknown,
		Disabled:          true,
		UnavailableReason: reason,
	}
}

func sanitizePreparedOptions(c connector.Connector, raw []connectorwire.OutboundOption) []assistantwire.InboxOutboundOption {
	connID := c.ID()
	fallbackLabel := sanitizeOutboundDisplay(c.Name(), maxOutboundLabelRunes)
	if fallbackLabel == "" {
		fallbackLabel = connID
	}
	limit := min(len(raw), maxOutboundOptionsPerConnector)
	seen := make(map[string]struct{}, limit)
	out := make([]assistantwire.InboxOutboundOption, 0, limit)
	for _, opt := range raw[:limit] {
		optKey := sanitizeOutboundOptionKey(opt.OptionKey)
		if optKey == "" || !opt.Identity.Valid() {
			continue
		}
		if _, dup := seen[optKey]; dup {
			continue
		}
		seen[optKey] = struct{}{}
		label := sanitizeOutboundDisplay(opt.Label, maxOutboundLabelRunes)
		if label == "" {
			label = fallbackLabel
		}
		scope := opt.ChatScope
		if !scope.Valid() {
			scope = connectorwire.OutboundChatScopeUnknown
		}
		out = append(out, assistantwire.InboxOutboundOption{
			Key:               proto.SenderKey(connID + ":" + optKey),
			Connector:         connID,
			OptionKey:         optKey,
			Label:             label,
			Detail:            sanitizeOutboundDisplay(opt.Detail, maxOutboundDetailRunes),
			Identity:          opt.Identity,
			ChatScope:         scope,
			ResolvedTarget:    sanitizeOutboundToken(opt.ResolvedTarget, maxOutboundResolvedTargetBytes),
			ResolvedName:      sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundResolvedNameRunes),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, maxOutboundReasonRunes),
			Hint:              sanitizeOutboundDisplay(opt.Hint, maxOutboundHintRunes),
		})
	}
	return out
}

func sortOutboundOptions(opts []assistantwire.InboxOutboundOption) {
	rank := func(o assistantwire.InboxOutboundOption) int {
		if o.Connector == "larkcli" {
			if o.OptionKey == "bot" {
				return 0
			}
			return 1
		}
		return 2
	}
	sort.SliceStable(opts, func(i, j int) bool {
		ri, rj := rank(opts[i]), rank(opts[j])
		if ri != rj {
			return ri < rj
		}
		if opts[i].Connector != opts[j].Connector {
			return opts[i].Connector < opts[j].Connector
		}
		if opts[i].Connector == "larkcli" && opts[i].OptionKey != opts[j].OptionKey {
			return opts[i].OptionKey < opts[j].OptionKey
		}
		return false
	})
}

func isUnsafeOutboundBidi(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

// stripUnsafeOutboundDisplay removes ANSI/CSI/OSC escape sequences, C0/C1
// control characters, Unicode BiDi controls, line/paragraph separators, and
// invalid UTF-8 bytes from untrusted plugin-supplied display strings.
func stripUnsafeOutboundDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnsafeOutboundBidi(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeOutboundDisplay(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

func sanitizeOutboundOptionKey(raw string) string {
	key := strings.TrimSpace(raw)
	if key == "" || len(key) > maxOutboundOptionKeyBytes || !utf8.ValidString(key) {
		return ""
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || isUnsafeOutboundBidi(r) {
			return ""
		}
	}
	return key
}

// sanitizeOutboundRecallAction enforces a strict non-gate action token
// matching ^[A-Za-z0-9._:-]+$ (no whitespace, no '/') so no plugin can ever
// emit "METHOD /path" and collide with sent_recall_gate.go:isGateCall.
func sanitizeOutboundRecallAction(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxOutboundActionBytes {
		return ""
	}
	for i := 0; i < len(val); i++ {
		ch := val[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == ':' || ch == '-'
		if !ok {
			return ""
		}
	}
	return val
}

func isReservedOutboundTargetKey(key string) bool {
	switch strings.ToLower(key) {
	case "command", "chat", "identity", "connector":
		return true
	default:
		return false
	}
}

func sanitizeOutboundToken(raw string, maxBytes int) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxBytes || !utf8.ValidString(val) {
		return ""
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || isUnsafeOutboundBidi(r) {
			return ""
		}
	}
	return val
}

func sanitizeOutboundTargetMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), maxOutboundTargetEntries))
	for _, k := range keys {
		if len(out) >= maxOutboundTargetEntries {
			break
		}
		ck := sanitizeOutboundToken(k, maxOutboundTargetKeyBytes)
		if ck == "" || isReservedOutboundTargetKey(ck) {
			continue
		}
		cv := sanitizeOutboundToken(in[k], maxOutboundTargetValueBytes)
		if cv == "" {
			continue
		}
		out[ck] = cv
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
