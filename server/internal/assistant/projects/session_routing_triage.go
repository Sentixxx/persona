package projects

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Stateless Level-1.5 (unmatched session -> Project Master) and Level-2 (project-internal
// secondary category/topic/urgency/action) classifier backed by the fast agent.triage model.
//
// Replacing separate stateful "sub-assistant" and "sub-master" conversational agents with a
// single stateless, turn-cached JSON classifier eliminates multi-hop latency, context drift,
// and telephone-game distortion while still handling ambiguous sessions (e.g. bare $HOME)
// and secondary classification inside each Project Master's scope.

const (
	sessionRoutingTriageTimeout  = 8 * time.Second
	sessionRoutingTriageMaxBatch = 20

	TriageCategoryFeature  = "feature"
	TriageCategoryBugfix   = "bugfix"
	TriageCategoryReviewCI = "review_ci"
	TriageCategoryOps      = "ops"
	TriageCategoryResearch = "research"
	TriageCategoryQuestion = "question"
	TriageCategoryNoise    = "noise"

	TriageUrgencyHigh   = "high"
	TriageUrgencyNormal = "normal"
	TriageUrgencyLow    = "low"

	TriageActionNotifyMaster = "notify_master"
	TriageActionSilent       = "silent"
	TriageActionEscalateMain = "escalate_main"
)

var (
	validTriageCategories = []string{
		TriageCategoryFeature,
		TriageCategoryBugfix,
		TriageCategoryReviewCI,
		TriageCategoryOps,
		TriageCategoryResearch,
		TriageCategoryQuestion,
		TriageCategoryNoise,
	}
	validTriageUrgencies = []string{TriageUrgencyHigh, TriageUrgencyNormal, TriageUrgencyLow}
	validTriageActions   = []string{TriageActionNotifyMaster, TriageActionSilent, TriageActionEscalateMain}
)

type sessionRoutingTriageInput struct {
	Session struct {
		MachineID       string `json:"machine_id"`
		SessionID       string `json:"session_id"`
		Title           string `json:"title"`
		Cwd             string `json:"cwd,omitempty"`
		State           string `json:"state"`
		WorkLine        string `json:"work_line,omitempty"`
		LastReply       string `json:"last_reply,omitempty"`
		AssignedMaster  string `json:"assigned_master,omitempty"`
		AssignmentLevel string `json:"assignment_level"`
	} `json:"session"`
	Masters []sessionTriageMaster `json:"masters,omitempty"`
}

// sessionTriageMaster is one candidate master as the triage model sees it. Its
// folder ownership is decided here, not by the model: FolderMatch says whether
// one of the master's folders scoped to the session's machine contains the
// session's cwd, and folders on other machines are left out entirely.
type sessionTriageMaster struct {
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	ProjectName             string   `json:"project_name,omitempty"`
	Notes                   string   `json:"notes,omitempty"`
	FoldersOnSessionMachine []string `json:"folders_on_session_machine,omitempty"`
	FolderMatch             bool     `json:"folder_match"`
	IsGeneral               bool     `json:"is_general,omitempty"`
}

// triageFolderMatcher reports whether a folder applies to the session's machine
// and, if so, whether it contains the session's cwd.
type triageFolderMatcher func(RoutingFolder) (applies, matched bool)

// triageMasters builds the model's candidate list with deterministic folder matches.
// A nil matcher treats every folder as belonging to another machine.
func triageMasters(masters []routedLeaderSummary, match triageFolderMatcher) []sessionTriageMaster {
	out := make([]sessionTriageMaster, 0, len(masters))
	for _, ms := range masters {
		if ms.Ended || ms.ID == "" {
			continue
		}
		item := sessionTriageMaster{ID: ms.ID, Name: ms.Name, ProjectName: ms.ProjectName, Notes: ms.Notes, IsGeneral: ms.IsGeneral}
		scopes := ms.FolderScopes
		if len(scopes) == 0 {
			for _, pattern := range ms.Folders {
				scopes = append(scopes, RoutingFolder{MachineID: sessionRouteMachineAll, Pattern: pattern})
			}
		}
		for _, f := range scopes {
			if match == nil {
				break
			}
			applies, matched := match(f)
			if !applies {
				continue
			}
			if !slices.Contains(item.FoldersOnSessionMachine, f.Pattern) {
				item.FoldersOnSessionMachine = append(item.FoldersOnSessionMachine, f.Pattern)
			}
			item.FolderMatch = item.FolderMatch || matched
		}
		out = append(out, item)
	}
	return out
}

// triageFolderMatcherFor matches folders on the session's canonical machine only.
func (c *Component) triageFolderMatcherFor(ctx context.Context, canon, hintHome, hintHomeReal, cwd string) triageFolderMatcher {
	cwd = strings.TrimSpace(cwd)
	var home, homeReal string
	resolved := false
	return func(f RoutingFolder) (bool, bool) {
		if f.MachineID != sessionRouteMachineAll && c.host.Canonical(f.MachineID) != canon {
			return false, false
		}
		if cwd == "" || strings.TrimSpace(f.Pattern) == "" {
			return true, false
		}
		if !resolved {
			home, homeReal = c.resolveMachineHomes(ctx, canon, hintHome, hintHomeReal)
			resolved = true
		}
		return true, proto.DirPatternMatchedOn(cwd, home, homeReal, []string{f.Pattern}) != ""
	}
}

// triageRouteContext fingerprints what a triage routing verdict depended on. A
// cached verdict is reused only while the session's machine and cwd are unchanged.
// It is printable JSON ("v2" plus the quoted machine and cwd): the verdict is kept
// in a jsonb setting, which refuses U+0000, and the settings writer strips NULs, so
// the former "v1\x00machine\x00cwd" never matched its stored copy. A v1 value (with
// or without its NULs) no longer matches, so such a session is judged once more.
func triageRouteContext(machine, cwd string) string {
	raw, _ := json.Marshal([]string{"v2", strings.TrimSpace(machine), strings.TrimSpace(cwd)})
	return string(raw)
}

// triagePreAssigned returns the master a new triage call must echo instead of
// choosing one again. A session that is already routed (deterministically, by a
// suggested project, or by a still-valid cached triage verdict for a specific
// project master) is never handed back to the model for a routing decision.
func triagePreAssigned(res SessionRouteResolution, canon string, sess proto.Session) string {
	if res.Source != RouteSourceTriage {
		return res.DirectionID
	}
	cls := res.Classification
	if cls == nil || res.IsGeneralMaster || cls.DirectionID != res.DirectionID ||
		cls.RouteContext == "" || cls.RouteContext != triageRouteContext(canon, sess.Cwd) {
		return "" // fresh Level-1.5 decision: no verdict yet, a fallback, or the context changed
	}
	return res.DirectionID
}

type sessionRoutingTriageModelOutput struct {
	DirectionID string `json:"direction_id"`
	Category    string `json:"category"`
	Topic       string `json:"topic"`
	Urgency     string `json:"urgency"`
	Action      string `json:"action"`
	Summary     string `json:"summary"`
	Reason      string `json:"reason"`
}

func sessionRoutingTriageSystemPrompt(lang, extraRules string) string {
	if strings.TrimSpace(lang) == "" {
		lang = "English"
	}
	base := `You are a stateless session triage router for Persona. Classify a single coding-agent session into JSON with no extra text.

Responsibilities:
1. Level-1.5 fallback routing: ONLY when session.assigned_master is empty and masters is non-empty, choose the single best matching master id for direction_id (using each master's project_name, folder_match, and notes). Prefer a matching specific project master first; if the session does not belong to any specific project, choose the master with is_general=true when present, or "" to fall back to the main assistant. Never invent an id not in masters. If session.assigned_master is already set, echo it as direction_id.
   - folder_match is the only evidence of folder ownership. It was computed for the session's own machine: true means one of that master's folders on this machine contains session.cwd. If folder_match is false, never claim the session is in that master's folder, even when a path looks similar; folders_on_session_machine is context only, and folders on other machines are deliberately omitted. Never infer folder ownership across machines.
   - session.machine_id is an opaque machine identifier. Never infer a project, owner, or folder from words or substrings inside it.
2. Level-2 secondary classification:
   - category: one of "feature", "bugfix", "review_ci", "ops", "research", "question", "noise".
   - topic: concise sub-topic tag inside the project (max 32 chars, e.g. "sidebar-ui", "ci-flaky", "pr-review").
   - urgency: one of "high", "normal", "low".
   - action:
       * "escalate_main" ONLY if it requires the owner / main assistant directly (cross-project conflict, external/production release approval, irreversible risk, or user preference decision).
       * "notify_master" if the Project Master should review, supervise, or unblock it.
       * "silent" for routine progress, idle chatter, or noise.
   - summary: one concise sentence in ` + lang + ` (max 100 chars).
   - reason: one concise sentence in ` + lang + ` (max 140 chars) explaining WHY you picked this direction_id, category, and action so the user can audit the judgment.

Return strict JSON: {"direction_id":"","category":"","topic":"","urgency":"","action":"","summary":"","reason":""}`
	if extra := strings.TrimSpace(extraRules); extra != "" {
		base += "\n\nAdditional user routing criteria:\n" + textfmt.Clip(extra, maxTriagePromptRunes)
	}
	return base
}

func classifySessionRoutingWith(
	ctx context.Context,
	m JSONModel,
	lang string,
	machine string,
	sess proto.Session,
	preAssigned string,
	masters []routedLeaderSummary,
	now time.Time,
) (SessionTriageClassification, error) {
	return classifySessionRoutingDetailed(ctx, m, lang, "", "", "", machine, sess, preAssigned, masters, nil, now)
}

func classifySessionRoutingDetailed(
	ctx context.Context,
	m JSONModel,
	lang string,
	extraPrompt string,
	poolUsed string,
	modelUsed string,
	machine string,
	sess proto.Session,
	preAssigned string,
	masters []routedLeaderSummary,
	folders triageFolderMatcher,
	now time.Time,
) (SessionTriageClassification, error) {
	var in sessionRoutingTriageInput
	in.Session.MachineID = machine
	in.Session.SessionID = sess.SessionID
	in.Session.Title = textfmt.Clip(textfmt.OneLine(textfmt.AgentLabel(sess)), 120)
	in.Session.Cwd = textfmt.Clip(textfmt.OneLine(sess.Cwd), 240)
	in.Session.State = sess.FoldedState()
	if sess.Work != nil {
		in.Session.WorkLine = textfmt.Clip(textfmt.OneLine(sess.Work.Line), 160)
	}
	in.Session.LastReply = clipMiddleRunes(turnReplyText(sess.LastText, false), 600)
	in.Session.AssignedMaster = preAssigned
	if preAssigned != "" {
		in.Session.AssignmentLevel = "level1_deterministic"
	} else {
		in.Session.AssignmentLevel = "unassigned"
		in.Masters = triageMasters(masters, folders)
	}
	payload, _ := json.Marshal(in)
	var raw sessionRoutingTriageModelOutput
	if err := m.JSON(ctx, sessionRoutingTriageSystemPrompt(lang, extraPrompt), string(payload), &raw); err != nil {
		return SessionTriageClassification{}, err
	}

	validMasters := make(map[string]bool, len(masters))
	for _, ms := range masters {
		if !ms.Ended && ms.ID != "" {
			validMasters[ms.ID] = true
		}
	}
	dirID := preAssigned
	if dirID == "" {
		cand := strings.TrimSpace(raw.DirectionID)
		if validMasters[cand] {
			dirID = cand
		}
	}

	category := strings.ToLower(strings.TrimSpace(raw.Category))
	if !slices.Contains(validTriageCategories, category) {
		category = TriageCategoryFeature
	}
	urgency := strings.ToLower(strings.TrimSpace(raw.Urgency))
	if !slices.Contains(validTriageUrgencies, urgency) {
		urgency = TriageUrgencyNormal
	}
	action := strings.ToLower(strings.TrimSpace(raw.Action))
	if !slices.Contains(validTriageActions, action) {
		if category == TriageCategoryNoise {
			action = TriageActionSilent
		} else {
			action = TriageActionNotifyMaster
		}
	}

	return SessionTriageClassification{
		MachineID:    machine,
		SessionID:    sess.SessionID,
		DirectionID:  dirID,
		Category:     category,
		Topic:        textfmt.Clip(textfmt.OneLine(raw.Topic), 32),
		Urgency:      urgency,
		Action:       action,
		Summary:      textfmt.Clip(textfmt.OneLine(raw.Summary), 100),
		Reason:       textfmt.Clip(textfmt.OneLine(raw.Reason), 140),
		PoolUsed:     poolUsed,
		ModelUsed:    modelUsed,
		Source:       RouteSourceTriage,
		TurnAt:       sess.UpdatedAt.UTC(),
		At:           now.UTC(),
		RouteContext: triageRouteContext(machine, sess.Cwd),
	}, nil
}

func (c *Component) sessionTriageMap(ctx context.Context) map[string]SessionTriageClassification {
	c.routing.triageMu.RLock()
	if c.routing.triageLoaded {
		out := maps.Clone(c.routing.triageRecords)
		c.routing.triageMu.RUnlock()
		return out
	}
	readGen := c.routing.triageGen
	c.routing.triageMu.RUnlock()

	st := c.host.Store()
	if st == nil {
		return map[string]SessionTriageClassification{}
	}
	raw := map[string]SessionTriageClassification{}
	if _, err := st.Setting(ctx, sessionRoutingTriageKey, &raw); err != nil {
		c.host.Logf("assistant: session routing triage read: %v", err)
		return map[string]SessionTriageClassification{}
	}
	if raw == nil {
		raw = map[string]SessionTriageClassification{}
	}
	c.routing.triageMu.Lock()
	if c.routing.triageGen == readGen {
		c.routing.triageRecords = maps.Clone(raw)
		c.routing.triageLoaded = true
	} else {
		raw = maps.Clone(c.routing.triageRecords)
	}
	c.routing.triageMu.Unlock()
	return raw
}

func (c *Component) putSessionTriageClassification(ctx context.Context, rec SessionTriageClassification) error {
	key := runtimeListID(c.host.Canonical(rec.MachineID), rec.SessionID)
	c.routing.triageWriteMu.Lock()
	defer c.routing.triageWriteMu.Unlock()

	cur := c.sessionTriageMap(ctx)
	cur[key] = rec
	if len(cur) > maxTriageCacheEntries {
		type kv struct {
			k  string
			at time.Time
		}
		all := make([]kv, 0, len(cur))
		for k, v := range cur {
			all = append(all, kv{k: k, at: v.At})
		}
		slices.SortFunc(all, func(a, b kv) int {
			return b.at.Compare(a.at)
		})
		trimmed := make(map[string]SessionTriageClassification, maxTriageCacheEntries)
		for _, item := range all[:maxTriageCacheEntries] {
			trimmed[item.k] = cur[item.k]
		}
		cur = trimmed
	}
	if st := c.host.Store(); st != nil {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(writeCtx, sessionRoutingTriageKey, cur); err != nil {
			return err
		}
	}
	c.routing.triageMu.Lock()
	c.routing.triageRecords = maps.Clone(cur)
	c.routing.triageLoaded = true
	c.routing.triageGen++
	c.routing.triageMu.Unlock()
	c.host.SnapshotStale()
	return nil
}

// resolveTriagePoolClient resolves a saved API Execution Pool (kind="api") into a direct-API
// *ai.Client using candidate failover and the purpose health circuit breaker. Returns (nil, false)
// when no healthy direct-API candidate is available, letting callers fall back to agent.triage.
func (c *Component) resolveTriagePoolClient(ctx context.Context, poolID string) (*ai.Client, string, bool) {
	client, _, label, ok := c.host.APIPoolClient(ctx, poolID, "agent.triage", "session_routing_triage")
	return client, label, ok
}

// sessionRoutingTriageModelWithInfo returns the triage model along with pool/model provenance labels
// for observability in routing traces.
func (c *Component) sessionRoutingTriageModelWithInfo(ctx context.Context) (JSONModel, string, string) {
	if poolID := c.sessionRoutingConfig(ctx).TriagePoolID; poolID != "" {
		if client, modelLabel, ok := c.resolveTriagePoolClient(ctx, poolID); ok {
			return client, poolID, modelLabel
		}
	}
	modelLabel := "agent.triage"
	if b, err := c.host.ResolveModel(ctx, "agent.triage"); err == nil {
		modelLabel = strings.Trim(cmp.Or(b.Model, b.Provider), "/")
	}
	return c.host.PurposeModelFor("agent.triage", "session_routing_triage"), "agent.triage", modelLabel
}

// sessionRoutingTriageModel returns the API Execution Pool client configured via
// SessionRoutingConfig.TriagePoolID, or falls back to the standard agent.triage purpose model.
func (c *Component) sessionRoutingTriageModel(ctx context.Context) JSONModel {
	m, _, _ := c.sessionRoutingTriageModelWithInfo(ctx)
	return m
}

// scheduleSessionRoutingTriage asynchronously runs the stateless Level-1.5 / Level-2
// classifier after a session turn completes when SessionRoutingConfig.Enabled and AutoTriage
// are both turned on. Unchanged turns (same UpdatedAt) are skipped with zero model calls.
func (c *Component) scheduleSessionRoutingTriage(machine string, sess proto.Session) {
	if machine == "" || sess.SessionID == "" || sess.Assistant {
		return
	}
	ctx := c.host.RunCtx()
	cfg := c.sessionRoutingConfig(ctx)
	if !cfg.Enabled || !cfg.AutoTriage {
		return
	}
	if c.host.ExcludedByContextDirFilter(ctx, machine, sess) {
		return
	}
	canon := c.host.Canonical(machine)
	k := [2]string{canon, sess.SessionID}

	if existing, ok := c.sessionTriageMap(ctx)[runtimeListID(canon, sess.SessionID)]; ok && !sess.UpdatedAt.IsZero() && existing.TurnAt.Equal(sess.UpdatedAt.UTC()) {
		return
	}
	c.routing.triageMu.Lock()
	if c.routing.triaging == nil {
		c.routing.triaging = map[[2]string]bool{}
	}
	if c.routing.triaging[k] {
		c.routing.triageMu.Unlock()
		return
	}
	c.routing.triaging[k] = true
	c.routing.triageMu.Unlock()

	go func() {
		defer func() {
			c.routing.triageMu.Lock()
			delete(c.routing.triaging, k)
			c.routing.triageMu.Unlock()
		}()
		tctx, cancel := context.WithTimeout(ctx, sessionRoutingTriageTimeout)
		defer cancel()
		snap := c.newSessionRoutingSnapshot(tctx)
		res := c.resolveSessionRouteWith(tctx, snap, canon, "", "", sess)
		if res.Source == RouteSourceExempt || res.Source == RouteSourceOwnerStandalone {
			return
		}
		preAssigned := triagePreAssigned(res, canon, sess)
		lang := answerLanguage(string(i18n.Resolve(c.host.Hello(tctx).Locale)))
		model, poolUsed, modelUsed := c.sessionRoutingTriageModelWithInfo(tctx)
		folders := c.triageFolderMatcherFor(tctx, canon, "", "", sess.Cwd)
		rec, err := classifySessionRoutingDetailed(tctx, model, lang, snap.cfg.TriagePrompt, poolUsed, modelUsed, canon, sess, preAssigned, c.activeRoutedLeaders(tctx), folders, time.Now())
		if err != nil {
			c.host.Logf("session routing triage %s/%s: %v", canon, textfmt.Short(sess.SessionID), err)
			return
		}
		if err := c.putSessionTriageClassification(tctx, rec); err != nil {
			c.host.Logf("session routing triage save %s/%s: %v", canon, textfmt.Short(sess.SessionID), err)
		}
	}()
}

type sessionRoutingTriagePassResult struct {
	DryRun    bool                          `json:"dry_run"`
	Evaluated int                           `json:"evaluated"`
	Cached    int                           `json:"cached"`
	Failed    int                           `json:"failed"`
	Items     []SessionTriageClassification `json:"items"`
}

func (c *Component) runSessionRoutingTriagePass(ctx context.Context, dryRun bool, filterMachine, filterSession string, limit int) (sessionRoutingTriagePassResult, error) {
	if limit <= 0 || limit > sessionRoutingTriageMaxBatch {
		limit = sessionRoutingTriageMaxBatch
	}
	snap := c.newSessionRoutingSnapshot(ctx)
	masters := c.activeRoutedLeaders(ctx)
	lang := answerLanguage(string(i18n.Resolve(c.host.Hello(ctx).Locale)))
	model, poolUsed, modelUsed := c.sessionRoutingTriageModelWithInfo(ctx)
	existing := c.sessionTriageMap(ctx)

	filterMachine = strings.TrimSpace(filterMachine)
	if filterMachine != "" {
		filterMachine = c.host.Canonical(filterMachine)
	}
	filterSession = strings.TrimSpace(filterSession)

	out := sessionRoutingTriagePassResult{
		DryRun: dryRun,
		Items:  []SessionTriageClassification{},
	}
	devices := c.host.Devices(ctx)
	if filterMachine != "" {
		devices = slices.DeleteFunc(slices.Clone(devices), func(m assistantwire.Device) bool { return c.host.Canonical(m.ID) != filterMachine })
	}
	for _, m := range c.sessionRoutingInventory(ctx, snap, devices) {
		for _, sess := range m.sessions {
			if len(out.Items) >= limit {
				return out, nil
			}
			if sess.Assistant || sess.HiddenByDirectory() || sess.FoldedUnder() != "" || sess.IsSubagent || sess.IsCodexSubagent() {
				continue
			}
			if filterSession != "" && sess.SessionID != filterSession {
				continue
			}
			if c.host.ExcludedByContextDirFilterOn(ctx, m.device.ID, m.device.Home, m.device.HomeReal, sess) {
				continue
			}
			res := c.resolveSessionRouteWith(ctx, snap, m.device.ID, m.device.Home, m.device.HomeReal, sess)
			if res.Source == RouteSourceExempt || res.Source == RouteSourceOwnerStandalone {
				continue
			}
			key := runtimeListID(c.host.Canonical(m.device.ID), sess.SessionID)
			if prev, ok := existing[key]; ok && !sess.UpdatedAt.IsZero() && prev.TurnAt.Equal(sess.UpdatedAt.UTC()) && filterSession == "" {
				out.Cached++
				out.Items = append(out.Items, prev)
				continue
			}
			canon := c.host.Canonical(m.device.ID)
			preAssigned := triagePreAssigned(res, canon, sess)
			out.Evaluated++
			tctx, cancel := context.WithTimeout(ctx, sessionRoutingTriageTimeout)
			folders := c.triageFolderMatcherFor(tctx, canon, m.device.Home, m.device.HomeReal, sess.Cwd)
			rec, err := classifySessionRoutingDetailed(tctx, model, lang, snap.cfg.TriagePrompt, poolUsed, modelUsed, canon, sess, preAssigned, masters, folders, time.Now())
			cancel()
			if err != nil {
				out.Failed++
				c.host.Logf("session routing triage pass %s/%s: %v", m.device.ID, textfmt.Short(sess.SessionID), err)
				continue
			}
			if !dryRun {
				_ = c.putSessionTriageClassification(ctx, rec)
			}
			out.Items = append(out.Items, rec)
		}
	}
	return out, nil
}
