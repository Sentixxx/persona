package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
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
	Masters []routedLeaderSummary `json:"masters,omitempty"`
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
1. Level-1.5 fallback routing: ONLY when session.assigned_master is empty and masters is non-empty, choose the single best matching master id for direction_id (using each master's project_name, folders, and notes/description). Prefer a matching specific project master first; if the session does not belong to any specific project, choose the master with is_general=true when present, or "" to fall back to the main assistant. Never invent an id not in masters. If session.assigned_master is already set, echo it as direction_id.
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
		base += "\n\nAdditional user routing criteria:\n" + clip(extra, maxTriagePromptRunes)
	}
	return base
}

func classifySessionRoutingWith(
	ctx context.Context,
	m jsonModel,
	lang string,
	machine string,
	sess proto.Session,
	preAssigned string,
	masters []routedLeaderSummary,
	now time.Time,
) (SessionTriageClassification, error) {
	return classifySessionRoutingDetailed(ctx, m, lang, "", "", "", machine, sess, preAssigned, masters, now)
}

func classifySessionRoutingDetailed(
	ctx context.Context,
	m jsonModel,
	lang string,
	extraPrompt string,
	poolUsed string,
	modelUsed string,
	machine string,
	sess proto.Session,
	preAssigned string,
	masters []routedLeaderSummary,
	now time.Time,
) (SessionTriageClassification, error) {
	var in sessionRoutingTriageInput
	in.Session.MachineID = machine
	in.Session.SessionID = sess.SessionID
	in.Session.Title = clip(oneLine(agentLabel(sess)), 120)
	in.Session.Cwd = clip(oneLine(sess.Cwd), 240)
	in.Session.State = sess.FoldedState()
	if sess.Work != nil {
		in.Session.WorkLine = clip(oneLine(sess.Work.Line), 160)
	}
	in.Session.LastReply = clipMiddleRunes(turnReplyText(sess.LastText, false), 600)
	in.Session.AssignedMaster = preAssigned
	if preAssigned != "" {
		in.Session.AssignmentLevel = "level1_deterministic"
	} else {
		in.Session.AssignmentLevel = "unassigned"
		in.Masters = masters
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
		MachineID:   machine,
		SessionID:   sess.SessionID,
		DirectionID: dirID,
		Category:    category,
		Topic:       clip(oneLine(raw.Topic), 32),
		Urgency:     urgency,
		Action:      action,
		Summary:     clip(oneLine(raw.Summary), 100),
		Reason:      clip(oneLine(raw.Reason), 140),
		PoolUsed:    poolUsed,
		ModelUsed:   modelUsed,
		Source:      RouteSourceTriage,
		TurnAt:      sess.UpdatedAt.UTC(),
		At:          now.UTC(),
	}, nil
}

func (s *Service) sessionTriageMap(ctx context.Context) map[string]SessionTriageClassification {
	s.sessionRouting.triageMu.RLock()
	if s.sessionRouting.triageLoaded {
		out := maps.Clone(s.sessionRouting.triageRecords)
		s.sessionRouting.triageMu.RUnlock()
		return out
	}
	readGen := s.sessionRouting.triageGen
	s.sessionRouting.triageMu.RUnlock()

	st := s.store()
	if st == nil {
		return map[string]SessionTriageClassification{}
	}
	raw := map[string]SessionTriageClassification{}
	if _, err := st.Setting(ctx, sessionRoutingTriageKey, &raw); err != nil {
		s.logf("assistant: session routing triage read: %v", err)
		return map[string]SessionTriageClassification{}
	}
	if raw == nil {
		raw = map[string]SessionTriageClassification{}
	}
	s.sessionRouting.triageMu.Lock()
	if s.sessionRouting.triageGen == readGen {
		s.sessionRouting.triageRecords = maps.Clone(raw)
		s.sessionRouting.triageLoaded = true
	} else {
		raw = maps.Clone(s.sessionRouting.triageRecords)
	}
	s.sessionRouting.triageMu.Unlock()
	return raw
}

func (s *Service) putSessionTriageClassification(ctx context.Context, rec SessionTriageClassification) error {
	key := runtimeListID(s.canonical(rec.MachineID), rec.SessionID)
	s.sessionRouting.triageWriteMu.Lock()
	defer s.sessionRouting.triageWriteMu.Unlock()

	cur := s.sessionTriageMap(ctx)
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
	if st := s.store(); st != nil {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(writeCtx, sessionRoutingTriageKey, cur); err != nil {
			return err
		}
	}
	s.sessionRouting.triageMu.Lock()
	s.sessionRouting.triageRecords = maps.Clone(cur)
	s.sessionRouting.triageLoaded = true
	s.sessionRouting.triageGen++
	s.sessionRouting.triageMu.Unlock()
	s.snapshotStale()
	return nil
}

// resolveTriagePoolClient resolves a saved API Execution Pool (kind="api") into a direct-API
// *ai.Client using candidate failover and the purpose health circuit breaker. Returns (nil, false)
// when no healthy direct-API candidate is available, letting callers fall back to agent.triage.
func (s *Service) resolveTriagePoolClient(ctx context.Context, poolID string) (*ai.Client, string, bool) {
	poolID = strings.TrimSpace(poolID)
	if poolID == "" {
		return nil, "", false
	}
	ep, ok := s.lookupEffectivePool(ctx, poolID)
	if !ok || ep.config.Kind != proto.ExecutionPoolAPI {
		return nil, "", false
	}
	for _, cand := range poolCandidates(ep.config) {
		provider := strings.TrimSpace(cmp.Or(cand.Launcher, cand.Spec.Channel))
		if provider == "" {
			continue
		}
		if !strings.HasPrefix(provider, "launcher.") && !strings.HasPrefix(provider, "legacy.") {
			provider = launcherProvider(provider)
		}
		b := ModelBinding{
			Provider: provider,
			Model:    strings.TrimSpace(cand.Spec.Model),
			Effort:   cmp.Or(strings.TrimSpace(cand.Spec.Effort), "off"),
		}
		c, err := s.apiConfig(ctx, b)
		if err != nil || !c.Configured() || c.RunLauncher != "" {
			continue
		}
		if pause := ai.Held(c); pause != nil {
			continue
		}
		modelLabel := cmp.Or(c.Model, b.Model)
		key := purposeHealthKey{Purpose: "agent.triage", Provider: b.Provider, Model: modelLabel}
		decision, probeToken := s.purposeHealth.acquire(key)
		if decision == purposeRouteFallback {
			continue // circuit open on this candidate; try next pool candidate
		}
		return s.countedClientWithHealth("agent.triage", "session_routing_triage", b.Provider, c, key, decision == purposeRouteProbe, probeToken, false),
			cmp.Or(modelLabel, b.Provider), true
	}
	return nil, "", false
}

// sessionRoutingTriageModelWithInfo returns the triage model along with pool/model provenance labels
// for observability in routing traces.
func (s *Service) sessionRoutingTriageModelWithInfo(ctx context.Context) (jsonModel, string, string) {
	if poolID := s.sessionRoutingConfig(ctx).TriagePoolID; poolID != "" {
		if client, modelLabel, ok := s.resolveTriagePoolClient(ctx, poolID); ok {
			return client, poolID, modelLabel
		}
	}
	modelLabel := "agent.triage"
	if b, err := s.resolveModel(ctx, "agent.triage"); err == nil {
		modelLabel = strings.Trim(cmp.Or(b.Model, b.Provider), "/")
	}
	return s.purposeModelFor("agent.triage", "session_routing_triage"), "agent.triage", modelLabel
}

// sessionRoutingTriageModel returns the API Execution Pool client configured via
// SessionRoutingConfig.TriagePoolID, or falls back to the standard agent.triage purpose model.
func (s *Service) sessionRoutingTriageModel(ctx context.Context) jsonModel {
	m, _, _ := s.sessionRoutingTriageModelWithInfo(ctx)
	return m
}

// scheduleSessionRoutingTriage asynchronously runs the stateless Level-1.5 / Level-2
// classifier after a session turn completes when SessionRoutingConfig.Enabled and AutoTriage
// are both turned on. Unchanged turns (same UpdatedAt) are skipped with zero model calls.
func (s *Service) scheduleSessionRoutingTriage(machine string, sess proto.Session) {
	if machine == "" || sess.SessionID == "" || sess.Assistant {
		return
	}
	ctx := s.runCtx()
	cfg := s.sessionRoutingConfig(ctx)
	if !cfg.Enabled || !cfg.AutoTriage {
		return
	}
	if s.excludedByContextDirFilter(ctx, machine, sess) {
		return
	}
	canon := s.canonical(machine)
	k := [2]string{canon, sess.SessionID}

	if existing, ok := s.sessionTriageMap(ctx)[runtimeListID(canon, sess.SessionID)]; ok && !sess.UpdatedAt.IsZero() && existing.TurnAt.Equal(sess.UpdatedAt.UTC()) {
		return
	}
	s.sessionRouting.triageMu.Lock()
	if s.sessionRouting.triaging == nil {
		s.sessionRouting.triaging = map[[2]string]bool{}
	}
	if s.sessionRouting.triaging[k] {
		s.sessionRouting.triageMu.Unlock()
		return
	}
	s.sessionRouting.triaging[k] = true
	s.sessionRouting.triageMu.Unlock()

	go func() {
		defer func() {
			s.sessionRouting.triageMu.Lock()
			delete(s.sessionRouting.triaging, k)
			s.sessionRouting.triageMu.Unlock()
		}()
		tctx, cancel := context.WithTimeout(ctx, sessionRoutingTriageTimeout)
		defer cancel()
		snap := s.newSessionRoutingSnapshot(tctx)
		res := s.resolveSessionRouteWith(tctx, snap, canon, "", "", sess)
		if res.Source == RouteSourceExempt || res.Source == RouteSourceOwnerStandalone {
			return
		}
		preAssigned := res.DirectionID
		if res.Source == RouteSourceTriage {
			preAssigned = "" // allow fresh Level-1.5 reclassification on new turn
		}
		lang := answerLanguage(string(i18n.Resolve(s.hello(tctx).Locale)))
		model, poolUsed, modelUsed := s.sessionRoutingTriageModelWithInfo(tctx)
		rec, err := classifySessionRoutingDetailed(tctx, model, lang, snap.cfg.TriagePrompt, poolUsed, modelUsed, canon, sess, preAssigned, s.activeRoutedLeaders(tctx), time.Now())
		if err != nil {
			s.logf("session routing triage %s/%s: %v", canon, short(sess.SessionID), err)
			return
		}
		if err := s.putSessionTriageClassification(tctx, rec); err != nil {
			s.logf("session routing triage save %s/%s: %v", canon, short(sess.SessionID), err)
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

func (s *Service) runSessionRoutingTriagePass(ctx context.Context, dryRun bool, filterMachine, filterSession string, limit int) (sessionRoutingTriagePassResult, error) {
	if limit <= 0 || limit > sessionRoutingTriageMaxBatch {
		limit = sessionRoutingTriageMaxBatch
	}
	snap := s.newSessionRoutingSnapshot(ctx)
	masters := s.activeRoutedLeaders(ctx)
	lang := answerLanguage(string(i18n.Resolve(s.hello(ctx).Locale)))
	model, poolUsed, modelUsed := s.sessionRoutingTriageModelWithInfo(ctx)
	existing := s.sessionTriageMap(ctx)

	filterMachine = strings.TrimSpace(filterMachine)
	if filterMachine != "" {
		filterMachine = s.canonical(filterMachine)
	}
	filterSession = strings.TrimSpace(filterSession)

	out := sessionRoutingTriagePassResult{
		DryRun: dryRun,
		Items:  []SessionTriageClassification{},
	}
	devices := s.devices(ctx)
	if filterMachine != "" {
		devices = slices.DeleteFunc(slices.Clone(devices), func(m Device) bool { return s.canonical(m.ID) != filterMachine })
	}
	for _, m := range s.sessionRoutingInventory(ctx, snap, devices) {
		for _, c := range m.sessions {
			if len(out.Items) >= limit {
				return out, nil
			}
			if c.Assistant || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			if filterSession != "" && c.SessionID != filterSession {
				continue
			}
			if s.excludedByContextDirFilterOn(ctx, m.ID, m.Home, m.HomeReal, c) {
				continue
			}
			res := s.resolveSessionRouteWith(ctx, snap, m.ID, m.Home, m.HomeReal, c)
			if res.Source == RouteSourceExempt || res.Source == RouteSourceOwnerStandalone {
				continue
			}
			key := runtimeListID(s.canonical(m.ID), c.SessionID)
			if prev, ok := existing[key]; ok && !c.UpdatedAt.IsZero() && prev.TurnAt.Equal(c.UpdatedAt.UTC()) && filterSession == "" {
				out.Cached++
				out.Items = append(out.Items, prev)
				continue
			}
			preAssigned := res.DirectionID
			if res.Source == RouteSourceTriage {
				preAssigned = ""
			}
			out.Evaluated++
			tctx, cancel := context.WithTimeout(ctx, sessionRoutingTriageTimeout)
			rec, err := classifySessionRoutingDetailed(tctx, model, lang, snap.cfg.TriagePrompt, poolUsed, modelUsed, s.canonical(m.ID), c, preAssigned, masters, time.Now())
			cancel()
			if err != nil {
				out.Failed++
				s.logf("session routing triage pass %s/%s: %v", m.ID, short(c.SessionID), err)
				continue
			}
			if !dryRun {
				_ = s.putSessionTriageClassification(ctx, rec)
			}
			out.Items = append(out.Items, rec)
		}
	}
	return out, nil
}
