package connector

import (
	"context"
	"strings"
	"testing"
)

type stubOutboundConnector struct {
	id   string
	caps []Capability
	proxy bool
}

func (s *stubOutboundConnector) ID() string        { return s.id }
func (s *stubOutboundConnector) Name() string      { return "Stub Outbound" }
func (s *stubOutboundConnector) Manifest() Manifest { return Manifest{Capabilities: s.caps, Proxy: s.proxy} }
func (s *stubOutboundConnector) PrepareOutbound(context.Context, OutboundPrepare) (OutboundPrepareResult, error) {
	return OutboundPrepareResult{Supported: true}, nil
}
func (s *stubOutboundConnector) SendOutbound(context.Context, OutboundSend) (OutboundSendResult, error) {
	return OutboundSendResult{Outcome: OutboundOutcomeSent}, nil
}

type stubNoOutboundConnector struct {
	id   string
	caps []Capability
}

func (s *stubNoOutboundConnector) ID() string         { return s.id }
func (s *stubNoOutboundConnector) Name() string       { return "Stub Plain" }
func (s *stubNoOutboundConnector) Manifest() Manifest { return Manifest{Capabilities: s.caps} }

func TestOutboundSenderCheckAndDiscovery(t *testing.T) {
	if !Known(CapOutboundSend) {
		t.Fatal("CapOutboundSend must be registered in Known()")
	}

	declared := &stubOutboundConnector{id: "outok", caps: []Capability{CapOutboundSend}}
	if err := Check(declared); err != nil {
		t.Fatalf("Check(declared) = %v", err)
	}
	if _, ok := OutboundSenderOf(declared); !ok {
		t.Fatal("OutboundSenderOf(declared) = false, want true")
	}
	if _, ok := As[OutboundSender](declared); !ok {
		t.Fatal("As[OutboundSender](declared) = false, want true")
	}

	undeclared := &stubOutboundConnector{id: "outmiss"}
	if err := Check(undeclared); err == nil || !strings.Contains(err.Error(), string(CapOutboundSend)) {
		t.Fatalf("Check(undeclared) = %v, want missing %q error", err, CapOutboundSend)
	}
	if _, ok := OutboundSenderOf(undeclared); ok {
		t.Fatal("OutboundSenderOf(undeclared) = true, want false")
	}

	proxyOff := &stubOutboundConnector{id: "proxyoff", proxy: true}
	if err := Check(proxyOff); err != nil {
		t.Fatalf("Check(proxyOff) = %v", err)
	}
	if _, ok := OutboundSenderOf(proxyOff); ok {
		t.Fatal("OutboundSenderOf(proxyOff) = true, want false")
	}

	proxyOn := &stubOutboundConnector{id: "proxyon", caps: []Capability{CapOutboundSend}, proxy: true}
	if err := Check(proxyOn); err != nil {
		t.Fatalf("Check(proxyOn) = %v", err)
	}
	if _, ok := OutboundSenderOf(proxyOn); !ok {
		t.Fatal("OutboundSenderOf(proxyOn) = false, want true")
	}

	missingImpl := &stubNoOutboundConnector{id: "noimpl", caps: []Capability{CapOutboundSend}}
	if err := Check(missingImpl); err == nil || !strings.Contains(err.Error(), "OutboundSender") {
		t.Fatalf("Check(missingImpl) = %v, want missing OutboundSender error", err)
	}
	if _, ok := OutboundSenderOf(nil); ok {
		t.Fatal("OutboundSenderOf(nil) = true, want false")
	}
}
