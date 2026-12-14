package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

const (
	extraBotSettingsKey = "bots.feishu.extra"
	extraBotLimit       = 10
)

type extraFeishuBot struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Enabled   bool        `json:"enabled"`
	AppID     string      `json:"app_id"`
	SecretEnc string      `json:"secret_enc"`
	Domain    string      `json:"domain,omitempty"`
	Project   string      `json:"project"`
	Owner     *BotOwner   `json:"owner,omitempty"`
	Pairing   *botPairing `json:"pairing,omitempty"`
}

func (set extraFeishuBot) grant() string {
	if set.Owner == nil {
		return ""
	}
	binding, _ := json.Marshal([]any{set.ID, set.AppID, set.Domain, set.Owner.OpenID, set.Owner.At.UnixNano(), set.Project})
	sum := sha256.Sum256(binding)
	return hex.EncodeToString(sum[:8])
}

type extraBotSet struct {
	loaded, loading bool
	retryAfter      time.Time
	settings        []extraFeishuBot
	live            map[string]*extraBotRuntime
	newClient       func(string, string, string) botport.Client
	newConn         func(botport.Client, botcard.Handler, func(string, ...any)) botport.Conn
}

type extraBotRuntime struct {
	set            extraFeishuBot
	api            botport.Client
	conn           botport.Conn
	ctx            context.Context
	stop           context.CancelFunc
	delivery       context.Context
	cancelDelivery context.CancelFunc
	done           chan struct{}
	info           botcard.BotInfo
	seen           idRing
	msgChat        idRing
	cards          idRing
	cots           idRing
	told           map[string]time.Time
	pairTold       map[string]time.Time
	line           chan struct{}
	// redact takes the app's secret out of a line about the connection before it is logged or shown.
	redact func(string) string
}

// redactSecret returns what takes secret out of a line; the connection's errors are shown and logged as they are
// otherwise, and nothing the platform says back should ever carry the secret, but a line never shows it.
func redactSecret(secret string) func(string) string {
	return func(line string) string { return redactLine(line, secret) }
}

func redactLine(line, secret string) string {
	if secret == "" {
		return line
	}
	return strings.ReplaceAll(line, secret, "[redacted]")
}

// scrub is redact, for a runtime made without one (a test's).
func (live *extraBotRuntime) scrub(line string) string {
	if live.redact == nil {
		return line
	}
	return live.redact(line)
}

var (
	extraBotID        = lazyre.New(`^fb_[a-f0-9]{12}$`)
	errBotAppConflict = i18n.Err("hub-bots.extra_conflict")
	errExtraInvalid   = i18n.Err("hub-bots.extra_invalid")
	errExtraMissing   = i18n.Err("hub-bots.extra_missing")
	errExtraConnect   = i18n.Err("hub-bots.extra_connect")
)

func (set extraFeishuBot) valid() bool {
	return set.Name != "" && utf8.RuneCountInString(set.Name) <= 40 &&
		set.AppID != "" && !strings.ContainsAny(set.AppID, " \r\n\t") &&
		(set.Project == "unsorted" || projectadapt.ValidateProjectID(set.Project) == nil) &&
		(set.Domain == "feishu" || set.Domain == "lark")
}

func (bots *extraBotSet) index(id string) int {
	return slices.IndexFunc(bots.settings, func(set extraFeishuBot) bool { return set.ID == id })
}

func (bots *extraBotSet) uses(app, except string) bool {
	return slices.ContainsFunc(bots.settings, func(set extraFeishuBot) bool {
		return set.AppID == app && set.ID != except
	})
}

func (h *Manager) primaryAppLocked(id string) string {
	if id == "" && h.cfg != nil && h.cfg.Bots.Feishu.AppSecret != "" {
		return strings.TrimSpace(h.cfg.Bots.Feishu.AppID)
	}
	return id
}

func (h *Manager) checkPrimaryApp(ctx context.Context, id string) error {
	h.bots.mu.Lock()
	defer h.bots.mu.Unlock()
	if err := h.loadExtraBotsLocked(ctx); err != nil {
		return err
	}
	if h.extraBots.uses(h.primaryAppLocked(id), "") {
		return errBotAppConflict
	}
	return nil
}

func (h *Manager) loadExtraBotsLocked(ctx context.Context) error {
	bots := &h.extraBots
	if bots.loaded {
		return nil
	}
	if bots.loading || h.bots.clock().Before(bots.retryAfter) {
		return errBotSettingsUnread
	}
	var next []extraFeishuBot
	if h.store != nil {
		bots.loading = true
		h.bots.mu.Unlock()
		read, cancel := context.WithTimeout(ctx, botSettingsReadTimeout)
		found, err := h.store.Setting(read, extraBotSettingsKey, &next)
		cancel()
		h.bots.mu.Lock()
		bots.loading = false
		if err != nil || found && next == nil || !validExtraBots(next) {
			bots.retryAfter = h.bots.clock().Add(botSettingsRetry)
			h.logf("bots[extra]: settings unavailable")
			return errBotSettingsUnread
		}
	}
	bots.settings, bots.loaded = next, true
	h.reconcileExtraBotsLocked()
	return nil
}

func validExtraBots(settings []extraFeishuBot) bool {
	if len(settings) > extraBotLimit {
		return false
	}
	ids, apps := map[string]bool{}, map[string]bool{}
	for index := range settings {
		set := &settings[index]
		if set.Domain == "" {
			set.Domain = "feishu"
		}
		if !set.valid() || set.SecretEnc == "" || !extraBotID.MatchString(set.ID) || ids[set.ID] || apps[set.AppID] {
			return false
		}
		ids[set.ID], apps[set.AppID] = true, true
	}
	return true
}

func (h *Manager) saveExtraBotsLocked(next []extraFeishuBot) error {
	if !h.extraBots.loaded || !h.bots.loaded {
		return errBotSettingsUnread
	}
	if h.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.store.PutSetting(ctx, extraBotSettingsKey, next); err != nil {
			h.logf("bots[extra]: settings write failed")
			return errBotSettingsSave
		}
	}
	h.extraBots.settings = next
	h.reconcileExtraBotsLocked()
	return nil
}

func (h *Manager) replaceExtraBotLocked(set extraFeishuBot) error {
	index := h.extraBots.index(set.ID)
	if index < 0 {
		return errExtraMissing
	}
	next := slices.Clone(h.extraBots.settings)
	next[index] = set
	return h.saveExtraBotsLocked(next)
}

func runBotConn(ctx context.Context, conn botport.Conn, done chan struct{}) {
	defer close(done)
	conn.Run(ctx)
}

func (h *Manager) extraCanRunLocked(set extraFeishuBot) bool {
	base := h.bots.base
	return h.bots.loaded && set.Enabled && base != nil && base.Err() == nil && !h.isMember() &&
		botport.Available(h.modules()) && set.AppID != h.primaryAppLocked(h.bots.set.AppID) &&
		(h.bots.conn == nil || h.bots.api == nil || h.bots.api.AppID() != set.AppID)
}

func (h *Manager) reconcileExtraBotsLocked() {
	bots := &h.extraBots
	for id, live := range bots.live {
		if index := bots.index(id); index >= 0 {
			set := bots.settings[index]
			if h.extraCanRunLocked(set) && live.ctx.Err() == nil && set.AppID == live.set.AppID &&
				set.SecretEnc == live.set.SecretEnc && set.Domain == live.set.Domain && set.Project == live.set.Project {
				if live.set.Owner != nil && set.Owner == nil {
					live.cancelDelivery()
					live.delivery, live.cancelDelivery = context.WithCancel(live.ctx)
					live.msgChat, live.cards, live.cots = idRing{}, idRing{}, idRing{}
					live.told, live.pairTold = nil, nil
				}
				if set.Pairing != nil && (live.set.Pairing == nil || live.set.Pairing.Code != set.Pairing.Code) {
					live.pairTold = nil
				}
				live.set = set
				continue
			}
		}
		delete(bots.live, id)
		live.stop()
		<-live.done
	}
	for _, set := range bots.settings {
		if bots.live[set.ID] != nil || !h.extraCanRunLocked(set) {
			continue
		}
		secret, err := h.openKey(set.SecretEnc)
		if err != nil || secret == "" {
			h.logf("bots[%s]: credentials unavailable", set.ID)
			continue
		}
		if bots.live == nil {
			bots.live = map[string]*extraBotRuntime{}
		}
		client := bots.client(set.AppID, secret, set.Domain)
		live := &extraBotRuntime{set: set, api: client, done: make(chan struct{}), redact: redactSecret(secret)}
		live.ctx, live.stop = context.WithCancel(h.bots.base)
		live.delivery, live.cancelDelivery = context.WithCancel(live.ctx)
		newConn := bots.newConn
		if newConn == nil {
			newConn = botport.NewConn
		}
		// The connection's own lines (connected, reconnecting and why) carry no credentials: the primary bot logs
		// them as they are, and without the reason a bot that keeps dropping cannot be told from one refused.
		id := set.ID
		live.conn = newConn(client, h.extraBotHandler(live), func(format string, args ...any) {
			h.logf("bots[%s]: %s", id, live.scrub(strings.TrimPrefix(fmt.Sprintf(format, args...), "feishu bot: ")))
		})
		bots.live[set.ID] = live
		go runBotConn(live.ctx, live.conn, live.done)
		go h.loadExtraBotInfo(live, set.ID)
	}
}

func (bots *extraBotSet) client(appID, secret, domain string) botport.Client {
	if bots.newClient != nil {
		return bots.newClient(appID, secret, domain)
	}
	return botport.New(appID, secret, domain)
}

func (h *Manager) loadExtraBotInfo(live *extraBotRuntime, id string) {
	for delay := 15 * time.Second; live.ctx.Err() == nil; delay = min(2*delay, 5*time.Minute) {
		ctx, cancel := context.WithTimeout(live.ctx, 15*time.Second)
		info, err := live.api.BotInfo(ctx)
		cancel()
		if live.ctx.Err() != nil {
			return
		}
		if err == nil && info.OpenID != "" {
			h.bots.mu.Lock()
			if h.extraBots.live[id] == live {
				live.info = info
			}
			h.bots.mu.Unlock()
			return
		}
		h.logf("bots[%s]: bot identity unavailable, retrying in %s", id, delay)
		select {
		case <-live.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
