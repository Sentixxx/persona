//go:build !persona_without_engines_extra && !persona_core_only

package all

func init() { wantModules = append(wantModules, "engines-extra") }
