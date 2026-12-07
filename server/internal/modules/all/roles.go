//go:build !persona_without_roles && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/modules/roles"
	"github.com/nwverse/persona/server/internal/roleshost"
)

func init() {
	modules = append(modules, roles.Module{})
	roleshost.Provide(roles.Module{}.Info().ID, func(h roleshost.Host) roleshost.Layer { return roles.New(h) })
}
