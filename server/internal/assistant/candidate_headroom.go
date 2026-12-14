package assistant

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pace-based quota headroom of a tier's candidate (docs/assistant/model-profiles.md "Choosing a candidate",
// docs/server/usage-windows.md "UI (web)" pace). The web's pace (web/src/lib/usage-pace.ts) compares a window's use
// with an even spread: expected = elapsed / window length. Dispatch uses the same elapsed share with two additions:
//
//   - a start share, so a window that has just reset lets some work start instead of none (5 h: one hour's share,
//     0.2; 7 d: one day's share, 1/7);
//   - a reserve kept for the owner's own conversations (5 h: 15 %, 7 d: 10 %).
//
// Per account and window: headroom (percentage points) = max(elapsed share, start share) × (1 − reserve) × 100 − used.
// An account's headroom is the smallest of its windows that apply to the candidate's model, floored at zero; the
// candidate's headroom H is the sum over the deduplicated accounts of its launcher's usage provider, in units of one
// account-window (0.17 = 17 points). What was not used earlier stays available later, because the elapsed share only
// grows. A stale reading, or none at all, is unknown, never full and never empty.

// paceWindow is one window length's start share and reserve.
type paceWindow struct {
	start, reserve float64
}

var (
	paceShort = paceWindow{start: 0.2, reserve: 0.15}     // the 5-hour window
	paceLong  = paceWindow{start: 1.0 / 7, reserve: 0.10} // the weekly window
)

// paceFor is the parameters of a window of this length: a window under a day is paced like the 5-hour one, a longer
// one like the weekly one.
func paceFor(minutes int) paceWindow {
	if minutes < 24*60 {
		return paceShort
	}
	return paceLong
}

// usageWindowMinutes is a window's length from its label ("5h", "7d"), falling back to window_minutes, as the web's
// windowMinutes does.
func usageWindowMinutes(w proto.UsageWindow) int {
	label := strings.TrimSpace(strings.ToLower(w.Label))
	if n := len(label); n > 1 {
		var v int
		ok := true
		for _, r := range label[:n-1] {
			if r < '0' || r > '9' {
				ok = false
				break
			}
			v = v*10 + int(r-'0')
		}
		if ok && v > 0 {
			switch label[n-1] {
			case 'm':
				return v
			case 'h':
				return v * 60
			case 'd':
				return v * 24 * 60
			}
		}
	}
	return w.WindowMinutes
}

// windowHeadroom is one window's headroom in percentage points and when it turns positive again; ok is false when the
// window cannot be judged (no length, no reset time on a window in use, or a reset time that has passed or lies beyond
// one window). A window with nothing used and no reset time has not started its clock (Antigravity's per-model pools
// report no reset until their first use, #17011): it is judged as one that has just reset, its start share.
func windowHeadroom(w proto.UsageWindow, now time.Time) (pp float64, recovers time.Time, ok bool) {
	return windowHeadroomFor(w, now, candidatePolicyPace)
}

// windowHeadroomFor is windowHeadroom under policy. Ordered ignores elapsed pace and keeps the whole allowance above
// the window's reserve available until it is used; exhaustion recovers only at the window reset.
func windowHeadroomFor(w proto.UsageWindow, now time.Time, policy string) (pp float64, recovers time.Time, ok bool) {
	minutes := usageWindowMinutes(w)
	if minutes <= 0 {
		return 0, time.Time{}, false
	}
	p := paceFor(minutes)
	allowed := (1 - p.reserve) * 100
	ordered := policy == candidatePolicyOrdered
	if w.ResetsAt == nil || w.ResetsAt.IsZero() || w.ResetsAt.Unix() <= 0 {
		if w.UsedPercent != 0 {
			return 0, time.Time{}, false
		}
		if ordered {
			return allowed, now, true
		}
		return p.start * allowed, now, true
	}
	length := time.Duration(minutes) * time.Minute
	left := w.ResetsAt.Sub(now)
	if left <= 0 || left > length {
		return 0, time.Time{}, false
	}
	if ordered {
		pp = allowed - w.UsedPercent
		if pp > 0 {
			return pp, now, true
		}
		return pp, *w.ResetsAt, true
	}
	elapsed := float64(length-left) / float64(length)
	share := max(elapsed, p.start)
	pp = share*allowed - w.UsedPercent
	if pp > 0 {
		return pp, now, true
	}
	// The window turns positive once the elapsed share needs no more than used; past the end, at its reset.
	need := w.UsedPercent / allowed
	start := w.ResetsAt.Add(-length)
	recovers = *w.ResetsAt
	if need < 1 {
		if at := start.Add(time.Duration(need * float64(length))); at.Before(recovers) {
			recovers = at
		}
	}
	return pp, recovers, true
}

// windowForModel is whether window w measures model's use: a plan window always does; a per-model window
// (proto.UsageWindow.Model, such as one pool of a provider's models) only when the candidate's model belongs to it.
// Without a model the per-model windows cannot be matched and are left out.
func windowForModel(w proto.UsageWindow, model string) bool {
	if w.Model == "" {
		return true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false
	}
	named := strings.ToLower(strings.TrimSpace(w.Model))
	if named == model || strings.Contains(model, named) || strings.Contains(named, model) {
		return true
	}
	// A window named for a group of models ("Alpha and Beta models") matches a model id that carries one of its
	// family words ("alpha-2-large").
	for _, word := range strings.FieldsFunc(named, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(word) < 3 || modelGroupFiller[word] {
			continue
		}
		if strings.Contains(model, word) {
			return true
		}
	}
	return false
}

// modelGroupFiller are the words of a group window's name that name no model family.
var modelGroupFiller = map[string]bool{"and": true, "models": true, "model": true, "the": true, "all": true, "other": true, "others": true}

// candidateHeadroom is a candidate's pace-based headroom (the contract's dispatch headroom).
type candidateHeadroom struct {
	// Known: at least one fresh account of the provider had a window that applies. Unknown headroom is neither full
	// nor empty: it adds nothing to the score and excludes nothing.
	Known bool `json:"known"`
	// H is the sum of the accounts' headroom in account-windows (0.17 = 17 percentage points); meaningful with Known.
	H float64 `json:"h"`
	// Percent is H in percentage points, as the candidates route shows it.
	Percent float64 `json:"percent"`
	// Stale: the provider had accounts, but every one of them was out of date.
	Stale bool `json:"stale"`
	// Accounts is how many fresh accounts were counted.
	Accounts int `json:"accounts,omitempty"`
	// RecoversAt is, when H ≤ 0, the earliest time one counted account has headroom again; nil otherwise.
	RecoversAt *time.Time `json:"recovers_at,omitempty"`
	limit      windowLimit
}

type windowLimit struct {
	ok       bool
	used, pp float64
}

func (limit windowLimit) deficit() float64 { return max(0, -limit.pp) }

func (h candidateHeadroom) ExhaustedHeadroom() (float64, *time.Time, bool) {
	if !h.Known || h.Stale || h.H > 0 {
		return 0, nil, false
	}
	return h.Percent, h.RecoversAt, true
}

func (h candidateHeadroom) ObservedWindow() (float64, float64, bool) {
	return h.limit.used, h.limit.deficit(), h.limit.ok
}

// accountStale is the client rule of docs/server/usage-windows.md: Stale, or past StaleAt.
func accountStale(a proto.UsageAccount, now time.Time) bool {
	return a.Stale || a.StaleAt != nil && !now.Before(*a.StaleAt)
}

// headroomOf is provider's pace-based headroom for model over the merged accounts at now. Pure. Accounts are
// deduplicated by their row id (the merge already folds one account seen by several sources into one row).
func headroomOf(accounts []proto.UsageAccount, provider, model string, now time.Time) candidateHeadroom {
	return headroomOfFor(accounts, provider, model, now, candidatePolicyPace)
}

// headroomOfFor is headroomOf under policy.
func headroomOfFor(accounts []proto.UsageAccount, provider, model string, now time.Time, policy string) candidateHeadroom {
	provider = models.CanonicalHeadroomProvider(provider)
	var out candidateHeadroom
	if provider == "" {
		return out
	}
	seen := map[string]bool{}
	matched, stale := 0, 0
	var recovers *time.Time
	var limit windowLimit
	for _, a := range accounts {
		if models.CanonicalHeadroomProvider(a.Provider) != provider || len(a.Windows) == 0 {
			continue
		}
		if key := cmp.Or(a.Ref, a.ID); key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		matched++
		if accountStale(a, now) {
			stale++
			continue
		}
		pp, used, at, ok := accountHeadroomFor(a, model, now, policy)
		if !ok {
			continue
		}
		out.Known = true
		out.Accounts++
		if pp > 0 {
			out.H += pp / 100
			continue
		}
		current := windowLimit{ok: true, used: used, pp: pp}
		if recovers == nil || at.Before(*recovers) || at.Equal(*recovers) && current.deficit() < limit.deficit() {
			t := at
			recovers, limit = &t, current
		}
	}
	out.Stale = matched > 0 && stale == matched
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
		out.limit = limit
	}
	return out
}

// accountHeadroom is one account's headroom: the smallest of its windows that apply to model, with the time the
// binding windows have all turned positive; false when none applies or can be judged.
func accountHeadroom(a proto.UsageAccount, model string, now time.Time) (float64, time.Time, bool) {
	points, _, recovery, ok := accountHeadroomFor(a, model, now, candidatePolicyPace)
	return points, recovery, ok
}

// accountHeadroomFor is accountHeadroom under policy.
func accountHeadroomFor(a proto.UsageAccount, model string, now time.Time, policy string) (float64, float64, time.Time, bool) {
	var (
		least, leastUsed float64
		recovers         time.Time
		found            bool
	)
	for _, w := range a.Windows {
		if !windowForModel(w, model) {
			continue
		}
		pp, at, ok := windowHeadroomFor(w, now, policy)
		if !ok {
			continue
		}
		if !found || pp < least {
			least, leastUsed = pp, w.UsedPercent
		}
		if pp <= 0 && at.After(recovers) {
			recovers = at
		}
		found = true
	}
	return least, leastUsed, recovers, found
}

// usageAccounts is the merged usage accounts; nil without a fleet.
func (s *Service) usageAccounts(ctx context.Context) []proto.UsageAccount {
	if s.devs == nil {
		return nil
	}
	return s.devs.UsageAccounts(ctx)
}

// candidateHeadroomAt is the headroom of launcher + model on machine, given the accounts read once for a dispatch. The
// usage provider is the launcher's (docs/assistant/model-profiles.md "Choosing a candidate"): a launcher in an
// admission group with a gateway quota_pool reads that pool's provider, else an alias of a channel that declares its
// quota source (execution_channels.go) the channel's, the model counted under the pool the channel names for it; any
// other the agent it runs (launcherProvider: claude, codex, agy → antigravity); "" is unknown.
//
// A launcher with a gateway quota_pool counts only that gateway's accounts (poolAccounts), never a computer's own
// subscription of the same provider (#17011). A non-gateway local subscription launcher counts only the local accounts
// reported by machine (machineLocalAccounts), so distinct accounts on different machines keep separate headroom while a
// shared account reported by multiple machines remains visible to each of them; when machine has no fresh local reading
// it stays unknown/stale rather than falling back to provider-wide capacity across other machines. When the usage
// windows say nothing fresh about a gateway provider (a gateway lists accounts whose numbers carry no time window, so
// they never become usage rows), the account-pool view that already decides detours answers instead: the pool's
// inventory for a quota_pool launcher, or the provider's capacity (capacityHeadroom) for an unmatched custom-gateway
// launcher.
func (s *Service) candidateHeadroomAt(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time) candidateHeadroom {
	return s.candidateHeadroomAtFor(ctx, accounts, machine, launcher, model, now, candidatePolicyPace)
}

// candidateHeadroomAtFor is candidateHeadroomAt under policy.
func (s *Service) candidateHeadroomAtFor(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time, policy string) candidateHeadroom {
	requestedModel := model
	pool, pooled := s.gatewayPoolFor(ctx, machine, launcher)
	var provider string
	customGateway := false
	if pooled {
		var ok bool
		pool, model, ok = s.resolvePoolProvider(ctx, machine, launcher, model, pool)
		if !ok {
			return candidateHeadroom{}
		}
		provider = pool.Provider
		accounts = poolAccounts(accounts, pool.Source)
	} else {
		provider = models.CanonicalHeadroomProvider(s.launcherProvider(ctx, machine, launcher))
		customGateway = s.isCustomGatewayLauncher(ctx, machine, launcher)
		if !customGateway {
			accounts = s.machineLocalAccounts(ctx, accounts, machine)
		}
	}
	if provider == "" {
		return candidateHeadroom{}
	}
	h := headroomOfFor(accounts, provider, model, now, policy)
	if h.Known || h.Stale || s.devs == nil {
		return h
	}
	if pooled {
		return inventoryHeadroom(s.devs.UsageGatewayAccounts(), pool, requestedModel, now)
	}
	if !customGateway {
		return h
	}
	return capacityHeadroom(s.capacitySnapshot(ctx), provider)
}

// isCustomGatewayLauncher reports whether launcher on machine routes through a non-official third-party gateway
// BaseURL (not an empty local endpoint and not official Anthropic / OpenAI API hosts). Such launchers do not use
// the machine's local subscription accounts and may fall back to provider-wide capacity when unmatched to a pool.
func (s *Service) isCustomGatewayLauncher(ctx context.Context, machine, launcher string) bool {
	baseURL := strings.TrimSpace(s.launcherBaseURL(ctx, machine, launcher))
	if baseURL == "" || proto.AnthropicAPI(baseURL) || isOfficialOpenAIAPI(baseURL) {
		return false
	}
	return true
}

func isOfficialOpenAIAPI(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// machineLocalAccounts keeps only usage accounts that belong to machine's local subscriptions.
// Accounts carrying canonical MachineIDs match exclusively by machine ID (including shared accounts folded across
// multiple machines). Legacy rows without MachineIDs fall back to local Origin ("<machine id>/...") and display
// Machines; gateway-only rows are excluded, while completely unattributed rows (neither machine nor gateway
// provenance) remain readable for single-machine fixtures.
func (s *Service) machineLocalAccounts(ctx context.Context, accounts []proto.UsageAccount, machine string) []proto.UsageAccount {
	machine = strings.TrimSpace(machine)
	if machine == "" {
		return accounts
	}
	ids, names := s.machineUsageMatchers(ctx, machine)
	return filterMachineLocalAccounts(accounts, ids, names)
}

func (s *Service) machineUsageMatchers(ctx context.Context, machine string) (ids, names []string) {
	addID := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	addName := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(names, v) {
			names = append(names, v)
		}
	}
	addID(machine)
	if s.devs != nil {
		addID(s.devs.Canonical(machine))
		if ld, ok := s.devs.(*logicalDevices); ok {
			if target, redirected := ld.liveTarget(machine); redirected {
				addID(target)
				addID(ld.Devices.Canonical(target))
			}
		}
		if phys := s.physicalDevices(); phys != nil {
			addID(phys.Canonical(machine))
		}
		for _, id := range slices.Clone(ids) {
			if sum, ok := s.devs.Summary(id); ok {
				addID(sum.ID)
				addName(sum.Name)
			}
		}
	}
	if dev, ok := s.machineByName(ctx, machine); ok {
		addID(dev.ID)
		addName(dev.Name)
	}
	for _, id := range ids {
		addName(id)
	}
	return ids, names
}

func filterMachineLocalAccounts(accounts []proto.UsageAccount, machineIDs, machineNames []string) []proto.UsageAccount {
	var out []proto.UsageAccount
	for _, a := range accounts {
		if matchesLocalAccountMachine(a, machineIDs, machineNames) {
			out = append(out, a)
		}
	}
	return out
}

func matchesLocalAccountMachine(a proto.UsageAccount, machineIDs, machineNames []string) bool {
	if len(a.MachineIDs) > 0 {
		for _, mid := range a.MachineIDs {
			if slices.Contains(machineIDs, mid.String()) {
				return true
			}
		}
		return false
	}
	originID := localAccountOriginMachine(a)
	if originID != "" && len(a.Machines) <= 1 {
		return slices.Contains(machineIDs, originID)
	}
	if originID != "" || len(a.Machines) > 0 {
		if originID != "" && slices.Contains(machineIDs, originID) {
			return true
		}
		for _, name := range a.Machines {
			if slices.Contains(machineNames, name) {
				return true
			}
		}
		return false
	}
	if len(a.Sources) > 0 || a.Ref != "" || a.Pass {
		return false
	}
	return true
}

func localAccountOriginMachine(a proto.UsageAccount) string {
	if !a.Local || len(a.Sources) > 0 || a.Origin == "" {
		return ""
	}
	id, _, ok := strings.Cut(a.Origin, "/")
	if !ok || id == "" || strings.ContainsAny(id, ":#") {
		return ""
	}
	return id
}

func isQuotaProvider(p string) bool {
	return p == "claude" || p == "codex" || p == "antigravity"
}

// gatewayPoolFor resolves launcher's gateway quota pool on machine: an explicit admission-group or channel-alias
// binding first (gatewayPool), else an unambiguous gateway match by the launcher's custom BaseURL (such as
// ANTHROPIC_BASE_URL in launchers.zshrc or a managed launcher) against configured channels, admission-group
// launchers, or enabled usage gateway sources. Official Anthropic endpoints never match a third-party gateway pool.
func (s *Service) gatewayPoolFor(ctx context.Context, machine, launcher string) (GatewayQuotaPool, bool) {
	if pool, ok := s.gatewayPool(ctx, launcher); ok {
		return pool, true
	}
	baseURL := s.launcherBaseURL(ctx, machine, launcher)
	if baseURL == "" || proto.AnthropicAPI(baseURL) {
		return GatewayQuotaPool{}, false
	}
	want := normalGatewayEndpoint(baseURL)
	if want == "" {
		return GatewayQuotaPool{}, false
	}
	var (
		matched  GatewayQuotaPool
		found    bool
		conflict bool
	)
	record := func(p GatewayQuotaPool) {
		if !p.valid() || conflict {
			return
		}
		if !found {
			matched, found = p, true
			return
		}
		if matched.Source != p.Source {
			conflict = true
			return
		}
		if models.CanonicalHeadroomProvider(matched.Provider) != models.CanonicalHeadroomProvider(p.Provider) {
			matched.Provider = "auto"
		}
	}
	catalog, _ := s.channelCatalog(ctx)
	for _, c := range catalog {
		if c.Quota == nil {
			continue
		}
		pool := GatewayQuotaPool{Source: c.Quota.Source, Provider: c.Quota.Provider}
		if !pool.valid() {
			continue
		}
		urlMatch := normalGatewayEndpoint(c.BaseURL) == want
		for _, ep := range c.Endpoints {
			if !urlMatch && ep.BaseURL != "" && normalGatewayEndpoint(ep.BaseURL) == want {
				urlMatch = true
			}
		}
		if urlMatch {
			record(pool)
		}
	}
	cfg := s.admissionSettings(ctx)
	if cfg.Enabled == nil || *cfg.Enabled {
		for _, g := range cfg.LauncherGroups {
			if g.QuotaPool == nil || !g.QuotaPool.valid() {
				continue
			}
			for _, member := range g.Launchers {
				if u := s.launcherBaseURL(ctx, machine, member); u != "" && normalGatewayEndpoint(u) == want {
					record(*g.QuotaPool)
					break
				}
			}
		}
	}
	if conflict {
		return GatewayQuotaPool{}, false
	}
	if found {
		return matched, true
	}
	if s.devs != nil {
		if src, ok := s.devs.UsageGatewaySourceForURL(baseURL); ok {
			pool := GatewayQuotaPool{Source: src, Provider: "auto"}
			if pool.valid() {
				return pool, true
			}
		}
	}
	return GatewayQuotaPool{}, false
}

// resolvePoolProvider splits multi-provider gateway readings (Claude vs Codex vs Antigravity) by resolving
// Provider == "auto" to the model's explicit provider pool or the launcher's own provider, and refusing to mix
// readings when a launcher's known provider conflicts with an explicit pool provider (matching deferGatewayStart).
func (s *Service) resolvePoolProvider(ctx context.Context, machine, launcher, model string, pool GatewayQuotaPool) (GatewayQuotaPool, string, bool) {
	poolModel := s.channelPoolModel(ctx, launcher, model)
	launcherProv := models.CanonicalHeadroomProvider(s.launcherProvider(ctx, machine, launcher))
	poolProv := models.CanonicalHeadroomProvider(pool.Provider)
	modelPoolProv := ""
	if poolModel != model {
		if p := models.CanonicalHeadroomProvider(poolModel); isQuotaProvider(p) {
			modelPoolProv = p
		}
	}
	if poolProv == "auto" {
		if modelPoolProv != "" {
			pool.Provider = modelPoolProv
			return pool, model, true
		}
		if launcherProv == "" {
			return GatewayQuotaPool{}, "", false
		}
		pool.Provider = launcherProv
		return pool, poolModel, true
	}
	if !isQuotaProvider(poolProv) {
		return GatewayQuotaPool{}, "", false
	}
	pool.Provider = poolProv
	if modelPoolProv != "" {
		if modelPoolProv != poolProv {
			return GatewayQuotaPool{}, "", false
		}
		return pool, model, true
	}
	if launcherProv != "" && launcherProv != poolProv {
		return GatewayQuotaPool{}, "", false
	}
	return pool, poolModel, true
}

// poolAccounts keeps the usage rows gateway source reported: their gateway reference or origin is scoped by the
// source's id ("<source>:<account>", "<source>#<n>").
func poolAccounts(accounts []proto.UsageAccount, source string) []proto.UsageAccount {
	var out []proto.UsageAccount
	for _, a := range accounts {
		if strings.HasPrefix(a.Ref, source+":") || strings.HasPrefix(a.Origin, source+":") || strings.HasPrefix(a.Origin, source+"#") {
			out = append(out, a)
		}
	}
	return out
}

// noReadingHeadroom is what one schedulable account with no window reading counts: a window that has just reset, the
// short window's start share (0.17).
var noReadingHeadroom = paceShort.start * (1 - paceShort.reserve)

// inventoryHeadroom is a gateway pool's headroom from its account list when its accounts carry no window numbers.
// Pure. Each fresh, enabled account of the pool's provider counts noReadingHeadroom when the gateway can schedule it
// now, and nothing when it cannot (cooling down, exhausted), recovering at its cooldown end or nearest window reset.
// When model is non-empty and an account reports ModelAvailability, only a matching answer that selects the model can
// contribute; no matching answer, unknown and unsupported are known unavailable. Accounts without model answers keep
// the account-level behavior, so an older gateway's inventory is unchanged. Unknown when the pool has no such account
// or every one is stale.
func inventoryHeadroom(inv proto.GatewayAccounts, pool GatewayQuotaPool, model string, now time.Time) candidateHeadroom {
	var out candidateHeadroom
	matched, stale := 0, 0
	var recovers *time.Time
	for _, a := range inv.Accounts {
		if a.Source != pool.Source || models.CanonicalHeadroomProvider(a.Provider) != models.CanonicalHeadroomProvider(pool.Provider) || a.Status == "disabled" {
			continue
		}
		matched++
		if a.Stale {
			stale++
			continue
		}
		cooling := a.CooldownUntil != nil && a.CooldownUntil.After(now)
		if model != "" && len(a.ModelAvailability) > 0 {
			answer, found := gatewayModelAnswer(a, model)
			if found && answer.Stale {
				stale++
				continue
			}
			out.Known = true
			out.Accounts++
			if found && a.Schedulable && !cooling && gatewayModelSelectableNow(answer, now) {
				out.H += noReadingHeadroom
				continue
			}
			var at *time.Time
			if found {
				at = inventoryModelRecovery(a, answer, model, cooling, now)
			}
			if at != nil && (recovers == nil || at.Before(*recovers)) {
				recovers = at
			}
			continue
		}
		out.Known = true
		out.Accounts++
		if a.Schedulable && !cooling {
			out.H += noReadingHeadroom
			continue
		}
		at := inventoryRecovery(a, cooling, now)
		if at != nil && (recovers == nil || at.Before(*recovers)) {
			recovers = at
		}
	}
	out.Stale = matched > 0 && stale == matched
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
	}
	return out
}

// gatewayModelAnswer is the account's answer for model, matching the id itself or a public alias the gateway reported.
// No base-name/effort inference is made without such an alias.
func gatewayModelAnswer(a proto.GatewayAccount, model string) (proto.GatewayModelAvailability, bool) {
	for _, answer := range a.ModelAvailability {
		if proto.SameLauncherModel(answer.Model, model) {
			return answer, true
		}
		for _, public := range answer.PublicModels {
			if proto.SameLauncherModel(public, model) {
				return answer, true
			}
		}
	}
	return proto.GatewayModelAvailability{}, false
}

// gatewayModelSelectableNow is whether a model answer lets work through now. Explicit yes/available answers are
// authoritative; a support-only entry (no selectable, state or capability answer) leaves readiness to the account's
// scheduling and cooldown fields. An explicit unknown, no, unsupported or other blocking state never counts.
func gatewayModelSelectableNow(m proto.GatewayModelAvailability, now time.Time) bool {
	if m.CooldownUntil.After(now) || m.AvailableAt.After(now) {
		return false
	}
	switch m.Selectable {
	case "", "yes":
	default: // no, unknown or an unrecognized value
		return false
	}
	switch m.State {
	case "", "available":
	default:
		return false
	}
	switch m.Capability {
	case "unsupported":
		return false
	case "unknown":
		return m.Selectable == "yes" || m.State == "available"
	default: // "" (not reported) or supported
		return true
	}
}

// inventoryModelRecovery is when a blocked model answer may take work again: the account or model cooldown and the
// model's available_at, then an applicable quota-window reset only for a temporary quota hold. An unsupported or
// unknown model does not inherit another model's reset clock.
func inventoryModelRecovery(a proto.GatewayAccount, m proto.GatewayModelAvailability, model string, cooling bool, now time.Time) *time.Time {
	var soonest *time.Time
	add := func(at time.Time) {
		if !at.After(now) || soonest != nil && !at.Before(*soonest) {
			return
		}
		t := at
		soonest = &t
	}
	if cooling && modelRecoveryPlausible(m) {
		add(*a.CooldownUntil)
	}
	add(m.CooldownUntil)
	add(m.AvailableAt)
	if soonest != nil || !modelQuotaHold(m) || !modelRecoveryPlausible(m) {
		return soonest
	}
	for _, w := range a.Windows {
		if w.ResetsAt != nil && gatewayWindowAppliesToModel(w, model) {
			add(*w.ResetsAt)
		}
	}
	return soonest
}

// modelRecoveryPlausible is false when the answer says the model is unsupported or its selectability is unknown:
// an account-level cooldown or quota reset does not make that answer true again. An explicit model available_at is
// still honored by the caller.
func modelRecoveryPlausible(m proto.GatewayModelAvailability) bool {
	if m.Capability == "unsupported" || m.State == "unsupported" || m.State == "unknown" || m.Selectable == "unknown" {
		return false
	}
	return true
}

func modelQuotaHold(m proto.GatewayModelAvailability) bool {
	switch m.State {
	case "cooldown", "exhausted", "restricted":
		return true
	}
	switch m.Reason {
	case "upstream_quota", "five_hour", "weekly", "rate_limited", "account_hold", "quota_gate":
		return true
	}
	return false
}

// gatewayWindowAppliesToModel is the inventory-window counterpart of accountWindowForModel: account-scoped windows
// always apply; a model-scoped window applies only when it names the requested model. An unnamed model window cannot
// be attributed and is left out rather than borrowed from another model.
func gatewayWindowAppliesToModel(w proto.GatewayWindow, model string) bool {
	switch strings.ToLower(strings.TrimSpace(w.Scope)) {
	case "", "account":
		return true
	case "model":
		name := strings.TrimSpace(w.ScopedModel)
		return name != "" && windowForModel(proto.UsageWindow{Model: name}, model)
	default:
		return false
	}
}

// inventoryRecovery is when an account the gateway cannot schedule may take work again: its cooldown end, else its
// nearest future window reset; nil when no time is known.
func inventoryRecovery(a proto.GatewayAccount, cooling bool, now time.Time) *time.Time {
	if cooling {
		t := *a.CooldownUntil
		return &t
	}
	var soonest *time.Time
	for _, w := range a.Windows {
		if w.ResetsAt != nil && w.ResetsAt.After(now) && (soonest == nil || w.ResetsAt.Before(*soonest)) {
			t := *w.ResetsAt
			soonest = &t
		}
	}
	return soonest
}

// capacityHeadroom is a provider's headroom from the account-pool capacity view when no window says more. Pure.
// Fresh and saturated: known, none, recovering at the nearest recovery. Fresh with schedulable accounts: each counts
// noReadingHeadroom. Stale or not known: unknown.
func capacityHeadroom(snap proto.CapacitySnapshot, provider string) candidateHeadroom {
	p, ok := snap.Provider(provider)
	if !ok || p.Accounts == 0 {
		return candidateHeadroom{}
	}
	if p.Stale {
		return candidateHeadroom{Stale: true}
	}
	out := candidateHeadroom{Known: true, Accounts: p.Accounts, H: float64(p.Available) * noReadingHeadroom}
	out.Percent = out.H * 100
	if out.H <= 0 && p.EarliestRecovery != nil {
		t := *p.EarliestRecovery
		out.RecoversAt = &t
	}
	return out
}
