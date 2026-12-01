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
	machine  string
	launcher string
	online   bool
}

type nativeModelsRefreshResult struct {
	Channel  string               `json:"channel"`
	Models   []proto.ChannelModel `json:"models"`
	Machines []string             `json:"machines"`
	Code     string               `json:"code,omitempty"`
	Reason   string               `json:"reason,omitempty"`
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
			targets = append(targets, nativeModelTarget{
				machine:  dev.ID,
				launcher: picked,
				online:   dev.Online,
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

	var merged []proto.ChannelModel
	queried := make([]string, 0, len(onlineTargets))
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
		merged = mergeChannelModels(merged, models)
	}

	if succeeded == 0 {
		status, code := classifyNativeModelError(firstErr)
		apierr.WriteCode(w, status, code, firstErr)
		return
	}

	if merged == nil {
		merged = []proto.ChannelModel{}
	}
	out := nativeModelsRefreshResult{
		Channel:  name,
		Models:   merged,
		Machines: queried,
	}
	if len(merged) == 0 {
		out.Code = "models_empty"
		out.Reason = "local sign-in returned no models"
	}
	apierr.WriteJSON(w, map[string]any{
		"ok":       true,
		"channel":  out.Channel,
		"models":   out.Models,
		"machines": out.Machines,
		"code":     out.Code,
		"reason":   out.Reason,
	})
}
