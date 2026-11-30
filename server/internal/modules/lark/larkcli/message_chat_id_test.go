package larkcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFakeMessageLookupCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-mget.sh")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
case "${LARKCLI_MGET_MODE:-ok_messages}" in
  ok_messages)
    printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_1","chat_id":"oc_example_group"}]}}'
    ;;
  ok_items)
    printf '%s\n' '{"ok":true,"data":{"items":[{"message_id":"om_example_1","chat_id":"oc_example_group"}]}}'
    ;;
  err_not_found_subtype)
    printf '%s\n' '{"error":{"type":"permission","subtype":"not_found","message":"message not found"}}' >&2
    exit 1
    ;;
  err_not_found_code)
    printf '%s\n' '{"code":230011,"msg":"message withdrawn"}' >&2
    exit 1
    ;;
  exit0_not_found)
    printf '%s\n' '{"ok":false,"code":230001,"msg":"invalid message id"}'
    ;;
  err_missing_scope_sub)
    printf '%s\n' '{"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:message:readonly"}}' >&2
    exit 1
    ;;
  err_missing_scope_code)
    printf '%s\n' '{"code":99991672,"msg":"no permission"}' >&2
    exit 1
    ;;
  exit0_missing_scope)
    printf '%s\n' '{"ok":false,"code":99991679,"msg":"missing scope"}'
    ;;
  err_forbidden_pure)
    printf '%s\n' '{"error":{"type":"permission","subtype":"forbidden","message":"access denied to this chat"}}' >&2
    exit 1
    ;;
  exit0_forbidden_pure)
    printf '%s\n' '{"ok":false,"error":{"type":"permission","subtype":"permission_denied","message":"denied"}}'
    ;;
  err_bot_not_in_chat)
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
    ;;
  err_not_logged_in)
    printf '%s\n' '{"error":{"type":"authentication","subtype":"not_logged_in","message":"please login"}}' >&2
    exit 1
    ;;
  err_expired)
    printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestMessageChatIDAsClassification(t *testing.T) {
	bin := writeFakeMessageLookupCLI(t)
	r := New(Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	ctx := context.Background()

	// Invalid inputs fail fast without spawning CLI.
	if _, _, err := r.MessageChatIDAs(ctx, "admin", "om_example_1"); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("invalid identity err = %v, want ErrInvalidIdentity", err)
	}
	if _, _, err := r.MessageChatIDAs(ctx, "bot", "--flag"); !errors.Is(err, ErrInvalidMessageID) {
		t.Fatalf("invalid message id err = %v, want ErrInvalidMessageID", err)
	}

	// Both messages[] and items[] payloads return (chat_id, true, nil).
	for _, mode := range []string{"ok_messages", "ok_items"} {
		t.Setenv("LARKCLI_MGET_MODE", mode)
		cid, found, err := r.MessageChatIDAs(ctx, "bot", "om_example_1")
		if err != nil || !found || cid != "oc_example_group" {
			t.Fatalf("mode=%s -> (%q, %v, %v), want (oc_example_group, true, nil)", mode, cid, found, err)
		}
	}

	// not_found variants ALWAYS return ("", false, nil), NEVER ErrMessageReadScopeMissing.
	for _, mode := range []string{"err_not_found_subtype", "err_not_found_code", "exit0_not_found"} {
		t.Setenv("LARKCLI_MGET_MODE", mode)
		cid, found, err := r.MessageChatIDAs(ctx, "bot", "om_example_1")
		if err != nil || found || cid != "" {
			t.Fatalf("mode=%s -> (%q, %v, %v), want (\"\", false, nil)", mode, cid, found, err)
		}
	}

	// Explicit OAuth missing-scope returns ErrMessageReadScopeMissing + KindMissingPermission.
	for _, mode := range []string{"err_missing_scope_sub", "err_missing_scope_code", "exit0_missing_scope"} {
		t.Setenv("LARKCLI_MGET_MODE", mode)
		_, found, err := r.MessageChatIDAs(ctx, "bot", "om_example_1")
		if found || !errors.Is(err, ErrMessageReadScopeMissing) || KindOf(err) != KindMissingPermission {
			t.Fatalf("mode=%s -> found=%v err=%v (kind=%v), want ErrMessageReadScopeMissing", mode, found, err, KindOf(err))
		}
	}

	// Pure forbidden/permission_denied returns KindMissingPermission WITHOUT ErrMessageReadScopeMissing.
	for _, mode := range []string{"err_forbidden_pure", "exit0_forbidden_pure"} {
		t.Setenv("LARKCLI_MGET_MODE", mode)
		_, found, err := r.MessageChatIDAs(ctx, "bot", "om_example_1")
		if found || KindOf(err) != KindMissingPermission || errors.Is(err, ErrMessageReadScopeMissing) {
			t.Fatalf("mode=%s -> found=%v err=%v (kind=%v), want pure KindMissingPermission without ErrMessageReadScopeMissing",
				mode, found, err, KindOf(err))
		}
	}

	// Bot not in chat, not_logged_in, and expired map cleanly.
	for _, tc := range []struct {
		mode string
		want ErrorKind
	}{
		{"err_bot_not_in_chat", KindBotNotInChat},
		{"err_not_logged_in", KindNotLoggedIn},
		{"err_expired", KindExpired},
	} {
		t.Setenv("LARKCLI_MGET_MODE", tc.mode)
		_, found, err := r.MessageChatIDAs(ctx, "user", "om_example_1")
		if found || KindOf(err) != tc.want || errors.Is(err, ErrMessageReadScopeMissing) {
			t.Fatalf("mode=%s -> found=%v err=%v (kind=%v), want kind=%v", tc.mode, found, err, KindOf(err), tc.want)
		}
	}
}
