//go:build !persona_without_projects && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/modules/projects"
	"github.com/nwverse/persona/server/internal/projectshost"
)

func init() {
	modules = append(modules, projects.Module{})
	projectshost.Provide(projects.Module{}.Info().ID, func() bool { return true })
}
