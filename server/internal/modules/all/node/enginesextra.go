//go:build !persona_without_engines_extra && !persona_core_only

package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/rexcli"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/rexhost"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/terncli"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/ternhost"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/proto"
)

// The extra terminal engines module (Tern, Rex) on the node.
func init() {
	engineport.Provide("engines-extra", extraEnginesProvider{})
}

type extraEnginesProvider struct{}

func (extraEnginesProvider) TernHost(logf func(format string, args ...any)) host.Host {
	c := terncli.New()
	c.SetLog(logf)
	return ternhost.New(c)
}

func (extraEnginesProvider) RexHost(logf func(format string, args ...any)) host.Host {
	c := rexcli.New()
	c.SetLog(logf)
	return rexhost.New(c)
}

func (extraEnginesProvider) ProbeTern(ctx context.Context) proto.Engine {
	return ternhost.Probe(ctx, terncli.New())
}

func (extraEnginesProvider) ProbeRex(ctx context.Context) proto.Engine {
	return rexhost.Probe(ctx, rexcli.New())
}
