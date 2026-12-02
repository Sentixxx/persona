// Package engineport connects the engines-extra module's optional terminal engines (Tern and Rex) to internal/node
// without core importing internal/modules/engines-extra (#20028, docs/architecture/core-and-modules.md "The node's
// modules"). The node's composition root (internal/modules/all/node) provides the module's hosts and probes; a build
// without the module (persona_without_engines_extra, persona_core_only) or a node whose hub announced the module
// switched off (moduleswitch.FromFeatures) gets ok == false from Get: core engines keep working, node.info reports
// Tern and Rex as unavailable without invoking external binaries, and codex takeover falls back cleanly.
//
//persona:layer library
package engineport

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Provider supplies the optional terminal engine hosts (Tern, Rex) and their node.info probes.
type Provider interface {
	// TernHost constructs a Tern terminal host using logf for diagnostics (may be nil).
	TernHost(logf func(format string, args ...any)) host.Host
	// RexHost constructs a Rex terminal host using logf for diagnostics (may be nil).
	RexHost(logf func(format string, args ...any)) host.Host
	// ProbeTern reports Tern's availability and version for node.info.
	ProbeTern(ctx context.Context) proto.Engine
	// ProbeRex reports Rex's availability and version for node.info.
	ProbeRex(ctx context.Context) proto.Engine
}

var port = moduleswitch.NewPort[Provider]("node/engineport")

// Provide registers the engines-extra module's provider under its module id; internal/modules/all/node calls it from init.
func Provide(module string, p Provider) { port.Provide(module, p) }

// Get returns the engines-extra provider and true when this build includes the module and s has it enabled.
func Get(s moduleswitch.Set) (Provider, bool) { return port.Get(s) }
