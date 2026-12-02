// Package enginesextra is the extra terminal engines module (docs/integrations/engines.md "Tern", "Rex"): the node's
// Tern and Rex terminal hosts and CLI clients (engines-extra/ternhost, engines-extra/rexhost, engines-extra/terncli,
// engines-extra/rexcli), which the node's composition root (internal/modules/all/node) provides through
// internal/node/engineport. This package is what the manager's list (internal/modules/all) holds of it: its manifest,
// so a hub announces module.engines-extra.
//
//persona:layer library
package enginesextra

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the extra terminal engines module's manager side.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("engines-extra: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing: the kernel announces the module's flag (module.engines-extra); the module's terminal hosts
// run on the computers (internal/modules/all/node).
func (Module) Register(modapi.Host) error { return nil }
