//go:build !persona_without_execution_pools && !persona_core_only

package all

func init() { wantModules = append(wantModules, "execution-pools") }
