//go:build !persona_without_execution_pools && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/execpoolhost"
	executionpools "github.com/nwverse/persona/server/internal/modules/execution-pools"
)

// The execution pools module: built-in and default-on; its layer is reached through internal/execpoolhost.
func init() {
	modules = append(modules, executionpools.Module{})
	execpoolhost.Provide(executionpools.Module{}.Info().ID, func(h execpoolhost.Host) execpoolhost.Layer { return executionpools.New(h) })
}
