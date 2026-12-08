// Package roles manages organization spaces, their roles, and the sessions bound to them.
//
//persona:layer application
package roles

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the manager's roles module.
type Module struct{}

// Info loads the embedded module manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("roles: module.json: " + err.Error())
	}
	return info
}

// Register leaves manager contributions to the provider wired by the composition root.
func (Module) Register(modapi.Host) error { return nil }
