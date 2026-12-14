package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
	"golang.org/x/sync/singleflight"
)

// A launcher's quota at its gateway (docs/integrations/launchers.md "Quota"): GET /api/v1/launchers/{name}/quota. Which gateway and
// which machine is the launchers' business (here); reading it is the quota plugins' (the hub's, plugins.quota), and
// what they send goes back here with the key (models.launcher_http). Answers are kept a minute: the page opens often,
// the gateways count every read.

const quotaFresh = time.Minute

type quotaEntry struct {
	report  quota.Report
	machine string
	cause   error // why there is no report, for people in the language of the request reading it
	at      time.Time
}

type quotaCache struct {
	mu        sync.Mutex
	m         map[string]quotaEntry
	listReads singleflight.Group
}

func (c *quotaCache) get(name string) (quotaEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[name]
	return e, ok && time.Since(e.at) < quotaFresh
}

func (c *quotaCache) put(name string, e quotaEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]quotaEntry{}
	}
	c.m[name] = e
}

var (
	errNoGateway   = i18n.Err("assistant-models_launchers.no_gateway")
	errNoLauncher  = errors.New("no such launcher")
	errUnsupported = quota.ErrUnsupported
)

// launcherQuota reads (or recalls) one launcher's quota; machine picks which machine reads a ~/.zshrc launcher. An
// error is this request's failure (no such launcher, the machine offline, the hub away); a gateway that has nothing to
// read or says no is an entry with its cause.
func (s *Service) launcherQuota(ctx context.Context, name, machine string, refresh bool) (quotaEntry, error) {
	if e, ok := s.models.quotas.get(name); ok && !refresh && (machine == "" || machine == e.machine) {
		return e, nil
	}
	e := quotaEntry{at: time.Now()}
	gw, err := s.launcherHTTP(ctx, name, machine, nil)
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoLauncher:
		return quotaEntry{}, errNoLauncher
	case errors.As(err, &re) && re.Code == assistantwire.CodeMachineOffline:
		return quotaEntry{}, apierr.ErrOffline
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoGateway:
		e.cause = errNoGateway
	case err != nil:
		e.cause = err
	}
	if err == nil {
		where, _ := gw.(map[string]any)
		base, _ := where["base_url"].(string)
		e.machine, _ = where["machine"].(string)
		var res struct {
			Report quota.Report `json:"report"`
		}
		params := map[string]any{"name": name, "machine": e.machine, "base_url": base, "tz": s.location(ctx).String()}
		if err := s.appCall(ctx, AppPlugins, assistantwire.PluginsQuota, params, &res); err != nil {
			if errors.As(err, &re) && re.Code == assistantwire.CodeAssistantOffline {
				return quotaEntry{}, err
			}
			if !strings.Contains(err.Error(), errUnsupported.Error()) && ctx.Err() != nil {
				return quotaEntry{}, err // cancelled: nothing to remember
			}
			e.cause = err
		} else {
			e.report = res.Report
		}
	}
	s.models.quotas.put(name, e)
	return e, nil
}

func (s *Service) launcherQuotaRoutes() {
	s.launcherQuotasRoute()
	s.handle("GET /api/v1/launchers/{name}/quota", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		e, err := s.launcherQuota(ctx, r.PathValue("name"), r.URL.Query().Get("machine"), r.URL.Query().Get("refresh") == "1")
		if err != nil {
			apierr.Call(w, err)
			return
		}
		out := map[string]any{"machine": e.machine, "checked_at": e.at.UTC()}
		if e.cause != nil {
			// Not a failure of this request: the gateway has nothing to read, or said no; the page shows why.
			out["error"] = i18n.Localize(e.cause, s.requestCtxLang(r.Context()))
			out["unsupported"] = strings.Contains(e.cause.Error(), errUnsupported.Error()) || errors.Is(e.cause, errNoGateway)
		} else {
			out["quota"] = e.report
		}
		apierr.WriteJSON(w, out)
	})
}

// Every gateway's quota together (#29464, docs/integrations/launchers.md "Quota"): GET /api/v1/launchers/quotas, what
// the Resources page lists as its gateway quotas. Each launcher with a gateway address is read as
// GET /api/v1/launchers/{name}/quota reads it (LauncherQuota, through the same one-minute cache), and the launchers
// that share a gateway and a key name are one entry, so a client draws the list without asking per launcher or
// merging anything itself. A launcher no quota extension knows, or with no gateway, is left out; one that could not be
// read is an entry with why, in the request's language.

// quotaListReads is how many launchers are read at once: each may wait on its gateway.
const quotaListReads = 4

var errQuotaMachineOffline = i18n.Err("assistant-models_launchers.quota_machine_offline")
var errQuotaRead = i18n.Err("assistant-models_launchers.quota_read_failed")

// gatewayQuotaLauncher is a launcher of an entry: its name and the name shown for it ("" shows Name).
type gatewayQuotaLauncher struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
}

// gatewayQuota is one entry of the list: a gateway and key with its report, or a launcher that could not be read with
// the reason (Error, no report).
type gatewayQuota struct {
	Launchers []gatewayQuotaLauncher `json:"launchers"`
	Machine   string                 `json:"machine,omitempty"`
	CheckedAt time.Time              `json:"checked_at"`
	Quota     *quota.Report          `json:"quota,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// quotaRead is one launcher's read: its entry (nil when there is nothing to list) and the key that merges it.
type quotaRead struct {
	key   string
	entry *gatewayQuota
}

// launcherQuotas reads every launcher with a gateway (at most quotaListReads at a time) and merges them by gateway and
// key name; lang is the language the reasons are written in.
func (s *Service) launcherQuotas(ctx context.Context, lang i18n.Lang) []gatewayQuota {
	stored := s.storedLaunchers(ctx)
	views := s.launcherViewsFrom(ctx, s.zshrcLaunchers(ctx, false), stored)
	return s.readLauncherQuotas(ctx, lang, views, stored)
}

func (s *Service) readLauncherQuotas(ctx context.Context, lang i18n.Lang, views []LauncherView, stored []storedLauncher) []gatewayQuota {
	channels := make(map[string]string)
	for _, launcher := range stored {
		if launcher.channelAlias != "" {
			channels[launcher.Name] = launcher.channelAlias
		}
	}
	shared := make(map[[2]string]int)
	var groups [][]int
	for index, view := range views {
		if view.BaseURL == "" {
			continue
		}
		if channel := channels[view.Name]; channel != "" {
			key := [2]string{channel, view.BaseURL}
			if group, ok := shared[key]; ok {
				groups[group] = append(groups[group], index)
				continue
			}
			shared[key] = len(groups)
		}
		groups = append(groups, []int{index})
	}
	reads := make([]quotaRead, len(views))
	slots := make(chan struct{}, quotaListReads)
	var wg sync.WaitGroup
	for _, group := range groups {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			name := views[group[0]].Name
			value, err, _ := s.models.quotas.listReads.Do(name, func() (any, error) {
				if ctx.Err() != nil {
					return quotaEntry{}, ctx.Err()
				}
				return s.launcherQuota(ctx, name, "", false)
			})
			for _, index := range group {
				reads[index] = gatewayQuotaResult(views[index], lang, value.(quotaEntry), err)
			}
		}()
	}
	wg.Wait()
	out := []gatewayQuota{}
	at := map[string]int{}
	for _, r := range reads {
		if r.entry == nil {
			continue
		}
		if i, ok := at[r.key]; ok {
			out[i].Launchers = append(out[i].Launchers, r.entry.Launchers...)
			continue
		}
		at[r.key] = len(out)
		out = append(out, *r.entry)
	}
	// the gateways by name and key, then the ones that could not be read
	slices.SortStableFunc(out, func(a, b gatewayQuota) int {
		if (a.Quota == nil) != (b.Quota == nil) {
			if a.Quota == nil {
				return 1
			}
			return -1
		}
		if a.Quota == nil {
			return cmp.Compare(a.Launchers[0].Name, b.Launchers[0].Name)
		}
		return cmp.Or(cmp.Compare(cmp.Or(a.Quota.GatewayName, a.Quota.Gateway), cmp.Or(b.Quota.GatewayName, b.Quota.Gateway)),
			cmp.Compare(a.Quota.KeyName, b.Quota.KeyName))
	})
	return out
}

// gatewayQuotaResult describes one launcher. Its entry merges with others of the same gateway and key name; a report with
// no key name, and a failure, stay the launcher's own.
func gatewayQuotaResult(v LauncherView, lang i18n.Lang, e quotaEntry, err error) quotaRead {
	who := []gatewayQuotaLauncher{{Name: v.Name, DisplayName: v.DisplayName}}
	fail := func(cause error) quotaRead {
		return quotaRead{key: "\x00" + v.Name, entry: &gatewayQuota{Launchers: who, CheckedAt: time.Now().UTC(), Error: i18n.Localize(cause, lang)}}
	}
	switch {
	case errors.Is(err, errNoLauncher):
		return quotaRead{}
	case errors.Is(err, apierr.ErrOffline):
		return fail(errQuotaMachineOffline)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return fail(i18n.Err("http-status.timeout"))
	case err != nil:
		return fail(errQuotaRead)
	case e.cause != nil && (errors.Is(e.cause, errNoGateway) || strings.Contains(e.cause.Error(), errUnsupported.Error())):
		return quotaRead{} // no quota extension reads this gateway: nothing to list
	case e.cause != nil:
		r := fail(errQuotaRead)
		r.entry.Machine, r.entry.CheckedAt = e.machine, e.at.UTC()
		return r
	}
	report := e.report
	key := "\x00" + v.Name
	if report.Gateway != "" && report.KeyName != "" {
		key = report.Gateway + "\x00" + report.KeyName
	}
	return quotaRead{key: key, entry: &gatewayQuota{Launchers: who, Machine: e.machine, CheckedAt: e.at.UTC(), Quota: &report}}
}

// launcherQuotasRoute is GET /api/v1/launchers/quotas: {"gateways": [...]}, an empty list with no gateway to read;
// LauncherQuotaRoutes registers it beside the one launcher's route.
func (s *Service) launcherQuotasRoute() {
	s.handle("GET /api/v1/launchers/quotas", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		apierr.WriteJSON(w, map[string]any{"gateways": s.launcherQuotas(ctx, s.requestCtxLang(r.Context()))})
	})
}
