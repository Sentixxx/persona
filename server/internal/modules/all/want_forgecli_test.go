//go:build !persona_without_forgecli && !persona_core_only

package all

func init() { wantModules = append(wantModules, "forgecli") }
