package node

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// agyGeminiProvider is agy's modelProvider for its Gemini API key route (`GEMINI_API_KEY`, and for a self-hosted
// gateway `GOOGLE_GEMINI_BASE_URL`).
const agyGeminiProvider = "gemini"

// agyLauncherProvider is the model provider an agy launcher's environment implies: gemini when it carries a Gemini API
// key or a Gemini base URL, "" (agy's own Google sign-in) otherwise. The provider is a property of the launcher's
// channel and travels with each process it starts (an agy `--settings` value or a worker's own isolated settings.json);
// it is never read from or written to the machine's agy settings.json.
func agyLauncherProvider(env []string) string {
	if strings.TrimSpace(envValue(env, "GEMINI_API_KEY")) != "" || strings.TrimSpace(envValue(env, "GOOGLE_GEMINI_BASE_URL")) != "" {
		return agyGeminiProvider
	}
	return ""
}

// agyProviderSettings is the agy `--settings` JSON that selects provider.
func agyProviderSettings(provider string) string {
	b, _ := json.Marshal(map[string]string{"modelProvider": provider})
	return string(b)
}

func agyCatalogIsOrchestrator(val string, catalog []proto.AgentModel) bool {
	s := strings.TrimSpace(val)
	if s == "" {
		return false
	}
	if proto.IsOrchestratorModelID(s) {
		return true
	}
	for _, m := range catalog {
		if strings.EqualFold(m.ID, s) || strings.EqualFold(m.Name, s) {
			return proto.IsOrchestratorModelID(m.ID)
		}
	}
	return false
}

func agyResolveRoleName(val string, catalog []proto.AgentModel) string {
	s := strings.TrimSpace(val)
	if s == "" {
		return ""
	}
	for _, m := range catalog {
		if strings.EqualFold(m.ID, s) || strings.EqualFold(m.Name, s) {
			return cmp.Or(m.Name, m.ID)
		}
	}
	return s
}

func agyResolveRoleID(val string, catalog []proto.AgentModel) string {
	s := strings.TrimSpace(val)
	if s == "" {
		return ""
	}
	for _, m := range catalog {
		if strings.EqualFold(m.ID, s) || strings.EqualFold(m.Name, s) {
			return cmp.Or(m.ID, m.Name)
		}
	}
	return s
}

func agyOrchestratorSettingsMap(orch *proto.OrchestratorConfig, catalog []proto.AgentModel) map[string]string {
	n := orch.Normalized()
	if n == nil {
		return nil
	}
	out := map[string]string{}
	if n.Planner != "" {
		out["planner"] = agyResolveRoleName(n.Planner, catalog)
	}
	if n.Executor != "" {
		out["executor"] = agyResolveRoleName(n.Executor, catalog)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// agyLaunchSettingsJSON encodes an inline `--settings` JSON payload combining modelProvider and orchestrator roles.
func agyLaunchSettingsJSON(provider string, orch *proto.OrchestratorConfig, catalog []proto.AgentModel) string {
	om := agyOrchestratorSettingsMap(orch, catalog)
	if provider == "" && len(om) == 0 {
		return ""
	}
	cfg := map[string]any{}
	if provider != "" {
		cfg["modelProvider"] = provider
	}
	if len(om) > 0 {
		cfg["orchestrator"] = om
	}
	b, _ := json.Marshal(cfg)
	return string(b)
}

// agyManagedChannel is the managed agy launcher name names, with its secrets fetched when they were withheld, the
// environment its channel gives an agy process (managedEnv: base URL, key, proxy, the launcher's own environment) and
// the provider that implies. managed is false for a launcher that is not a managed agy launcher, or whose secrets could
// not be fetched (its run then reports that itself).
func (n *Node) agyManagedChannel(ctx context.Context, name string) (l proto.ManagedLauncher, env []string, provider string, managed bool) {
	if _, ok := n.managedLauncher(name); !ok {
		return proto.ManagedLauncher{}, nil, "", false
	}
	if err := n.ensureManaged(ctx, name); err != nil {
		return proto.ManagedLauncher{}, nil, "", false
	}
	l, ok := n.managedLauncher(name)
	if !ok || l.Withheld || l.AgentType() != agyAgent {
		return proto.ManagedLauncher{}, nil, "", false
	}
	env = managedEnv(l)
	return l, env, agyLauncherProvider(env), true
}
