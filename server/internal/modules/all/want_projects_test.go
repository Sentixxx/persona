//go:build !persona_without_projects && !persona_core_only

package all

func init() { wantModules = append(wantModules, "projects") }
