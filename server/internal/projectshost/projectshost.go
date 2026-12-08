// Package projectshost provides the core's switch for the Projects module.
//
//persona:layer application
package projectshost

import "github.com/nwverse/persona/server/internal/moduleswitch"

// ModuleID identifies Projects in the runtime module switch.
const ModuleID = "projects"

var port = moduleswitch.NewPort[func() bool]("projectshost")

// Provide registers the Projects provider from the composition root.
func Provide(id string, enabled func() bool) { port.Provide(id, enabled) }

// InBuild reports whether the build links the Projects provider.
func InBuild() bool { return port.On(moduleswitch.Set{}) }

// Enabled reports whether the provider is linked and enabled by the manager's module switch.
func Enabled(off []string) bool {
	enabled, ok := port.Get(moduleswitch.Off(off...))
	return ok && enabled()
}
