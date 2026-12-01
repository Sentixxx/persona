package assistant

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type refreshChannelModelsRequest struct {
	Machines []string `json:"machines,omitempty"`
	Refresh  *bool    `json:"refresh,omitempty"`
}

type nativeModelTarget struct {
	machine     string
	machineName string
	launcher    string
	online      bool
}

type nativeMachineModelGroup struct {
	MachineID     string               `json:"machine_id"`
	MachineName   string               `json:"machine_name"`
	Launcher      string               `json:"launcher"`
	Source        string               `json:"source"`
	Models        []proto.ChannelModel `json:"models"`
	GatewayModels []proto.ChannelModel `json:"gateway_models,omitempty"`
}

type nativeModelsRefreshResult struct {
	Channel       string                          `json:"channel"`
	Models        []proto.ChannelModel            `json:"models"`
	GatewayModels []proto.ChannelModel            `json:"gateway_models,omitempty"`
	Machines      []string                        `json:"machines"`
	ByMachine     map[string][]proto.ChannelModel `json:"by_machine,omitempty"`
	MachineGroups []nativeMachineModelGroup       `json:"machine_groups,omitempty"`
	Code          string                          `json:"code,omitempty"`
	Reason        string                          `json:"reason,omitempty"`
}

// isCLIGatewayInjectedModel reports whether a model ID returned by a local native CLI was injected by
// that machine's custom provider / relay configuration rather than the runtime's first-party native catalog.
// Native runtimes (claude, codex, agy, gemini, grok, cursor) never use slash-namespaced relay IDs such as
// "auto/...", "group/...", "super-relay/...", "deepseek/...", "codex/...", "grok/...", or "ark/...".
func isCLIGatewayInjectedModel(m proto.ChannelModel) bool {
	id := strings.TrimSpace(m.Canonical)
	if id == "" {
		return false
	}
	if strings.Contains(id, "/") {
		return true
	}
	lowerName := strings.ToLower(m.Name)
	return strings.Contains(lowerName, "· super relay") || strings.Contains(lowerName, "· routing group")
}

// splitNativeAndCLIGatewayModels separates true native runtime catalog models from custom gateway/relay
// aliases injected by a machine's local CLI configuration.
func splitNativeAndCLIGatewayModels(models []proto.ChannelModel) (native []proto.ChannelModel, gateway []proto.ChannelModel) {
	native = make([]proto.ChannelModel, 0, len(models))
	for _, m := range models {
		if isCLIGatewayInjectedModel(m) {
			gateway = append(gateway, m)
			continue
		}
		native = append(native, m)
	}
	return native, gateway
}

// nativeModelTargets finds every computer (optionally narrowed by allowedMachines) that exposes native:<runtime>,
// strictly resolving non-managed native launchers so a managed gateway launcher sharing the same name never hijacks it.
func (s *Service) nativeModelTargets(ctx context.Context, runtime string, allowedMachines []string) (targets []nativeModelTarget, onlineDevices int, offlineDevices int) {
	channel := proto.NativeChannel(runtime)
	allow := map[string]bool{}
	for _, m := range allowedMachines {
		if m = strings.TrimSpace(m); m != "" {
			allow[m] = true
		}
	}
	managedNames := map[string]bool{}
	for _, l := range s.storedLaunchers(ctx) {
		if l.Kind == "api" && !messagesAPI(l.API) {
			continue
		}
		managedNames[l.Name] = true
	}
	seen, _ := s.zshrcLaunchersLastSeen(ctx)
	devs := s.devices(ctx)
	for _, dev := range devs {
		if len(allow) > 0 && !allow[dev.ID] {
			continue
		}
		if dev.Online {
			onlineDevices++
		} else {
			offlineDevices++
		}
		picked := ""
		for _, z := range seen {
			if z.MachineID != dev.ID {
				continue
			}
			for _, l := range z.Launchers {
				if l.Source == "persona" || proto.IsExternalLauncher(l.Name) {
					continue
				}
				if managedNames[l.Name] {
					continue
				}
				rt := snapshotRuntime(l)
				ch, kind := snapshotChannel(l, rt)
				if kind == proto.ChannelNative && ch == channel {
					picked = l.Name
					break
				}
			}
			if picked != "" {
				break
			}
		}
		if picked == "" && runtime == "claude" && !managedNames["claude"] && strings.TrimSpace(dev.ClaudeVersion) != "" {
			picked = "claude"
		}
		if picked != "" {
			name := strings.TrimSpace(dev.Name)
			if name == "" {
				name = dev.ID
			}
			targets = append(targets, nativeModelTarget{
				machine:     dev.ID,
				machineName: name,
				launcher:    picked,
				online:      dev.Online,
			})
		}
	}
	return targets, onlineDevices, offlineDevices
}

// queryNativeLauncherModels asks machine's node strictly for the native (unconfigured) launcher's /model list,
// bypassing managed launcher overlays and caching the result under the 30-minute launcherModelRowsTTL.
func (s *Service) queryNativeLauncherModels(ctx context.Context, machine, launcher string, refresh bool) ([]proto.ChannelModel, error) {
	if !refresh {
		if cached := s.cachedLauncherModelRows(ctx, machine, launcher); len(cached) > 0 {
			return agentModelsToChannelModels(cached), nil
		}
	}
	var res proto.LauncherModels
	params := map[string]any{
		"name":    launcher,
		"refresh": refresh,
	}
	if err := s.call(ctx, machine, assistantwire.DeviceLaunchersModels, params, &res); err != nil {
		return nil, err
	}
	if res.Models == nil {
		res.Models = []proto.AgentModel{}
	}
	if len(res.Models) > 0 {
		s.cacheLauncherModelRows(ctx, machine, launcher, res.Models)
	}
	return agentModelsToChannelModels(res.Models), nil
}

func classifyNativeModelError(err error) (status int, code string) {
	if err == nil {
		return http.StatusOK, ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.HasPrefix(err.Error(), "unknown method"):
		return http.StatusNotFound, proto.CodeNodeOutdated
	case strings.Contains(msg, "429") || strings.Contains(msg, "quota_exhausted") || strings.Contains(msg, "rate_limit") || strings.Contains(msg, "rate limit") || strings.Contains(msg, "usage limit"):
		return http.StatusTooManyRequests, "quota_exhausted"
	case strings.Contains(msg, "not_logged_in") || strings.Contains(msg, "not logged in") || strings.Contains(msg, "unauthorized") || strings.Contains(msg, "unauthenticated") || strings.Contains(msg, "401") || strings.Contains(msg, "403") || strings.Contains(msg, "sign in") || strings.Contains(msg, "login required"):
		return http.StatusUnauthorized, "not_logged_in"
	case strings.Contains(msg, "offline") || strings.Contains(msg, "not connected") || strings.Contains(msg, "no such machine") || strings.Contains(msg, "unreachable"):
		return http.StatusServiceUnavailable, "node_offline"
	default:
		return http.StatusBadGateway, "upstream_error"
	}
}

func (s *Service) handleRefreshChannelModels(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	var in refreshChannelModelsRequest
	if r.ContentLength != 0 {
		if err := decodeBody(w, r, &in, 1<<14); err != nil {
			writeBodyErr(w, err, err)
			return
		}
	}
	refresh := true
	if in.Refresh != nil {
		refresh = *in.Refresh
	}

	nativeRT, isNative := proto.NativeChannelRuntime(name)
	if !isNative {
		apierr.Write(w, http.StatusNotFound, channelErr(errChannelNotFound))
		return
	}
	caps := s.runtimeCaps(r.Context())
	if _, ok := caps[nativeRT]; !ok {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.reason_runtime_unknown", i18n.Args{"runtime": nativeRT}))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()

	targets, onlineDevices, offlineDevices := s.nativeModelTargets(ctx, nativeRT, in.Machines)
	var onlineTargets []nativeModelTarget
	hasOfflineTarget := false
	for _, tgt := range targets {
		if tgt.online {
			onlineTargets = append(onlineTargets, tgt)
		} else {
			hasOfflineTarget = true
		}
	}

	if len(onlineTargets) == 0 {
		if hasOfflineTarget || (onlineDevices == 0 && offlineDevices > 0) || (onlineDevices == 0 && len(in.Machines) > 0) {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "node_offline", i18n.Err("assistant-models_launchers.err_all_offline"))
			return
		}
		apierr.WriteCode(w, http.StatusUnauthorized, "not_logged_in", errors.New("no online computer has local sign-in ready for "+nativeRT))
		return
	}

	var mergedNative []proto.ChannelModel
	var mergedGateway []proto.ChannelModel
	queried := make([]string, 0, len(onlineTargets))
	byMachine := make(map[string][]proto.ChannelModel, len(onlineTargets))
	groups := make([]nativeMachineModelGroup, 0, len(onlineTargets))
	var firstErr error
	succeeded := 0
	for _, tgt := range onlineTargets {
		models, err := s.queryNativeLauncherModels(ctx, tgt.machine, tgt.launcher, refresh)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		succeeded++
		if !slices.Contains(queried, tgt.machine) {
			queried = append(queried, tgt.machine)
		}
		nativeOnly, cliGateway := splitNativeAndCLIGatewayModels(models)
		byMachine[tgt.machine] = nativeOnly
		source := "native"
		if len(cliGateway) > 0 {
			if len(nativeOnly) > 0 {
				source = "native+cli_gateway"
			} else {
				source = "cli_gateway"
			}
		}
		groups = append(groups, nativeMachineModelGroup{
			MachineID:     tgt.machine,
			MachineName:   tgt.machineName,
			Launcher:      tgt.launcher,
			Source:        source,
			Models:        nativeOnly,
			GatewayModels: cliGateway,
		})
		mergedNative = mergeChannelModels(mergedNative, nativeOnly)
		mergedGateway = mergeChannelModels(mergedGateway, cliGateway)
	}

	if succeeded == 0 {
		status, code := classifyNativeModelError(firstErr)
		apierr.WriteCode(w, status, code, firstErr)
		return
	}

	if mergedNative == nil {
		mergedNative = []proto.ChannelModel{}
	}
	out := nativeModelsRefreshResult{
		Channel:       name,
		Models:        mergedNative,
		GatewayModels: mergedGateway,
		Machines:      queried,
		ByMachine:     byMachine,
		MachineGroups: groups,
	}
	if len(mergedNative) == 0 && len(mergedGateway) == 0 {
		out.Code = "models_empty"
		out.Reason = "local sign-in returned no models"
	}
	payload := map[string]any{
		"ok":             true,
		"channel":        out.Channel,
		"models":         out.Models,
		"machines":       out.Machines,
		"by_machine":     out.ByMachine,
		"machine_groups": out.MachineGroups,
		"code":           out.Code,
		"reason":         out.Reason,
	}
	if len(out.GatewayModels) > 0 {
		payload["gateway_models"] = out.GatewayModels
	}
	apierr.WriteJSON(w, payload)
}
