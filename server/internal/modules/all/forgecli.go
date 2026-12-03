//go:build !persona_without_forgecli && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/extmgr/forgecliport"
	"github.com/nwverse/persona/server/internal/modules/forgecli"
)

func init() {
	module := forgecli.Module{}
	modules = append(modules, module)
	forgecliport.Provide(module.Info().ID, forgecli.Provider)
}
