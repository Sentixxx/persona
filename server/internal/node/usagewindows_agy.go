package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyStatusTimeout     = 1500 * time.Millisecond
	agyStatusCacheTTL    = 5 * time.Minute
	agyUsageMinInterval  = 5 * time.Minute
	agyUsageErrorBackoff = 30 * time.Minute
	agyUsageProbeTimeout = 25 * time.Second
	agyUsageParallel     = 3
	agyUsagePrefix       = "agy-launcher:"
	agyNativeService     = "/exa.language_server_pb.LanguageServerService/"
)

var (
	agyNativeHTTPPortRE = lazyre.New(`(?m)random port at (\d+) for HTTP(?:\r?\n|$)`)
	agyQuotaDurationRE  = lazyre.New(`^(\d+(?:\.\d+)?)([smhdw])$`)
	agyLocalUserStatus  = probeLocalAgyUserStatus
	agyUsageProbeFunc   = probeAgyWrapperUsage
	agyUsageNow         = time.Now
)

type agyUsageProbe struct {
	next time.Time
}

type agyUsageLauncher struct {
	name string
	path string
}

// isAgyWrapperLauncher: a per-account agy wrapper the usage poller asks through `<launcher> acp`. A remote-agent
// launcher is none: `agy acp` takes no --remote-agent, and the built-in remote row is no command of its own.
func isAgyWrapperLauncher(l proto.Launcher) bool {
	return l.Agent == agyAgent && l.Name != "" && l.Name != agyAgent && !l.RemoteAgent && (l.Source == "path" || l.Source == "zshrc")
}

// agyUsageLaunchers uses the existing launcher discovery. A cached list without wrappers needs no background shell scan.
func (n *Node) agyUsageLaunchers(ctx context.Context) []proto.Launcher {
	launcherCache.Lock()
	cached := launcherCache.list
	launcherCache.Unlock()
	if cached == nil {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ := n.launchers(ctx)
		return list
	}
	for _, l := range cached {
		if isAgyWrapperLauncher(l) {
			return n.cachedLaunchers()
		}
	}
	return nil
}

// collectAgyWrapperUsage polls due wrappers outside the usage lock. Empty or failed reads back off and retain the last sample.
func (n *Node) collectAgyWrapperUsage(ctx context.Context, previous map[string]agyUsageProbe, found map[string]proto.UsageNodeAccount) map[string]agyUsageProbe {
	if ctx.Err() != nil {
		return nil
	}
	launchers := n.agyUsageLaunchers(ctx)
	if len(launchers) == 0 || ctx.Err() != nil {
		return nil
	}
	launcherCache.Lock()
	scripts := launcherCache.scripts
	launcherCache.Unlock()

	now := agyUsageNow()
	updates := make(map[string]agyUsageProbe)
	var mu sync.Mutex
	var probes errgroup.Group
	probes.SetLimit(agyUsageParallel)
	for _, l := range launchers {
		if ctx.Err() != nil {
			break
		}
		if !isAgyWrapperLauncher(l) || now.Before(previous[l.Name].next) {
			continue
		}
		target := agyUsageLauncher{name: l.Name}
		if l.Source == "path" {
			target.path = scripts[l.Name]
		}
		probes.Go(func() error {
			if ctx.Err() != nil {
				return nil
			}
			started := agyUsageNow()
			probeCtx, cancel := context.WithTimeout(ctx, agyUsageProbeTimeout)
			defer cancel()
			account := agyUsageProbeFunc(probeCtx, target)
			if ctx.Err() != nil {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if probeCtx.Err() != nil || len(account.Windows) == 0 {
				updates[target.name] = agyUsageProbe{next: started.Add(agyUsageErrorBackoff)}
				return nil
			}
			updates[target.name] = agyUsageProbe{next: started.Add(agyUsageMinInterval)}
			account.SourceKey = agyUsagePrefix + codexUsageKey(target.name)[:16]
			found[account.SourceKey] = account
			return nil
		})
	}
	_ = probes.Wait()
	return updates
}

func isAgyUsageProvider(provider string) bool {
	return strings.EqualFold(provider, agyAgent) || strings.EqualFold(provider, "antigravity")
}

// replaceSingleAgyRuntimeUsage preserves replacement for a legacy companion with one account. Once a runtime has
// reported multiple accounts, a locally inferred identity cannot safely replace any of them.
func replaceSingleAgyRuntimeUsage(accounts map[string]proto.UsageNodeAccount, base string, sampledAt time.Time) bool {
	var previous string
	for source, account := range accounts {
		if strings.HasPrefix(source, base+":") && isAgyUsageProvider(account.Provider) {
			if previous != "" || sampledAt.Before(account.SampledAt) {
				return false
			}
			previous = source
		}
	}
	delete(accounts, previous)
	return true
}

// dedupeAgyUsage keeps the newest sample per account, using an unambiguous email when a key is missing.
// A tied runtime sample wins.
func dedupeAgyUsage(accounts map[string]proto.UsageNodeAccount) {
	isAgySample := func(source string, account proto.UsageNodeAccount) bool {
		return isAgyUsageProvider(account.Provider) &&
			(strings.HasPrefix(source, "runtime:agy") || strings.HasPrefix(source, agyUsagePrefix))
	}
	emailKeys := make(map[string]string)
	for source, account := range accounts {
		if !isAgySample(source, account) || account.AccountKey == "" {
			continue
		}
		if email := agyUsageEmail(account.Name); email != "" {
			if key, seen := emailKeys[email]; seen && key != account.AccountKey {
				emailKeys[email] = "" // The email cannot identify a unique keyed account.
			} else {
				emailKeys[email] = account.AccountKey
			}
		}
	}

	latest := make(map[string]string)
	for source, account := range accounts {
		if !isAgySample(source, account) {
			continue
		}
		group := "key:" + account.AccountKey
		if account.AccountKey == "" {
			email := agyUsageEmail(account.Name)
			key, seen := emailKeys[email]
			if email == "" || seen && key == "" {
				continue
			}
			if key == "" {
				group = "email:" + email
			} else {
				group = "key:" + key
				account.AccountKey = key
				accounts[source] = account
			}
		}
		previous, seen := latest[group]
		if !seen {
			latest[group] = source
			continue
		}
		order := account.SampledAt.Compare(accounts[previous].SampledAt)
		if order > 0 || order == 0 && source > previous {
			delete(accounts, previous)
			latest[group] = source
		} else {
			delete(accounts, source)
		}
	}
}

func agyUsageEmail(name string) string {
	if !strings.Contains(name, "@") {
		return ""
	}
	return strings.ToLower(cleanAgyText(name, 0))
}

// probeAgyWrapperUsage starts a private ACP worker, reads its quota and signed-in identity, then stops its process group.
func probeAgyWrapperUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	var empty proto.UsageNodeAccount
	// The legacy companion lookup scans persona-agy-*; keep these per-launcher logs out of that lookup.
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty
	}
	logPath := filepath.Join(dir, "native.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return empty
	}
	cmd := agyUsageCommand(ctx, launcher, logPath, dir)
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return empty
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return empty
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// Closing our pipe ends also unblocks reads if a descendant kept stdout open.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return empty
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()

	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	requests := json.NewEncoder(in)
	if !agyUsageACPCall(requests, lines, 1, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "persona", "version": "0.1.0"},
	}) || !agyUsageACPCall(requests, lines, 2, "session/list", map[string]any{}) {
		return empty
	}
	port := waitAgyUsagePort(ctx, logPath)
	if port == 0 {
		return empty
	}
	client := agyNativeHTTPClient()
	quota, err := readAgyNativeJSON(ctx, client, port, "RetrieveUserQuotaSummary", `{"request":{"forceRefresh":false}}`, 1<<20)
	if err != nil {
		return empty
	}
	sampledAt := agyUsageNow().UTC()
	windows := parseAgyQuotaWindows(quota, sampledAt)
	if len(windows) == 0 {
		return empty
	}
	id, _ := queryAgyUserStatusPort(ctx, client, port)
	if ctx.Err() != nil {
		return empty
	}
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider: agyAgent, Name: cmp.Or(id.name, "Antigravity"), Plan: id.plan,
			SampledAt: sampledAt, Windows: windows,
		},
		AccountKey: id.accountKey,
	}
}

// agyUsageCommand runs the launcher's ACP worker in dir. Dir is set before the environment is read, so a changed
// environment still carries PWD=dir.
func agyUsageCommand(ctx context.Context, launcher agyUsageLauncher, logPath, dir string) *exec.Cmd {
	var cmd *exec.Cmd
	if launcher.path != "" && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, launcher.path, "acp", "--log-file", logPath)
	} else {
		command := shellQuote(launcher.name)
		if launcher.path != "" {
			command = scriptPath(launcher.path)
		}
		cmd = loginShell(ctx, command+" acp --log-file "+scriptPath(logPath))
	}
	cmd.Dir = dir
	const configDir = "ANTIGRAVITY_CLI_CONFIG_DIR"
	dataDir := os.Getenv(configDir)
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
			cmd.Env = append(cmd.Environ(), configDir+"="+abs)
		}
	}
	if dataDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cmd
		}
		dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if env := cmd.Environ(); agyKeepsFileSignIn(env, dataDir) {
		cmd.Env = append(env, agyFileSignInEnv+"=1")
	}
	return cmd
}

// agyUsageACPCall waits for the matching ACP reply, skipping shell startup output and unrelated notifications.
func agyUsageACPCall(out *json.Encoder, lines *bufio.Scanner, id int, method string, params map[string]any) bool {
	if err := out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return false
	}
	for lines.Scan() {
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(lines.Bytes(), &reply) == nil && reply.ID == id && (reply.Result != nil || reply.Error != nil) {
			return reply.Result != nil && reply.Error == nil
		}
	}
	return false
}

// waitAgyUsagePort allows the native log to be flushed after session/list has replied.
func waitAgyUsagePort(ctx context.Context, path string) int {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if f, err := os.Open(path); err == nil {
			raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
			_ = f.Close()
			if err == nil {
				if port := agyNativeHTTPPort(raw); port != 0 {
					return port
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
	return 0
}

type agyQuotaList[T any] []T

func (l *agyQuotaList[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return errors.New("quota collection must be an array")
	}
	return json.Unmarshal(data, (*[]T)(l))
}

// parseAgyQuotaWindows reads the quota envelope from RetrieveUserQuotaSummary. The top-level bucket wins if a group
// repeats the same model and window length. An unset or epoch-zero reset is an open window, while an elapsed reset drops it.
func parseAgyQuotaWindows(payload []byte, now time.Time) []proto.UsageWindow {
	var quota struct {
		Response *struct {
			Buckets agyQuotaList[json.RawMessage] `json:"buckets"`
			Groups  agyQuotaList[struct {
				DisplayName string                        `json:"displayName"`
				Buckets     agyQuotaList[json.RawMessage] `json:"buckets"`
			}] `json:"groups"`
		} `json:"response"`
	}
	if json.Unmarshal(payload, &quota) != nil || quota.Response == nil {
		return nil
	}
	type windowKey struct {
		minutes int
		model   string
	}
	seen := map[windowKey]bool{}
	var windows []proto.UsageWindow
	add := func(buckets []json.RawMessage, group string) {
		for _, raw := range buckets {
			var bucket struct {
				ID                string   `json:"bucketId"`
				Window            any      `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         any      `json:"resetTime"`
				ModelID           string   `json:"modelId"`
				Disabled          bool     `json:"disabled"`
			}
			if json.Unmarshal(raw, &bucket) != nil || bucket.RemainingFraction == nil || bucket.Disabled {
				continue
			}
			window, _ := bucket.Window.(string)
			minutes := agyQuotaMinutes(window, bucket.ID)
			model := cleanAgyText(cmp.Or(bucket.ModelID, group), 256)
			key := windowKey{minutes, model}
			if minutes == 0 || seen[key] {
				continue
			}
			var resetsAt *time.Time
			if value, ok := bucket.ResetTime.(string); ok {
				if reset, err := time.Parse(time.RFC3339Nano, value); err == nil && reset.After(time.Unix(0, 0)) {
					if !reset.After(now) {
						continue
					}
					utc := reset.UTC()
					resetsAt = &utc
				}
			}
			seen[key] = true
			windows = append(windows, proto.UsageWindow{
				Label: proto.WindowLabel(minutes), WindowMinutes: minutes,
				UsedPercent: clampPercent((1 - *bucket.RemainingFraction) * 100), ResetsAt: resetsAt, Model: model,
			})
		}
	}
	add(quota.Response.Buckets, "")
	for _, group := range quota.Response.Groups {
		add(group.Buckets, group.DisplayName)
	}
	return liveWindows(windows, now)
}

func agyQuotaMinutes(window, bucketID string) int {
	window = strings.ToLower(strings.TrimSpace(window))
	switch window {
	case "daily":
		return 1440
	case "weekly":
		return 10080
	}
	if parts := agyQuotaDurationRE.FindStringSubmatch(window); parts != nil {
		value, err := strconv.ParseFloat(parts[1], 64)
		factors := map[string]float64{"s": 1.0 / 60, "m": 1, "h": 60, "d": 1440, "w": 10080}
		minutes := value * factors[parts[2]]
		if err == nil && minutes > 0 && minutes <= min(float64(math.MaxInt), 1<<53-1) && minutes == math.Trunc(minutes) {
			return int(minutes)
		}
	}
	id := strings.ReplaceAll(strings.ToLower(bucketID), "_", "-")
	compact := strings.ReplaceAll(id, "-", "")
	words := "-" + id + "-"
	switch {
	case strings.Contains(compact, "fivehour") || strings.Contains(words, "-5h-"):
		return 300
	case strings.Contains(compact, "weekly") || strings.Contains(words, "-week-") || strings.Contains(words, "-7d-"):
		return 10080
	default:
		return 0
	}
}

type agyUserIdentity struct {
	name       string
	plan       string
	accountKey string
}

var agyIdentityCache struct {
	mu      sync.Mutex
	at      time.Time
	checked bool
	value   agyUserIdentity
}

// enrichLegacyAgyUsage fills a legacy companion's missing account key from its email or local user status.
// It returns true when local user status supplied the key for a generic sample.
func enrichLegacyAgyUsage(a *proto.UsageAccount, accountKey *string, now time.Time) bool {
	if !isAgyUsageProvider(a.Provider) || *accountKey != "" {
		return false
	}
	if email := agyUsageEmail(a.Name); email != "" {
		*accountKey = agyAccountKey(email)
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(a.Name), "Antigravity") {
		return false
	}
	id, ok := cachedAgyUserStatus(now)
	if !ok {
		return false
	}
	if id.name != "" {
		a.Name = id.name
	}
	if a.Plan == "" && id.plan != "" {
		a.Plan = id.plan
	}
	*accountKey = id.accountKey
	return id.accountKey != ""
}

func cachedAgyUserStatus(now time.Time) (agyUserIdentity, bool) {
	agyIdentityCache.mu.Lock()
	if agyIdentityCache.checked && now.Sub(agyIdentityCache.at) < agyStatusCacheTTL {
		val := agyIdentityCache.value
		agyIdentityCache.mu.Unlock()
		return val, val.name != "" || val.accountKey != ""
	}
	agyIdentityCache.mu.Unlock()

	val, ok := agyLocalUserStatus()
	agyIdentityCache.mu.Lock()
	agyIdentityCache.at = now
	agyIdentityCache.checked = true
	if ok {
		agyIdentityCache.value = val
	} else {
		agyIdentityCache.value = agyUserIdentity{}
	}
	agyIdentityCache.mu.Unlock()
	return val, ok
}

func probeLocalAgyUserStatus() (agyUserIdentity, bool) {
	logs, _ := filepath.Glob(filepath.Join(os.TempDir(), "persona-agy-*", "native.log"))
	if len(logs) == 0 {
		return agyUserIdentity{}, false
	}
	client := agyNativeHTTPClient()
	for i := len(logs) - 1; i >= 0; i-- {
		raw, err := os.ReadFile(logs[i])
		if err != nil {
			continue
		}
		port := agyNativeHTTPPort(raw)
		if port == 0 {
			continue
		}
		if id, ok := queryAgyUserStatusPort(context.Background(), client, port); ok {
			return id, true
		}
	}
	return agyUserIdentity{}, false
}

func agyNativeHTTPPort(log []byte) int {
	m := agyNativeHTTPPortRE.FindSubmatch(log)
	if m == nil {
		return 0
	}
	port, err := strconv.Atoi(string(m[1]))
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func agyNativeHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func queryAgyUserStatusPort(ctx context.Context, client *http.Client, port int) (agyUserIdentity, bool) {
	ctx, cancel := context.WithTimeout(ctx, agyStatusTimeout)
	defer cancel()
	payload, err := readAgyNativeJSON(ctx, client, port, "GetUserStatus", `{"metadata":{}}`, 64<<10)
	if err != nil {
		return agyUserIdentity{}, false
	}
	return parseAgyUserStatusJSON(payload)
}

func readAgyNativeJSON(ctx context.Context, client *http.Client, port int, method, body string, limit int64) ([]byte, error) {
	url := "http://127.0.0.1:" + strconv.Itoa(port) + agyNativeService + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Antigravity native request failed")
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, errors.New("Antigravity native response exceeds size limit")
	}
	return payload, nil
}

func parseAgyUserStatusJSON(payload []byte) (agyUserIdentity, bool) {
	var env struct {
		UserStatus *struct {
			Email      string `json:"email"`
			Name       string `json:"name"`
			PlanStatus struct {
				PlanInfo struct {
					PlanName string `json:"planName"`
				} `json:"planInfo"`
			} `json:"planStatus"`
			UserTier struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"userTier"`
		} `json:"userStatus"`
		PlanInfo struct {
			PlanName string `json:"planName"`
		} `json:"planInfo"`
	}
	if json.Unmarshal(payload, &env) != nil || env.UserStatus == nil {
		return agyUserIdentity{}, false
	}
	us := env.UserStatus
	rawEmail := cleanAgyText(us.Email, 0)
	name := cleanAgyText(us.Email, 128)
	if name == "" {
		name = cleanAgyText(us.Name, 128)
	}
	plan := cleanAgyText(us.UserTier.Name, 128)
	if plan == "" {
		plan = cleanAgyText(us.PlanStatus.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanAgyText(env.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanAgyText(us.UserTier.ID, 128)
	}
	accountKey := agyAccountKey(rawEmail)
	if name == "" && accountKey == "" {
		return agyUserIdentity{}, false
	}
	return agyUserIdentity{name: name, plan: plan, accountKey: accountKey}, true
}

func agyAccountKey(cleanEmail string) string {
	if cleanEmail == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("agy:" + strings.ToLower(cleanEmail)))
	return hex.EncodeToString(sum[:])
}

func cleanAgyText(s string, maxBytes int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if maxBytes <= 0 || len(cleaned) <= maxBytes {
		return cleaned
	}
	n := 0
	for i := range cleaned {
		_, w := utf8.DecodeRuneInString(cleaned[i:])
		if i+w > maxBytes {
			break
		}
		n = i + w
	}
	return strings.TrimSpace(cleaned[:n])
}
