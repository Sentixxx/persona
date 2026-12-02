package engineport

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubProvider struct{}

func (stubProvider) TernHost(func(string, ...any)) host.Host { return nil }
func (stubProvider) RexHost(func(string, ...any)) host.Host  { return nil }
func (stubProvider) ProbeTern(context.Context) proto.Engine {
	return proto.Engine{ID: proto.EngineTern, Available: true}
}
func (stubProvider) ProbeRex(context.Context) proto.Engine {
	return proto.Engine{ID: proto.EngineRex, Available: true}
}

func TestPortRespectsSwitch(t *testing.T) {
	p := moduleswitch.NewPort[Provider]("node/engineport/test")
	if _, ok := p.Get(moduleswitch.Set{}); ok {
		t.Fatal("empty port returned ok=true")
	}
	p.Provide("engines-extra", stubProvider{})
	if got, ok := p.Get(moduleswitch.Set{}); !ok || got == nil {
		t.Fatalf("default set: got (%v, %v), want provider", got, ok)
	}
	if _, ok := p.Get(moduleswitch.Off("engines-extra")); ok {
		t.Fatal("switched off: got ok=true, want false")
	}
	if got, ok := p.Get(moduleswitch.Off("other")); !ok || got == nil {
		t.Fatalf("other module off: got (%v, %v), want provider", got, ok)
	}
}
