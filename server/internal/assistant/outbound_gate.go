package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// outboundGate is the outbound gate over this service's session tree (read only).
func (s *Service) outboundGate() outboundgate.Gate {
	var known func() []string
	if ext, ok := s.ext.(interface{ KnownOutboundSecrets() []string }); ok {
		known = ext.KnownOutboundSecrets
	}
	tree := s.sessionTreeStore()
	lookup := func(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
		n, err := tree.SessionTreeGet(ctx, machine, session)
		if err != nil || n != nil || !sessiontree.IsProjectSessionID(session) || machine == "assistant" {
			return n, err
		}
		return tree.SessionTreeGet(ctx, "assistant", session)
	}
	return outboundgate.NewGate(lookup, known).WithResumeLookup(tree.SessionTreeGetByHandle)
}

// checkOutbound is the outbound gate's refusal, in the conversation's language, of a write the model asked for in
// session on machine that sends payload; nil when it may go on. Writes that do not pass a connector's Registry (the
// assistant's own message_send) call it before anything is sent.
func (s *Service) checkOutbound(ctx context.Context, machine, session, action, payload string) error {
	caller := outboundgate.CallerOf(ctx)
	if !caller.Known() {
		caller = outboundgate.NewCaller(s.canonical(machine), session)
	}
	return s.checkOutboundFor(ctx, caller, action, payload)
}

func (s *Service) checkOutboundFor(ctx context.Context, caller outboundgate.Caller, action, payload string) error {
	err := s.outboundGate().CheckAgentWrite(ctx, caller, action, payload)
	if d, ok := outboundgate.AsDenial(err); ok {
		return errors.New(d.Text(s.lang(ctx)))
	}
	return err
}

func (s *Service) checkInboxOutbound(ctx context.Context, machine, session, text string) error {
	// A reply belongs to the Inbox item's processing session. A tool call can also trigger it.
	bound := outboundgate.NewCaller(s.canonical(machine), session)
	if caller := outboundgate.CallerOf(ctx); caller.Known() && caller != bound {
		if err := s.checkOutboundFor(ctx, caller, "inbox_reply", ""); err != nil {
			return err
		}
	}
	return s.checkOutboundFor(ctx, bound, "inbox_reply", text)
}

func (s *Service) checkApprovedOutbound(ctx context.Context, approval outboundApproval, text string) error {
	switch approval.Scenario {
	case "assistant_message":
		if approval.EditedFrom != "" {
			text = "" // the owner supplied the edited text on the card
		}
		if err := s.checkOutbound(ctx, approval.Machine, approval.Session, "message_send", text); err != nil {
			return &rpc.Error{Code: assistantwire.CodeInboxSendDenied, Message: err.Error()}
		}
	case "inbox_reply":
		if err := s.checkInboxOutbound(ctx, approval.Machine, approval.Session, text); err != nil {
			return &rpc.Error{Code: assistantwire.CodeInboxSendDenied, Message: err.Error()}
		}
	}
	return nil
}
