// Package projects declares the Projects feature module.
//
//persona:layer application
package projects

import (
	_ "embed"
	"encoding/json"
	"log"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the manager's Projects module.
type Module struct{}

// Info loads the embedded module manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		log.Panicf("projects: read module.json: %v", err)
	}
	return info
}

// Register leaves the project component's registration to the host.
func (Module) Register(modapi.Host) error { return nil }
