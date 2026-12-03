// Package forgecliport connects the composition root's provider to the extension manager.
//
//persona:layer library
package forgecliport

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

var port = moduleswitch.NewPort[assistantwire.LocalConnectorFactory]("forgecliport")

// Provide installs the factory for builds that include the module.
func Provide(module string, factory assistantwire.LocalConnectorFactory) {
	port.Provide(module, factory)
}

// Factory returns the factory in this build when the module is switched on.
func Factory(s moduleswitch.Set) assistantwire.LocalConnectorFactory {
	factory, _ := port.Get(s)
	return factory
}
