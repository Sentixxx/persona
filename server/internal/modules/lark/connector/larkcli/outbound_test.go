package larkcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func writeFakeOutboundCLI(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-outbound.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  case "${LARKCLI_OUTBOUND_AUTH:-default}" in
    send_as_user)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user"]}}}'
      ;;
    not_logged_in)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"not_logged_in","tokenStatus":"missing"}}}'
      ;;
    *)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly"]}}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  case "$ident:$chat" in
    bot:oc_example_nobot_group)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_nobot_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_nobot_group","name":"Private Project","chat_mode":"group","chat_type":"group"}}'
      ;;
    bot:oc_example_owner_dm)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_owner_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    bot:oc_example_bot_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_bot_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    *:oc_example_excluded)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_excluded","name":"Secret Group","chat_mode":"group","chat_type":"group"}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  case "${LARKCLI_OUTBOUND_SEND:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    rate_limited)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_sent_42"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  msg=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--message-ids" ]; then msg="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  mode="${LARKCLI_OUTBOUND_MGET:-ok}"
  if [ "$ident" = "bot" ] && [ -n "${LARKCLI_OUTBOUND_MGET_BOT:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_BOT}"
  elif [ "$ident" = "user" ] && [ -n "${LARKCLI_OUTBOUND_MGET_USER:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_USER}"
  fi
  case "$mode" in
    missing_scope)
      printf '%s\n' '{"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:message:readonly"}}' >&2
      exit 1
      ;;
    forbidden)
      printf '%s\n' '{"error":{"type":"permission","subtype":"forbidden","message":"forbidden for this chat"}}' >&2
      exit 1
      ;;
    not_found)
      printf '%s\n' '{"error":{"type":"permission","subtype":"not_found","message":"message not found"}}' >&2
      exit 1
      ;;
    not_logged_in)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"not_logged_in","message":"not logged in"}}' >&2
      exit 1
      ;;
    expired)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
      exit 1
      ;;
  esac
  case "$msg" in
    om_example_parent_1)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_parent_1","chat_id":"oc_example_group"}]}}'
      ;;
    om_example_other_chat)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_other_chat","chat_id":"oc_example_other"}]}}'
      ;;
    om_example_missing)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-reply" ]; then
  case "${LARKCLI_OUTBOUND_REPLY:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    echo_parent)
      msg=""
      prev=""
      for arg in "$@"; do
        if [ "$prev" = "--message-id" ]; then msg="$arg"; fi
        prev="$arg"
      done
      printf '{"ok":true,"data":{"message_id":"%s"}}\n' "$msg"
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_reply_99"}}'
      ;;
  esac
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestLarkCLIOutboundPrepareOptionsAndVisibility(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	if !c.Manifest().Has(connectorwire.CapOutboundSend) {
		t.Fatal("larkcli manifest must declare CapOutboundSend")
	}
	if _, ok := connectorwire.OutboundSenderOf(c); !ok {
		t.Fatal("OutboundSenderOf(larkcli) = false, want true")
	}

	// Non-lark channel returns Supported: false.
	unsup, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "mail", Target: "example@example.com", Text: "hello",
	})
	if err != nil || unsup.Supported || len(unsup.Options) != 0 {
		t.Fatalf("non-lark prepare = %+v, err=%v", unsup, err)
	}

	// Default auth (no im:message:send_as_user, default bot): emits ONLY larkcli:bot (clean picker).
	prep, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || !prep.Supported || len(prep.Options) != 1 {
		t.Fatalf("group prepare = %+v, err=%v", prep, err)
	}
	if opt := prep.Options[0]; opt.OptionKey != "bot" || opt.Disabled || opt.Identity != connectorwire.OutboundIdentityBot ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Example Team" {
		t.Fatalf("bot option = %+v", opt)
	}

	// Bot not in group -> bot option is Disabled with clear reason, chat_scope=group.
	noBot, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_example_nobot_group", Text: "hello",
	})
	if err != nil || !noBot.Supported || len(noBot.Options) != 1 {
		t.Fatalf("nobot group prepare = %+v, err=%v", noBot, err)
	}
	if opt := noBot.Options[0]; !opt.Disabled || opt.UnavailableReason == "" ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Private Project" {
		t.Fatalf("nobot group option = %+v", opt)
	}

	// Owner 1:1 DM where bot is not in chat -> bot option disabled, chat_scope=owner_dm.
	ownerDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(ownerDM.Options) != 1 {
		t.Fatalf("owner dm prepare = %+v, err=%v", ownerDM, err)
	}
	if opt := ownerDM.Options[0]; !opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM {
		t.Fatalf("owner dm option = %+v", opt)
	}

	// Bot 1:1 DM where bot IS in chat -> bot option enabled, chat_scope=bot_dm.
	botDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_bot_dm", Text: "hello",
	})
	if err != nil || len(botDM.Options) != 1 {
		t.Fatalf("bot dm prepare = %+v, err=%v", botDM, err)
	}
	if opt := botDM.Options[0]; opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeBotDM {
		t.Fatalf("bot dm option = %+v", opt)
	}

	// Default identity is user, scope missing -> larkcli:user IS emitted, marked disabled with missing scope reason.
	prefCtx := connectorwire.WithPreferredOutboundIdentity(context.Background(), connectorwire.OutboundIdentityUser)
	withUserDisabled, err := c.PrepareOutbound(prefCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || len(withUserDisabled.Options) != 2 {
		t.Fatalf("preferred user prepare = %+v, err=%v", withUserDisabled, err)
	}
	if u := withUserDisabled.Options[1]; u.OptionKey != "user" || !u.Disabled || !strings.Contains(u.UnavailableReason, sendAsUserScope) {
		t.Fatalf("disabled user option = %+v", u)
	}

	// Auth with im:message:send_as_user scope -> larkcli:user IS emitted and enabled even when default is bot!
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r2 := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c2 := NewWithRunner(r2)
	withUserEnabled, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(withUserEnabled.Options) != 2 {
		t.Fatalf("send_as_user prepare = %+v, err=%v", withUserEnabled, err)
	}
	if u := withUserEnabled.Options[1]; u.OptionKey != "user" || u.Disabled || u.Identity != connectorwire.OutboundIdentityUser ||
		u.ChatScope != connectorwire.OutboundChatScopeOwnerDM || !strings.Contains(u.Label, "Example Owner") {
		t.Fatalf("enabled user option = %+v", u)
	}

	// Excluded chat under visibility rules must NOT expose chat name or chat scope.
	if err := c2.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	excl, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hello",
	})
	if err != nil || len(excl.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", excl, err)
	}
	for _, opt := range excl.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Secret Group") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded chat leaked metadata: %+v", opt)
		}
	}

	// Direct-chats visibility exclusion must suppress p2p DM metadata even after GetChat lookup.
	if err := c2.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDM, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(exclDM.Options) == 0 {
		t.Fatalf("excluded dm prepare = %+v, err=%v", exclDM, err)
	}
	for _, opt := range exclDM.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Example Peer") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded direct chat leaked metadata: %+v", opt)
		}
	}
}

func TestLarkCLIOutboundSendStrictIdentityAndNoFallback(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "send.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// Invalid option_key is refused without invoking CLI.
	bad, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bad", OptionKey: "admin", Channel: "lark", Target: "oc_example_group", Text: "hi",
	})
	if err != nil || bad.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bad option_key = %+v, err=%v", bad, err)
	}

	// Sending as bot invokes --as bot and returns receipt + recall_action + target.identity="bot".
	resBot, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bot", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Hello as bot",
	})
	if err != nil || resBot.Outcome != connectorwire.OutboundOutcomeSent || resBot.MessageRef != "om_example_sent_42" ||
		resBot.RecallAction != "message_send" || resBot.Target["identity"] != "bot" || resBot.Target["chat"] != "oc_example_group" {
		t.Fatalf("bot send = %+v, err=%v", resBot, err)
	}

	// Sending as user invokes --as user and records target.identity="user".
	resUser, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_user", OptionKey: "user", Channel: "larkcli", Target: "oc_example_group", Text: "Hello as user",
	})
	if err != nil || resUser.Outcome != connectorwire.OutboundOutcomeSent || resUser.Target["identity"] != "user" {
		t.Fatalf("user send = %+v, err=%v", resUser, err)
	}

	// Bot failure returns Refused and NEVER falls back to --as user.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "bot_not_in_chat")
	beforeLog, _ := os.ReadFile(logPath)
	failed, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_fail", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Should fail",
	})
	if err != nil || failed.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot_not_in_chat send = %+v, err=%v", failed, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") {
		t.Fatalf("bot failure fell back or used wrong identity: %q", delta)
	}

	// Rate limit maps to Unavailable.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "rate_limited")
	limited, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_limit", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Limited",
	})
	if err != nil || limited.Outcome != connectorwire.OutboundOutcomeUnavailable {
		t.Fatalf("rate_limited send = %+v, err=%v", limited, err)
	}
}

func TestLarkCLIOutboundReplyAndThreadFidelity(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "reply.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// 1. Non-oc_ target (e.g. phase 1 with private numeric target) returns immediately with ZERO CLI calls.
	nonOC, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "700123456", Text: "hi",
	})
	if err != nil || !nonOC.Supported || len(nonOC.Options) != 1 || !nonOC.Options[0].Disabled || nonOC.Options[0].ResolvedTarget != "" {
		t.Fatalf("non-oc prepare = %+v, err=%v", nonOC, err)
	}
	if _, statErr := os.Stat(logPath); !os.IsNotExist(statErr) {
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("non-oc prepare must make zero CLI calls, got log: %q", string(raw))
	}

	// 2. Native om_ reply (plain and thread) keeps options enabled with NO cross-channel hint.
	for _, inThread := range []bool{false, true} {
		native, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: "om_example_parent_1", ReplyInThread: inThread,
		})
		if err != nil || len(native.Options) != 2 {
			t.Fatalf("native prepare (inThread=%v) = %+v, err=%v", inThread, native, err)
		}
		for _, opt := range native.Options {
			if opt.Disabled || opt.Hint != "" {
				t.Fatalf("native om_ option (inThread=%v) should be enabled without hint: %+v", inThread, opt)
			}
		}
	}

	// 3. Cross-channel non-om_ plain quote-reply: enabled options stay enabled with explicit Hint;
	// already-disabled options (bot not in chat) keep their primary reason without misleading Hint.
	enCtx := i18n.With(context.Background(), i18n.En)
	crossQuote, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_nobot_group", Text: "hi",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || len(crossQuote.Options) != 2 {
		t.Fatalf("cross-channel quote prepare = %+v, err=%v", crossQuote, err)
	}
	if botOpt := crossQuote.Options[0]; !botOpt.Disabled || botOpt.Hint != "" ||
		botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("disabled bot option on cross-channel quote = %+v", botOpt)
	}
	if userOpt := crossQuote.Options[1]; userOpt.Disabled ||
		userOpt.Hint != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_reply_as_new") {
		t.Fatalf("enabled user option on cross-channel quote = %+v", userOpt)
	}

	// 4. Cross-channel non-om_ thread reply (or empty reply_to with reply_in_thread): FAIL CLOSED!
	for _, badReply := range []string{"700987654", "", "om_", "om_bad id"} {
		crossThread, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || len(crossThread.Options) != 2 {
			t.Fatalf("cross-channel thread prepare (%q) = %+v, err=%v", badReply, crossThread, err)
		}
		for _, opt := range crossThread.Options {
			if !opt.Disabled || opt.Hint != "" ||
				opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_thread_unsupported") {
				t.Fatalf("cross-channel thread option (%q) must be disabled without hint: %+v", badReply, opt)
			}
		}
	}

	// Verify zh-Hans and ja localizations exist and are distinct from raw keys.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{
			"assistant-outbound.larkcli_cross_channel_thread_unsupported",
			"assistant-outbound.larkcli_cross_channel_reply_as_new",
			"assistant-outbound.larkcli_chat_excluded",
			"assistant-outbound.larkcli_reply_target_mismatch",
		} {
			got := i18n.T(lang, key)
			if got == "" || got == key {
				t.Fatalf("missing localization for %s %s: %q", lang, key, got)
			}
		}
	}

	// 5. SendOutbound with native om_ quote-reply invokes +messages-reply WITHOUT --reply-in-thread.
	beforeLog, _ := os.ReadFile(logPath)
	quoteRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_quote_1", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Quote reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: false,
	})
	if err != nil || quoteRes.Outcome != connectorwire.OutboundOutcomeSent ||
		quoteRes.MessageRef != "om_example_reply_99" || quoteRes.RecallAction != "message_send" ||
		quoteRes.Target["chat"] != "oc_example_group" || quoteRes.Target["identity"] != "bot" {
		t.Fatalf("native quote send = %+v, err=%v", quoteRes, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--message-id om_example_parent_1") ||
		!strings.Contains(delta, "--as bot") || strings.Contains(delta, "--reply-in-thread") {
		t.Fatalf("native quote CLI args = %q", delta)
	}

	// 6. SendOutbound with native om_ thread reply invokes +messages-reply WITH --reply-in-thread as user.
	beforeLog = afterLog
	threadRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_thread_1", OptionKey: "user", Channel: "lark",
		Target: "oc_example_group", Text: "Thread reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || threadRes.Outcome != connectorwire.OutboundOutcomeSent ||
		threadRes.MessageRef != "om_example_reply_99" || threadRes.Target["identity"] != "user" {
		t.Fatalf("native thread send = %+v, err=%v", threadRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--reply-in-thread") || !strings.Contains(delta, "--as user") {
		t.Fatalf("native thread CLI args = %q", delta)
	}

	// 7. Parent message_id echo guard: if CLI echoes the replied-to parent id, MessageRef MUST be cleared to "".
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "echo_parent")
	echoRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_echo_parent", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Topic reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || echoRes.Outcome != connectorwire.OutboundOutcomeSent || echoRes.MessageRef != "" {
		t.Fatalf("echoed parent message_ref must be cleared: %+v, err=%v", echoRes, err)
	}

	// 8. Cross-channel non-om_ thread reply fails closed (Refused) with ZERO CLI invocations!
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog, _ = os.ReadFile(logPath)
	for _, badReply := range []string{"700987654", "", "om_"} {
		refused, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_refuse_thread_" + badReply, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || refused.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("cross-channel thread send (%q) = %+v, err=%v, want refused", badReply, refused, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("refused cross-channel thread send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 9. Cross-channel non-om_ plain quote-reply falls back cleanly to +messages-send (matching PrepareOutbound Hint).
	beforeLog = afterLog
	fallbackRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_cross_quote", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "New chat message",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || fallbackRes.Outcome != connectorwire.OutboundOutcomeSent || fallbackRes.MessageRef != "om_example_sent_42" {
		t.Fatalf("cross-channel quote send = %+v, err=%v", fallbackRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-send") || strings.Contains(delta, "+messages-reply") {
		t.Fatalf("cross-channel quote CLI args = %q", delta)
	}

	// 10. Bot reply failure returns Refused and NEVER falls back to --as user or +messages-send.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "bot_not_in_chat")
	beforeLog = afterLog
	botFail, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_reply_bot_fail", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Bot reply fail",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || botFail.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot reply failure = %+v, err=%v, want refused", botFail, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("bot reply failure fell back: %q", delta)
	}

	// 11. Trimmed RequestKey is forwarded cleanly to CLI without whitespace.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog = afterLog
	trimRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "  rk_trimmed_1  ", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Trimmed key",
	})
	if err != nil || trimRes.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("trimmed RequestKey send = %+v, err=%v", trimRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--idempotency-key rk_trimmed_1 ") && !strings.HasSuffix(strings.TrimSpace(delta), "--idempotency-key rk_trimmed_1") {
		if !strings.Contains(delta, "--idempotency-key rk_trimmed_1") || strings.Contains(delta, "--idempotency-key   rk_trimmed_1") {
			t.Fatalf("RequestKey was not trimmed before CLI invocation: %q", delta)
		}
	}

	// 12. Same-chat reply_to ownership verification refuses cross-chat and missing messages with ZERO +messages-reply calls.
	beforeLog = afterLog
	for _, badMsg := range []string{"om_example_other_chat", "om_example_missing"} {
		mismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mismatch_" + badMsg, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Cross-chat spoof",
			ReplyTo: badMsg, ReplyInThread: false,
		})
		if err != nil || mismatch.Outcome != connectorwire.OutboundOutcomeRefused ||
			mismatch.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("mismatch (%s) = %+v, err=%v, want refused mismatch", badMsg, mismatch, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("cross-chat reply_to invoked write CLI: %q", delta)
	}

	// 13. In-memory inboxThings mismatch refuses with ZERO CLI calls.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_other": {Last: "om_example_mem_other"},
	}
	c.inboxMu.Unlock()
	beforeLog = afterLog
	memMismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_mem_mismatch", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Mem mismatch",
		ReplyTo: "om_example_mem_other", ReplyInThread: true,
	})
	if err != nil || memMismatch.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("in-memory mismatch = %+v, err=%v, want refused", memMismatch, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("in-memory mismatch invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 14. Strict fail-closed matrix on mget errors:
	// (a) mget returning not_found or pure forbidden (non-missing-scope) MUST fail closed (Refused, zero writes).
	beforeLog = afterLog
	for _, mode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET", mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mget_fail_" + mode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot mget=%s -> %+v, err=%v, want refused", mode, res, err)
		}
	}
	// (b) bot missing_scope + user not_found/forbidden MUST fail closed (Refused, zero writes).
	t.Setenv("LARKCLI_OUTBOUND_MGET", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_bot_ms_user_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot missing_scope + user %s -> %+v, err=%v, want refused", userMode, res, err)
		}
	}
	// (c) identity == "user" NEVER fails open on not_logged_in, expired, forbidden, or missing_scope!
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	for _, tc := range []struct {
		mode        string
		wantOutcome connectorwire.OutboundOutcome
	}{
		{"not_logged_in", connectorwire.OutboundOutcomeUnavailable},
		{"expired", connectorwire.OutboundOutcomeUnavailable},
		{"forbidden", connectorwire.OutboundOutcomeRefused},
		{"missing_scope", connectorwire.OutboundOutcomeRefused},
		{"not_found", connectorwire.OutboundOutcomeRefused},
	} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", tc.mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_user_fail_" + tc.mode, OptionKey: "user", Channel: "lark",
			Target: "oc_example_group", Text: "User must fail closed",
			ReplyTo: "om_example_parent_1", ReplyInThread: true,
		})
		if err != nil || res.Outcome != tc.wantOutcome {
			t.Fatalf("user mget=%s -> %+v, err=%v, want outcome=%s", tc.mode, res, err, tc.wantOutcome)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("fail-closed mget cases invoked write CLI: %q", delta)
	}
	// (d) Bot-only missing-scope fallback succeeds ONLY when bot lacks scope AND user lacks read capability (not_logged_in / missing_scope).
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_logged_in", "missing_scope"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		botOnlyRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_bot_only_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Bot only reply",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || botOnlyRes.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("bot-only missing_scope + user %s -> %+v, err=%v, want sent", userMode, botOnlyRes, err)
		}
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET", "ok")

	// 15. Visibility-excluded chats make ZERO CLI calls in PrepareOutbound, disable options, and refuse in SendOutbound with ZERO writes.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	beforeLog, _ = os.ReadFile(logPath)
	exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hi",
	})
	if err != nil || len(exclPrep.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", exclPrep, err)
	}
	for _, opt := range exclPrep.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") ||
			opt.ResolvedName != "" || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded prepare option = %+v", opt)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("explicitly excluded PrepareOutbound must make zero CLI calls: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	beforeLog = afterLog
	exclSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_send", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_excluded", Text: "Must refuse excluded",
	})
	if err != nil || exclSend.Outcome != connectorwire.OutboundOutcomeRefused ||
		exclSend.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") {
		t.Fatalf("excluded send = %+v, err=%v, want refused excluded", exclSend, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("excluded send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDMSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_dm", OptionKey: "user", Channel: "lark",
		Target: "oc_example_owner_dm", Text: "Must refuse excluded DM",
	})
	if err != nil || exclDMSend.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("excluded DM send = %+v, err=%v, want refused", exclDMSend, err)
	}
}

func countCLILogLines(t *testing.T, logPath, substr string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line != "" && strings.Contains(line, substr) {
			count++
		}
	}
	return count
}

func writeBarrierOutboundCLI(t *testing.T, logPath, readyDir, goDir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-barrier.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf 'ready\n' > "` + readyDir + `/auth.fifo"
  IFS= read -r _ < "` + goDir + `/auth.fifo"
  printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  printf 'ready\n' > "` + readyDir + `/chat.fifo"
  IFS= read -r _ < "` + goDir + `/chat.fifo"
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func startFIFOBarrier(t *testing.T, names []string) (readyDir, goDir string, arrived <-chan string, release func(...string), cleanup func()) {
	t.Helper()
	dir := t.TempDir()
	readyDir = filepath.Join(dir, "ready")
	goDir = filepath.Join(dir, "go")
	if err := os.MkdirAll(readyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goDir, 0o700); err != nil {
		t.Fatal(err)
	}

	readyFiles := make(map[string]*os.File, len(names))
	goFiles := make(map[string]*os.File, len(names))
	closeAll := func() {
		for _, f := range readyFiles {
			_ = f.Close()
		}
		for _, f := range goFiles {
			_ = f.Close()
		}
	}
	for _, name := range names {
		rp := filepath.Join(readyDir, name+".fifo")
		gp := filepath.Join(goDir, name+".fifo")
		if err := makeThreadTestFIFO(rp); err != nil {
			closeAll()
			t.Fatal(err)
		}
		if err := makeThreadTestFIFO(gp); err != nil {
			closeAll()
			t.Fatal(err)
		}
		// Open both FIFOs synchronously with O_RDWR before launching readers or
		// returning: writes to readyF/goF never block even if a subprocess exits
		// early, and cleanup wakes every blocked Read without ENXIO races.
		rf, err := os.OpenFile(rp, os.O_RDWR, 0)
		if err != nil {
			closeAll()
			t.Fatal(err)
		}
		readyFiles[name] = rf
		gf, err := os.OpenFile(gp, os.O_RDWR, 0)
		if err != nil {
			closeAll()
			t.Fatal(err)
		}
		goFiles[name] = gf
	}

	arrCh := make(chan string, len(names))
	var readyWG sync.WaitGroup
	for _, name := range names {
		rf := readyFiles[name]
		readyWG.Add(1)
		go func(k string, f *os.File) {
			defer readyWG.Done()
			buf := make([]byte, 32)
			n, err := f.Read(buf)
			if err == nil && n > 0 && strings.HasPrefix(string(buf[:n]), "ready") {
				arrCh <- k
			}
		}(name, rf)
	}

	var (
		mu       sync.Mutex
		released = make(map[string]bool, len(names))
		closed   bool
	)
	release = func(targets ...string) {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return
		}
		if len(targets) == 0 {
			targets = names
		}
		for _, name := range targets {
			if released[name] {
				continue
			}
			if gf, ok := goFiles[name]; ok {
				released[name] = true
				_, _ = gf.WriteString("go\n")
			}
		}
	}

	var cleanupOnce sync.Once
	cleanup = func() {
		cleanupOnce.Do(func() {
			mu.Lock()
			if !closed {
				for _, name := range names {
					if !released[name] {
						released[name] = true
						_, _ = goFiles[name].WriteString("go\n")
					}
					_, _ = readyFiles[name].WriteString("abort\n")
				}
			}
			mu.Unlock()
			readyWG.Wait()
			mu.Lock()
			if !closed {
				closed = true
				closeAll()
			}
			mu.Unlock()
		})
	}
	t.Cleanup(cleanup)
	return readyDir, goDir, arrCh, release, cleanup
}

func TestLarkCLIOutboundPreparePreflightConcurrencyAndReuse(t *testing.T) {
	requirePOSIXThreadTest(t)

	logPath := filepath.Join(t.TempDir(), "barrier.log")
	names := []string{"chat", "auth"}
	readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)
	bin := writeBarrierOutboundCLI(t, logPath, readyDir, goDir)

	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
	c := NewWithRunner(r)

	prepCtx, cancel := context.WithTimeout(i18n.With(context.Background(), i18n.En), 5*time.Second)
	defer cancel()

	type prepOutcome struct {
		res connectorwire.OutboundPrepareResult
		err error
	}
	done := make(chan prepOutcome, 1)
	go func() {
		res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Shipping now.",
			ReplyTo: "om_example_parent_1",
		})
		done <- prepOutcome{res: res, err: err}
	}()

	seen := map[string]bool{}
	deadline := time.After(4 * time.Second)
	for len(seen) < len(names) {
		select {
		case k := <-arrived:
			seen[k] = true
		case <-deadline:
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatalf("preflight calls did not execute concurrently; arrived=%v want=%v", seen, names)
		}
	}

	release()
	out := <-done
	cleanup()

	if out.err != nil || !out.res.Supported || len(out.res.Options) != 2 {
		t.Fatalf("concurrent PrepareOutbound = %+v, err=%v", out.res, out.err)
	}
	for _, opt := range out.res.Options {
		if opt.Disabled {
			t.Fatalf("expected enabled option %s, got %+v", opt.OptionKey, opt)
		}
		if opt.ResolvedName != "Example Team" {
			t.Fatalf("option %s ResolvedName = %q, want Example Team", opt.OptionKey, opt.ResolvedName)
		}
	}
	if got := countCLILogLines(t, logPath, "+messages-mget"); got != 0 {
		t.Fatalf("+messages-mget invoked %d times, want 0", got)
	}
}

func TestLarkCLIOutboundPreparePreflightExclusionZeroLeakage(t *testing.T) {
	requirePOSIXThreadTest(t)
	enCtx := i18n.With(context.Background(), i18n.En)
	wantExcluded := i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded")

	t.Run("direct-chats exclusion skips speculative mget and leaks zero metadata", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "excl-dm.log")
		bin := writeFakeOutboundCLI(t, logPath)
		t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)
		if err := c.SetManagedInboxVisibility(nil, true); err != nil {
			t.Fatal(err)
		}

		res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_bot_dm",
			Text:    "Private reply",
			ReplyTo: "om_example_bot_dm",
		})
		if err != nil || !res.Supported || len(res.Options) != 2 {
			t.Fatalf("direct-excluded prepare = %+v, err=%v", res, err)
		}
		for _, opt := range res.Options {
			if !opt.Disabled || opt.UnavailableReason != wantExcluded ||
				opt.ResolvedName != "" || opt.Detail != "" || opt.Hint != "" ||
				opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
				t.Fatalf("direct-excluded option leaked metadata: %+v", opt)
			}
		}
		if got := countCLILogLines(t, logPath, "+messages-mget"); got != 0 {
			t.Fatalf("direct-chats excluded DM invoked +messages-mget %d times, want 0", got)
		}
	})

	t.Run("exclusion during concurrent preflight hides all metadata", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "excl-toctou-cancel.log")
		names := []string{"chat", "auth"}
		readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)
		bin := writeBarrierOutboundCLI(t, logPath, readyDir, goDir)

		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		prepCtx, cancel := context.WithTimeout(enCtx, 5*time.Second)
		defer cancel()

		type prepOutcome struct {
			res connectorwire.OutboundPrepareResult
			err error
		}
		done := make(chan prepOutcome, 1)
		go func() {
			res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
				Channel: "larkcli",
				Target:  "oc_example_group",
				Text:    "Sensitive reply",
				ReplyTo: "om_example_parent_1",
			})
			done <- prepOutcome{res: res, err: err}
		}()

		seen := map[string]bool{}
		deadline := time.After(4 * time.Second)
		for len(seen) < len(names) {
			select {
			case k := <-arrived:
				seen[k] = true
			case <-deadline:
				release()
				cancel()
				<-done
				_, _ = r.AuthStatus(context.Background())
				cleanup()
				t.Fatalf("TOCTOU preflight calls did not enter concurrently; arrived=%v", seen)
			}
		}

		if err := c.SetManagedInboxVisibility([]string{"oc_example_group"}, false); err != nil {
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatal(err)
		}

		release("chat", "auth")
		var out prepOutcome
		select {
		case out = <-done:
		case <-time.After(3 * time.Second):
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatal("PrepareOutbound hung after exclusion")
		}
		release()
		cleanup()

		if out.err != nil || !out.res.Supported || len(out.res.Options) != 2 {
			t.Fatalf("TOCTOU-excluded prepare = %+v, err=%v", out.res, out.err)
		}
		for _, opt := range out.res.Options {
			if !opt.Disabled || opt.UnavailableReason != wantExcluded ||
				opt.ResolvedName != "" || opt.Detail != "" || opt.Hint != "" ||
				opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
				t.Fatalf("TOCTOU-excluded option leaked metadata: %+v", opt)
			}
		}
	})
}
