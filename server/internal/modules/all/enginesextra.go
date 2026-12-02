//go:build !persona_without_engines_extra && !persona_core_only

package all

import enginesextra "github.com/nwverse/persona/server/internal/modules/engines-extra"

// The extra terminal engines module (Tern, Rex): its hosts run on the computers (internal/modules/all/node); the
// manager's list holds its manifest, so a hub announces module.engines-extra.
func init() { modules = append(modules, enginesextra.Module{}) }
