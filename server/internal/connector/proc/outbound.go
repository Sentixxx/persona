package proc

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Outbound message sending through a connector program (connector.OutboundSender):
// a proxy implements every interface and is an OutboundSender only when its
// manifest declares CapOutboundSend. Each method re-checks that declaration.

var _ connector.OutboundSender = (*Conn)(nil)

const outboundReasonMost = 240

// PrepareOutbound asks the program for its read-only sender options before an
// outbound approval card or sender picker is shown.
func (c *Conn) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	if !c.Manifest().Has(connector.CapOutboundSend) {
		return connector.OutboundPrepareResult{Supported: false}, nil
	}
	if err := serve.SanitizeOutboundPrepareParams(&req); err != nil {
		return connector.OutboundPrepareResult{}, err
	}
	var out serve.OutboundPrepareResult
	if err := c.call(ctx, serve.MOutboundPrepare, req, &out); err != nil {
		return connector.OutboundPrepareResult{}, outboundPrepareError(c.cfg.Name, err)
	}
	return serve.SanitizeOutboundPrepareResult(out), nil
}

// SendOutbound asks the program to deliver one owner-approved message via the
// selected option_key. Transport/timeout/unrecognized responses map honestly to
// OutboundOutcomeUnknown, never to sent or refused.
func (c *Conn) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	if !c.Manifest().Has(connector.CapOutboundSend) {
		return connector.OutboundSendResult{
			Outcome: connector.OutboundOutcomeUnavailable,
			Reason:  c.cfg.Name + " does not support outbound sending",
		}, nil
	}
	if err := serve.SanitizeOutboundSendParams(&req); err != nil {
		return connector.OutboundSendResult{
			Outcome: connector.OutboundOutcomeRefused,
			Reason:  err.Error(),
		}, nil
	}
	var out serve.OutboundSendResult
	if err := c.call(ctx, serve.MOutboundSend, req, &out); err != nil {
		return outboundSendFailure(c.cfg.Name, err), nil
	}
	return normalizeOutboundSendResult(c.cfg.Name, out), nil
}

func normalizeOutboundSendResult(name string, out connector.OutboundSendResult) connector.OutboundSendResult {
	out.MessageRef = proto.CleanMessageRef(out.MessageRef)
	out.RecallAction = strings.TrimSpace(out.RecallAction)
	out.Reason = outboundReason(name, out.Reason, false)
	switch out.Outcome {
	case connector.OutboundOutcomeSent, connector.OutboundOutcomeAlreadyDelivered:
		return out
	case connector.OutboundOutcomeRefused, connector.OutboundOutcomeUnavailable, connector.OutboundOutcomeUnknown:
		if out.Reason == "" {
			out.Reason = outboundDefaultReason(name, out.Outcome)
		}
		return out
	default:
		return connector.OutboundSendResult{
			Outcome: connector.OutboundOutcomeUnknown,
			Reason:  name + " did not return a known outbound send outcome",
		}
	}
}

func outboundPrepareError(name string, err error) error {
	var re *rpc.Error
	switch {
	case errors.Is(err, errNotRunning), errors.Is(err, host.ErrNotRunning):
		return fmt.Errorf("%s is not running", name)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("timed out checking %s", name)
	case errors.As(err, &re):
		msg := outboundReason(name, re.Message, true)
		return errors.New(msg)
	default:
		return fmt.Errorf("%s could not prepare sender options", name)
	}
}

func outboundSendFailure(name string, err error) connector.OutboundSendResult {
	var re *rpc.Error
	switch {
	case errors.Is(err, errNotRunning), errors.Is(err, host.ErrNotRunning):
		return connector.OutboundSendResult{
			Outcome: connector.OutboundOutcomeUnavailable,
			Reason:  name + " is not running",
		}
	case errors.As(err, &re):
		msg := outboundReason(name, re.Message, true)
		switch re.Code {
		case serve.CodeNotSignedIn, serve.CodeOffline, serve.CodeRateLimited, serve.CodeNoCapability,
			serve.CodeUnknownMethod, serve.CodeNotInitialized, extension.CodeNoContribution, extension.CodeWrongProtocol:
			return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeUnavailable, Reason: msg}
		case serve.CodeNotPermitted:
			return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeRefused, Reason: msg}
		default:
			// Uncoded or unrecognized RPC errors (including post-send write-budget errors,
			// ordinary Go handler errors, and extension.CodeTimeout) may have occurred
			// after the message was already delivered upstream: report unknown, never refused.
			return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeUnknown, Reason: msg}
		}
	default:
		return connector.OutboundSendResult{
			Outcome: connector.OutboundOutcomeUnknown,
			Reason:  "no answer from " + name,
		}
	}
}

func outboundDefaultReason(name string, outcome connector.OutboundOutcome) string {
	switch outcome {
	case connector.OutboundOutcomeUnavailable:
		return name + " is not available to send right now"
	case connector.OutboundOutcomeRefused:
		return name + " refused to send the message"
	default:
		return "could not confirm whether " + name + " sent the message"
	}
}

func outboundReason(name, message string, fallback bool) string {
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	if r := []rune(line); len(r) > outboundReasonMost {
		line = string(r[:outboundReasonMost])
	}
	line = strings.TrimSpace(line)
	if line == "" && fallback {
		return name + " did not send the message"
	}
	return line
}
