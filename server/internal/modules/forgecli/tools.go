package forgecli

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type ciTools struct{ *source }

func (t *ciTools) Tools() []proto.Tool {
	return []proto.Tool{{
		Name:        t.ID() + "_fetch_ci_log",
		Description: i18n.T(i18n.Resolve(t.host.Language()), "forge-cli.ci_tool"),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"thread":{"type":"string"}},"required":["thread"],"additionalProperties":false}`),
	}}
}

func (t *ciTools) Call(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if name != t.ID()+"_fetch_ci_log" {
		return "", t.toolError(ctx, "forge-cli.invalid_arguments")
	}
	thread, _, err := t.readToolArgs(ctx, raw, false)
	if err != nil {
		return "", err
	}
	output, err := t.runTool(ctx, bindArgs(t.cfg.log, thread, ""))
	return string(output), err
}

type commentTools struct{ *source }

func (t *commentTools) Actions() []proto.Tool {
	return []proto.Tool{{
		Name:        t.ID() + "_post_comment",
		Description: i18n.T(i18n.Resolve(t.host.Language()), "forge-cli.comment_tool"),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"thread":{"type":"string"},"body":{"type":"string"}},"required":["thread","body"],"additionalProperties":false}`),
	}}
}

func (t *commentTools) Describe(ctx context.Context, name string, raw json.RawMessage) (connectorwire.Action, string, error) {
	action := connectorwire.Action{Name: name}
	if name != t.ID()+"_post_comment" {
		return action, "", t.toolError(ctx, "forge-cli.invalid_arguments")
	}
	if t.host.InboxBlocked(t.ID()) {
		return action, "", t.toolError(ctx, "forge-cli.blocked")
	}
	thread, body, err := t.readToolArgs(ctx, raw, true)
	if err != nil {
		return action, "", err
	}
	summary := i18n.T(t.lang(ctx), "forge-cli.comment_card", i18n.Args{
		"provider": i18n.Verbatim(t.cfg.title), "thread": i18n.Verbatim(strconv.Quote(thread)), "body": i18n.Verbatim(body),
	})
	return action, summary, nil
}

func (t *commentTools) Do(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if !t.host.OwnerConfirmed(ctx) {
		return "", t.toolError(ctx, "forge-cli.confirmation_required")
	}
	if name != t.ID()+"_post_comment" {
		return "", t.toolError(ctx, "forge-cli.invalid_arguments")
	}
	thread, body, err := t.readToolArgs(ctx, raw, true)
	if err != nil {
		return "", err
	}
	if _, err := t.runTool(ctx, bindArgs(t.cfg.comment, thread, body)); err != nil {
		return "", err
	}
	return i18n.T(t.lang(ctx), "forge-cli.comment_posted"), nil
}

func (s *source) lang(ctx context.Context) i18n.Lang {
	return i18n.From(ctx).Or(i18n.Resolve(s.host.Language()))
}

func (s *source) toolError(ctx context.Context, key string) error {
	return errors.New(i18n.T(s.lang(ctx), key))
}

func (s *source) readToolArgs(ctx context.Context, raw json.RawMessage, withBody bool) (string, string, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return "", "", s.toolError(ctx, "forge-cli.invalid_arguments")
	}
	var problems []error
	obj := parseObject(raw, "$", &problems)
	thread := field[string](obj, "thread", true)
	var body string
	if withBody {
		obj.rejectUnknown("thread", "body")
		body = field[string](obj, "body", true)
		if strings.TrimSpace(body) == "" || utf8.RuneCountInString(body) > 4000 ||
			strings.IndexFunc(body, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' }) >= 0 {
			return "", "", s.toolError(ctx, "forge-cli.invalid_body")
		}
	} else {
		obj.rejectUnknown("thread")
	}
	if len(problems) != 0 || !targetValue(thread) {
		return "", "", s.toolError(ctx, "forge-cli.invalid_arguments")
	}
	return thread, body, nil
}

func (s *source) runTool(ctx context.Context, argv []string) ([]byte, error) {
	if s.host.InboxBlocked(s.ID()) {
		return nil, s.toolError(ctx, "forge-cli.blocked")
	}
	output, err := s.runner.run(ctx, argv)
	switch {
	case err == nil:
		return output, nil
	case errors.As(err, new(authExpiredError)):
		if dirty, saveErr := s.noteAuthExpired(ctx, time.Now().UTC()); saveErr != nil {
			s.host.Logf("%s: save sign-in notice: %v", s.ID(), saveErr)
		} else if dirty {
			select {
			case s.notice <- struct{}{}:
			default:
			}
		}
		return nil, s.toolError(ctx, "forge-cli.login_notice")
	case errors.Is(err, context.DeadlineExceeded):
		return nil, s.toolError(ctx, "forge-cli.timeout")
	case errors.Is(err, errOutputLimit):
		return nil, s.toolError(ctx, "forge-cli.output_limit")
	case errors.Is(err, context.Canceled):
		return nil, err
	default:
		return nil, s.toolError(ctx, "forge-cli.command_failed")
	}
}
