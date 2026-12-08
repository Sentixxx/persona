//go:build !persona_without_roles && !persona_core_only

package all

func init() { wantModules = append(wantModules, "roles") }
