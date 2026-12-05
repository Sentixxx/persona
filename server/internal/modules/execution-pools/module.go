// Package executionpools is the execution pools module (docs/assistant/execution-pools.md): named groups of launch
// candidates an Agent or a plan step may run in, network topology zones and project placement rules, cross-machine
// resolution with quota headroom and concurrency reservations, and pool admission limits. The core reaches it through
// internal/execpoolhost, filled by internal/modules/all; it reaches the core through its Host interface and imports
// only the standard library, the contracts and the leaf libraries.
//
//persona:layer application
package executionpools

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the execution pools module's manager side.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("execution-pools: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing to the kernel slots directly: the kernel announces the module's flag (module.execution-pools),
// while the routes, bus methods, task resolution and admission cap reach the core through internal/execpoolhost.
func (Module) Register(modapi.Host) error { return nil }
