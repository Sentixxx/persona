package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
)

type extraBotPatch struct {
	Name      *string `json:"name"`
	Enabled   *bool   `json:"enabled"`
	AppID     *string `json:"app_id"`
	AppSecret *string `json:"app_secret"`
	Domain    *string `json:"domain"`
	Project   *string `json:"project"`
}

type extraBotPairView struct {
	Code    string    `json:"code"`
	Expires time.Time `json:"expires"`
}

type extraBotOwnerView struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

type extraBotInfoView struct {
	Name   string `json:"name"`
	OpenID string `json:"open_id"`
}

type extraBotStatus struct {
	State       string     `json:"state"`
	Error       string     `json:"error"`
	ConnectedAt *time.Time `json:"connected_at"`
	LastEventAt *time.Time `json:"last_event_at"`
}

type extraBotView struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Enabled   bool               `json:"enabled"`
	AppID     string             `json:"app_id"`
	Domain    string             `json:"domain"`
	Project   string             `json:"project"`
	HasSecret bool               `json:"has_secret"`
	Owner     *extraBotOwnerView `json:"owner"`
	Pairing   *extraBotPairView  `json:"pairing"`
	Status    extraBotStatus     `json:"status"`
	Bot       *extraBotInfoView  `json:"bot"`
}

func (h *Manager) extraBotViewLocked(ctx context.Context, set extraFeishuBot) extraBotView {
	view := extraBotView{ID: set.ID, Name: set.Name, Enabled: set.Enabled, AppID: set.AppID,
		Domain: set.Domain, Project: set.Project, HasSecret: set.SecretEnc != "", Status: extraBotStatus{State: "off"}}
	if owner := set.Owner; owner != nil {
		view.Owner = &extraBotOwnerView{owner.Name, owner.At}
	}
	if pair := set.Pairing; pair != nil && h.bots.clock().Before(pair.Expires) {
		view.Pairing = &extraBotPairView{pair.Code, pair.Expires}
	}
	live := h.extraBots.live[set.ID]
	if live == nil || live.ctx.Err() != nil {
		if set.AppID == h.primaryAppLocked(h.bots.set.AppID) {
			view.Status = extraBotStatus{State: "error", Error: i18n.Localize(errBotAppConflict, h.botLang(ctx))}
		} else if h.extraCanRunLocked(set) {
			view.Status = extraBotStatus{State: "error", Error: i18n.Localize(errExtraConnect, h.botLang(ctx))}
		}
		return view
	}
	if live.info.OpenID != "" || live.info.Name != "" {
		view.Bot = &extraBotInfoView{live.info.Name, live.info.OpenID}
	}
	state := live.conn.State()
	if !state.LastEvent.IsZero() {
		view.Status.LastEventAt = &state.LastEvent
	}
	switch {
	case state.Connected:
		view.Status.State, view.Status.ConnectedAt = "connected", &state.Since
	case state.Error != "":
		// The connection's own reason, as the primary bot's view gives it (no credentials in it): a fixed line
		// would hide whether the app is refused, the network is down or the platform closed the socket.
		view.Status.State, view.Status.Error = "error", live.scrub(state.Error)
	default:
		view.Status.State = "connecting"
	}
	return view
}

func botUpdateStatus(err error) int {
	switch {
	case errors.Is(err, errBotAppConflict):
		return http.StatusConflict
	case errors.Is(err, errExtraMissing):
		return http.StatusNotFound
	case errors.Is(err, errBotSettingsUnread), errors.Is(err, errBotSettingsSave):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

const extraBotPath = "/api/v1/bots/feishu/extra"

var extraBotEndpoints = []struct {
	pattern string
	status  int
	action  string
}{
	{"GET " + extraBotPath, http.StatusOK, "list"},
	{"POST " + extraBotPath, http.StatusCreated, "create"},
	{"PUT " + extraBotPath + "/{id}", http.StatusOK, "update"},
	{"DELETE " + extraBotPath + "/{id}", http.StatusNoContent, "delete"},
	{"POST " + extraBotPath + "/{id}/test", http.StatusOK, "test"},
	{"POST " + extraBotPath + "/{id}/pair", http.StatusOK, "pair"},
	{"DELETE " + extraBotPath + "/{id}/owner", http.StatusNoContent, "unpair"},
}

func (h *Manager) extraBotRoutes(api *http.ServeMux) {
	for _, endpoint := range extraBotEndpoints {
		api.HandleFunc(endpoint.pattern, func(w http.ResponseWriter, req *http.Request) {
			var patch extraBotPatch
			if endpoint.action == "create" || endpoint.action == "update" || endpoint.action == "test" {
				decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
				decoder.DisallowUnknownFields()
				err := decoder.Decode(&patch)
				if err == io.EOF && endpoint.action == "test" {
					err = nil
				}
				if err != nil || decoder.Decode(new(any)) != io.EOF {
					writeErr(w, http.StatusBadRequest, errExtraInvalid)
					return
				}
			}
			result, err := h.extraBotRequest(req.Context(), endpoint.action, req.PathValue("id"), patch)
			if err != nil {
				writeErr(w, botUpdateStatus(err), err)
				return
			}
			if endpoint.status == http.StatusNoContent {
				w.WriteHeader(endpoint.status)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(endpoint.status)
			writeJSON(w, result)
		})
	}
}

func (h *Manager) extraBotRequest(ctx context.Context, action, id string, patch extraBotPatch) (any, error) {
	if action == "create" || action == "update" || action == "delete" {
		release, err := h.acquireFeishuBind(ctx)
		if err != nil {
			return nil, errBotSettingsUnread
		}
		defer release()
	}
	h.bots.mu.Lock()
	defer h.bots.mu.Unlock()
	if err := h.loadBotsLocked(ctx); err != nil {
		return nil, err
	}
	if err := h.loadExtraBotsLocked(ctx); err != nil {
		return nil, err
	}
	bots := &h.extraBots
	if action == "list" {
		views := make([]extraBotView, 0, len(bots.settings))
		for _, set := range bots.settings {
			views = append(views, h.extraBotViewLocked(ctx, set))
		}
		return map[string]any{"bots": views}, nil
	}
	index := bots.index(id)
	if action == "create" {
		set := extraFeishuBot{ID: "fb_" + randomHex(6), Domain: "feishu"}
		return h.editExtraBotLocked(ctx, action, set, patch)
	}
	if index < 0 {
		return nil, errExtraMissing
	}
	set := bots.settings[index]
	switch action {
	case "delete":
		return nil, h.saveExtraBotsLocked(slices.Delete(slices.Clone(bots.settings), index, index+1))
	case "unpair":
		set.Owner, set.Pairing = nil, nil
		return nil, h.replaceExtraBotLocked(set)
	case "pair":
		set.Pairing = &botPairing{Code: botPairCode(), Expires: h.bots.clock().UTC().Add(botPairFor)}
		return extraBotPairView{set.Pairing.Code, set.Pairing.Expires}, h.replaceExtraBotLocked(set)
	default:
		return h.editExtraBotLocked(ctx, action, set, patch)
	}
}

func (h *Manager) editExtraBotLocked(ctx context.Context, action string, set extraFeishuBot, patch extraBotPatch) (any, error) {
	before := set
	if patch.Name != nil {
		set.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Project != nil {
		set.Project = strings.TrimSpace(*patch.Project)
	}
	if patch.Enabled != nil {
		set.Enabled = *patch.Enabled
	}
	if patch.AppID != nil {
		set.AppID = strings.TrimSpace(*patch.AppID)
	}
	if patch.Domain != nil {
		set.Domain = strings.TrimSpace(*patch.Domain)
		if set.Domain == "" {
			set.Domain = "feishu"
		}
	}
	if !set.valid() {
		return nil, errExtraInvalid
	}
	bots := &h.extraBots
	if set.AppID == h.primaryAppLocked(h.bots.set.AppID) || bots.uses(set.AppID, set.ID) {
		return nil, errBotAppConflict
	}
	if action == "create" && len(bots.settings) >= extraBotLimit {
		return nil, i18n.Err("hub-bots.extra_limit")
	}
	changed := set.AppID != before.AppID || set.Domain != before.Domain
	var info botcard.BotInfo
	if action == "test" || changed || patch.AppSecret != nil {
		var secret, secretToSeal, sealed string
		var err error
		if set.SecretEnc != "" {
			secret, err = h.openKey(set.SecretEnc)
		}
		if patch.AppSecret != nil {
			plain := strings.TrimSpace(*patch.AppSecret)
			if plain == "" {
				return nil, i18n.Err("hub-bots.needs_secret")
			}
			if action != "test" && (plain != secret || err != nil) {
				secretToSeal = plain
			}
			secret, err = plain, nil
		}
		if set.SecretEnc == "" && patch.AppSecret == nil {
			return nil, i18n.Err("hub-bots.needs_secret")
		}
		if err != nil || secret == "" || !botport.Available(h.modules()) {
			return nil, errExtraConnect
		}
		h.bots.mu.Unlock()
		info, sealed, err = h.verifyBotApp(ctx, bots.client(set.AppID, secret, set.Domain), secretToSeal)
		h.bots.mu.Lock()
		if ctx.Err() != nil {
			return nil, errExtraConnect
		}
		if err != nil {
			// "cannot reach the app: <the platform's reason>", as the primary bot answers, never with the secret
			return nil, errors.New(redactLine(err.Error(), secret))
		}
		if action == "test" {
			return map[string]any{"ok": true, "bot_name": info.Name}, nil
		}
		if sealed != "" {
			set.SecretEnc = sealed
		}
	}
	if action == "create" {
		if err := h.saveExtraBotsLocked(append(slices.Clone(bots.settings), set)); err != nil {
			return nil, err
		}
	} else {
		latest := bots.settings[bots.index(set.ID)]
		set.Owner, set.Pairing = latest.Owner, latest.Pairing
		if changed {
			set.Owner, set.Pairing = nil, nil
		}
		if err := h.replaceExtraBotLocked(set); err != nil {
			return nil, err
		}
	}
	if live := bots.live[set.ID]; live != nil && info.OpenID != "" {
		live.info = info
	}
	return h.extraBotViewLocked(ctx, set), nil
}
