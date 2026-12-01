package proto

import (
	"regexp"
	"strings"
	"sync"
)

var orchestratorModelPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$`)
})

// IsOrchestratorModelID reports whether id names an Antigravity Orchestrator meta-model.
func IsOrchestratorModelID(id string) bool {
	s := strings.TrimSpace(id)
	return s != "" && orchestratorModelPattern().MatchString(s)
}
