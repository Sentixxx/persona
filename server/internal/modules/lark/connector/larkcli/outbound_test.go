package larkcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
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
