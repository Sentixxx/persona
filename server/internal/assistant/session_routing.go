package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hierarchical session routing and Project Master (Direction Lead) isolation.
//
// Upstream Persona already provides Direction Leads (assistant.leaders / directions.go)
// as project-scoped supervisors that escalate owner decisions to the main conversation
// (supervise_leader.go, ask_route.go). This file adds the missing middle-layer routing
// and stateless classification glue so standalone coding sessions automatically route
// to their Project Master without introducing stateful intermediate classifier agents:
//
//   1. Level-1 Deterministic Router (0ms, 0 tokens):
//        exempt (assistant/main/leader/bg) -> active supervised Todo -> explicit owner
//        filing (assistant.direction_sessions) -> leader-spawned origin ->
//        directory pattern rules (proto.DirPatternMatchedOn) -> optional KB project fallback.
//   2. Level-1.5 & Level-2 Stateless Triage (session_routing_triage.go):
//        fast stateless agent.triage model for unmapped sessions (e.g. bare $HOME) and
//        project-internal secondary tagging (category, topic, urgency, action, summary),
//        cached per (machine, session, turn_at).
//   3. Project Master isolation:
//        Direction Leads see only their routed agents in live snapshots; Main hides
//        routine Master-owned agents behind a compact per-Master rollup while keeping
//        explicit escalations visible; standalone cards/replies/tree-errors route to
//        the owning Project Master first.

const (
	sessionRoutingKey        = "assistant.session_routing"
	sessionRoutingTriageKey  = "assistant.session_routing_triage"
	sessionRoutingRoute      = "/api/v1/assistant/routing"
	sessionRoutingSessRoute  = "/api/v1/assistant/routing/sessions"
	sessionRoutingTriagePath = "/api/v1/assistant/routing/triage"

	sessionRouteMachineAll = "*"
	maxSessionRouteRules   = 200
	maxTriageCacheEntries  = 500

	RouteSourceExempt          = "exempt"
	RouteSourceTodo            = "todo"
	RouteSourceTodoMain        = "todo_main"
	RouteSourceOwnerFiling     = "owner_filing"
	RouteSourceOwnerStandalone = "owner_standalone"
	RouteSourceLeaderSpawned   = "leader_spawned"
	RouteSourceRule            = "rule"
	RouteSourceRuleMain        = "rule_main"
	RouteSourceKBProject       = "kb_project"
	RouteSourceTriage          = "triage"
	RouteSourceMain            = "main"
)

// SessionRouteRule maps a machine + directory/glob pattern to a Project Master
// (Direction Lead conversation ID, or "" to pin explicitly to the main conversation)
// and an optional default Node Execution Pool for tasks/workers in that project.
type SessionRouteRule struct {
	ID          string `json:"id,omitempty"`
	MachineID   string `json:"machine_id"`
	Pattern     string `json:"pattern"`
	DirectionID string `json:"direction_id"`
	PoolID      string `json:"pool_id,omitempty"`
	Enabled     bool   `json:"enabled"`
	Priority    int    `json:"priority,omitempty"`
}

// SessionRoutingConfig is persisted under assistant.session_routing.
// Enabled defaults to false so fresh installs and existing tests keep identical behavior.
// TriagePoolID optionally binds stateless L1.5/L2 triage to a saved API Execution Pool
// (kind="api"); when empty or unavailable it falls back to purpose agent.triage.
type SessionRoutingConfig struct {
	Enabled            bool               `json:"enabled"`
	HideRoutedFromMain bool               `json:"hide_routed_from_main"`
	AutoTriage         bool               `json:"auto_triage"`
	KBProjectFallback  bool               `json:"kb_project_fallback"`
	TriagePoolID       string             `json:"triage_pool_id,omitempty"`
	Rules              []SessionRouteRule `json:"rules"`
}

// SessionTriageClassification stores the stateless Level-1.5 / Level-2 triage verdict
// for one session turn.
type SessionTriageClassification struct {
	MachineID   string    `json:"machine_id"`
	SessionID   string    `json:"session_id"`
	DirectionID string    `json:"direction_id,omitempty"`
	Category    string    `json:"category"`
	Topic       string    `json:"topic,omitempty"`
	Urgency     string    `json:"urgency"`
	Action      string    `json:"action"`
	Summary     string    `json:"summary,omitempty"`
	Source      string    `json:"source"`
	TurnAt      time.Time `json:"turn_at"`
	At          time.Time `json:"at"`
}

// SessionRouteResolution is the resolved Project Master ownership, default Node Execution Pool,
// and Level-2 metadata for one session.
type SessionRouteResolution struct {
	DirectionID    string                       `json:"direction_id"`
	DirectionName  string                       `json:"direction_name,omitempty"`
	DefaultPool    string                       `json:"default_pool,omitempty"`
	Source         string                       `json:"source"`
	MatchedPattern string                       `json:"matched_pattern,omitempty"`
	Classification *SessionTriageClassification `json:"classification,omitempty"`
}

// routedPoolSummary describes one saved Execution Pool (api or node) selectable in routing settings.
type routedPoolSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// routedLeaderSummary describes one active Direction Lead (Project Master) for UI/API
// selection and stateless triage prompts.
type routedLeaderSummary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	Notes   string `json:"notes,omitempty"`
	Ended   bool   `json:"ended,omitempty"`
}

type sessionRoutingBook struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	loaded  bool
	gen     uint64
	stored  SessionRoutingConfig

	triageWriteMu sync.Mutex
	triageMu      sync.RWMutex
	triageLoaded  bool
	triageGen     uint64
	triageRecords map[string]SessionTriageClassification // by runtimeListID(machine, session)
	triaging      map[[2]string]bool
}

func cloneSessionRoutingConfig(cfg SessionRoutingConfig) SessionRoutingConfig {
	out := cfg
	if len(cfg.Rules) > 0 {
		out.Rules = append([]SessionRouteRule(nil), cfg.Rules...)
	} else {
		out.Rules = []SessionRouteRule{}
	}
	return out
}

func (s *Service) invalidateSessionRouting() {
	if s.store() == nil {
		return
	}
	s.sessionRouting.mu.Lock()
	s.sessionRouting.loaded = false
	s.sessionRouting.gen++
	s.sessionRouting.mu.Unlock()

	s.sessionRouting.triageMu.Lock()
	s.sessionRouting.triageLoaded = false
	s.sessionRouting.triageGen++
	s.sessionRouting.triageMu.Unlock()
}

// sessionRoutingConfig reads the persisted routing policy, caching it in memory.
// Missing settings or read errors fail closed to Enabled=false (no routing change).
func (s *Service) sessionRoutingConfig(ctx context.Context) SessionRoutingConfig {
	s.sessionRouting.mu.RLock()
	if s.sessionRouting.loaded {
		out := cloneSessionRoutingConfig(s.sessionRouting.stored)
		s.sessionRouting.mu.RUnlock()
		return out
	}
	readGen := s.sessionRouting.gen
	s.sessionRouting.mu.RUnlock()

	st := s.store()
	if st == nil {
		return SessionRoutingConfig{Rules: []SessionRouteRule{}}
	}
	var raw SessionRoutingConfig
	found, err := st.Setting(ctx, sessionRoutingKey, &raw)
	if err != nil {
		s.logf("assistant: session routing read: %v", err)
		return SessionRoutingConfig{Rules: []SessionRouteRule{}}
	}
	if !found || raw.Rules == nil {
		raw.Rules = []SessionRouteRule{}
	}
	s.sessionRouting.mu.Lock()
	if s.sessionRouting.gen == readGen {
		s.sessionRouting.stored = cloneSessionRoutingConfig(raw)
		s.sessionRouting.loaded = true
	} else {
		raw = cloneSessionRoutingConfig(s.sessionRouting.stored)
	}
	s.sessionRouting.mu.Unlock()
	return cloneSessionRoutingConfig(raw)
}

func cleanSessionRoutingConfig(in SessionRoutingConfig) (SessionRoutingConfig, error) {
	if len(in.Rules) > maxSessionRouteRules {
		return SessionRoutingConfig{}, fmt.Errorf("at most %d routing rules are allowed", maxSessionRouteRules)
	}
	triagePool := strings.TrimSpace(in.TriagePoolID)
	if triagePool != "" && !validPoolID(triagePool) {
		return SessionRoutingConfig{}, fmt.Errorf("invalid triage_pool_id %q", in.TriagePoolID)
	}
	rules := make([]SessionRouteRule, 0, len(in.Rules))
	seen := make(map[[2]string]bool, len(in.Rules))
	for i, r := range in.Rules {
		machine := strings.TrimSpace(r.MachineID)
		if machine == "" {
			machine = sessionRouteMachineAll
		}
		if strings.ContainsAny(machine, " \t\r\n") {
			return SessionRoutingConfig{}, fmt.Errorf("invalid machine_id %q", r.MachineID)
		}
		pattern, ok := proto.CleanDirPattern(r.Pattern)
		if !ok || !proto.ValidDirPattern(pattern) {
			return SessionRoutingConfig{}, fmt.Errorf("invalid pattern %q: use a path or glob starting with / or ~/, or a folder name glob starting with *", r.Pattern)
		}
		dirID := strings.TrimSpace(r.DirectionID)
		if strings.ContainsAny(dirID, " \t\r\n") {
			return SessionRoutingConfig{}, fmt.Errorf("invalid direction_id %q", r.DirectionID)
		}
		poolID := strings.TrimSpace(r.PoolID)
		if poolID != "" && !validPoolID(poolID) {
			return SessionRoutingConfig{}, fmt.Errorf("invalid pool_id %q", r.PoolID)
		}
		key := [2]string{machine, pattern}
		if seen[key] {
			return SessionRoutingConfig{}, fmt.Errorf("duplicate routing rule for %s:%s", machine, pattern)
		}
		seen[key] = true
		id := strings.TrimSpace(r.ID)
		if id == "" {
			id = fmt.Sprintf("r_%d", i+1)
		}
		rules = append(rules, SessionRouteRule{
			ID:          id,
			MachineID:   machine,
			Pattern:     pattern,
			DirectionID: dirID,
			PoolID:      poolID,
			Enabled:     r.Enabled,
			Priority:    r.Priority,
		})
	}
	return SessionRoutingConfig{
		Enabled:            in.Enabled,
		HideRoutedFromMain: in.HideRoutedFromMain,
		AutoTriage:         in.AutoTriage,
		KBProjectFallback:  in.KBProjectFallback,
		TriagePoolID:       triagePool,
		Rules:              rules,
	}, nil
}

// SetSessionRoutingConfig validates, persists, and activates the session routing policy.
func (s *Service) SetSessionRoutingConfig(ctx context.Context, in SessionRoutingConfig) (SessionRoutingConfig, error) {
	cleaned, err := cleanSessionRoutingConfig(in)
	if err != nil {
		return SessionRoutingConfig{}, err
	}
	s.sessionRouting.writeMu.Lock()
	defer s.sessionRouting.writeMu.Unlock()
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, sessionRoutingKey, cleaned); err != nil {
			return SessionRoutingConfig{}, err
		}
	}
	s.sessionRouting.mu.Lock()
	s.sessionRouting.stored = cloneSessionRoutingConfig(cleaned)
	s.sessionRouting.loaded = true
	s.sessionRouting.gen++
	s.sessionRouting.mu.Unlock()
	s.snapshotStale()
	return cloneSessionRoutingConfig(cleaned), nil
}

// sessionRoutingSnapshot holds preloaded lookup tables so snapshotAgents and API
// listings resolve hundreds of sessions without repeated store/lock overhead.
type sessionRoutingSnapshot struct {
	cfg           SessionRoutingConfig
	settings      Settings
	activeLeaders map[string]bool
	leaderNames   map[string]string
	projectLeader map[string]string // unique KB project slug -> active leader id
	filings       map[[2]string]directionEntry
	origins       map[string]convOrigin
	triage        map[string]SessionTriageClassification
	sortedRules   []SessionRouteRule
}

func sortSessionRouteRules(rules []SessionRouteRule) []SessionRouteRule {
	type indexed struct {
		rule SessionRouteRule
		idx  int
	}
	items := make([]indexed, 0, len(rules))
	for i, r := range rules {
		if !r.Enabled {
			continue
		}
		items = append(items, indexed{rule: r, idx: i})
	}
	slices.SortStableFunc(items, func(a, b indexed) int {
		if c := cmp.Compare(b.rule.Priority, a.rule.Priority); c != 0 {
			return c
		}
		aSpec := a.rule.MachineID != sessionRouteMachineAll
		bSpec := b.rule.MachineID != sessionRouteMachineAll
		if aSpec != bSpec {
			if aSpec {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(len(b.rule.Pattern), len(a.rule.Pattern)); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})
	out := make([]SessionRouteRule, len(items))
	for i, it := range items {
		out[i] = it.rule
	}
	return out
}

func (s *Service) newSessionRoutingSnapshot(ctx context.Context) *sessionRoutingSnapshot {
	cfg := s.sessionRoutingConfig(ctx)
	settings := s.settings(ctx)
	active := make(map[string]bool, len(settings.Leaders))
	for _, id := range settings.Leaders {
		if id != "" && id != settings.Main {
			active[id] = true
		}
	}
	snap := &sessionRoutingSnapshot{
		cfg:           cfg,
		settings:      settings,
		activeLeaders: active,
		leaderNames:   s.leaderNames(ctx, settings.Leaders),
		projectLeader: map[string]string{},
		sortedRules:   sortSessionRouteRules(cfg.Rules),
	}
	if records, err := s.directionSessionRecords(ctx); err == nil {
		snap.filings = s.directionEntries(records)
	}
	if origins, err := s.directionOriginRecords(ctx); err == nil {
		snap.origins = origins
	}
	if cfg.KBProjectFallback && len(active) > 0 {
		s.directions.mu.Lock()
		if s.directionsLocked(ctx) {
			counts := map[string]int{}
			byProject := map[string]string{}
			for id, d := range s.directions.m {
				if !active[id] || d == nil || d.Project == "" {
					continue
				}
				counts[d.Project]++
				byProject[d.Project] = id
			}
			for slug, lead := range byProject {
				if counts[slug] == 1 {
					snap.projectLeader[slug] = lead
				}
			}
		}
		s.directions.mu.Unlock()
	}
	if cfg.AutoTriage {
		snap.triage = s.sessionTriageMap(ctx)
	}
	return snap
}

func (s *Service) resolveMachineHomes(ctx context.Context, canon, hintHome, hintHomeReal string) (string, string) {
	m, _ := s.fleetMachine(canon)
	home, homeReal := m.Home, m.HomeReal
	if home == "" {
		home = hintHome
	}
	if homeReal == "" {
		homeReal = hintHomeReal
	}
	if home == "" && s.agentDirs != nil {
		_, home, _ = s.agentDirs.HiddenAgentDirs(ctx, canon)
	}
	if (home == "" || homeReal == "") && s.hub != nil {
		if d, ok := s.device(ctx, canon); ok {
			if home == "" {
				home = d.Home
			}
			if homeReal == "" {
				homeReal = d.HomeReal
			}
		}
	}
	return home, homeReal
}

func (s *Service) resolveSessionRouteWith(ctx context.Context, snap *sessionRoutingSnapshot, machine, hintHome, hintHomeReal string, sess proto.Session) SessionRouteResolution {
	canon := s.canonical(machine)
	if sess.Assistant || sess.SessionID == "" {
		return SessionRouteResolution{Source: RouteSourceExempt}
	}
	if snap.settings.supervisorConversation(sess.SessionID) {
		return SessionRouteResolution{Source: RouteSourceExempt}
	}
	if fm, ok := s.fleetMachine(canon); ok && fm.isAssistant(sess) {
		return SessionRouteResolution{Source: RouteSourceExempt}
	}

	var cls *SessionTriageClassification
	if snap.triage != nil {
		if rec, ok := snap.triage[runtimeListID(canon, sess.SessionID)]; ok {
			cp := rec
			cls = &cp
		}
	}
	finish := func(dirID, source, pattern, poolID string) SessionRouteResolution {
		if poolID == "" && strings.TrimSpace(sess.Cwd) != "" {
			if pr, _ := s.resolveProjectPlacement(ctx, sess.Cwd); pr != nil && pr.DefaultPool != "" {
				poolID = pr.DefaultPool.String()
			}
		}
		res := SessionRouteResolution{
			DirectionID:    dirID,
			DefaultPool:    poolID,
			Source:         source,
			MatchedPattern: pattern,
			Classification: cls,
		}
		if dirID != "" {
			res.DirectionName = cmp.Or(snap.leaderNames[dirID], short(dirID))
		}
		return res
	}

	// Pre-match directory rule once so Todo/Owner filings can still inherit the directory's default Node Execution Pool.
	var matchedRule *SessionRouteRule
	if len(snap.sortedRules) > 0 && strings.TrimSpace(sess.Cwd) != "" {
		home, homeReal := s.resolveMachineHomes(ctx, canon, hintHome, hintHomeReal)
		for i := range snap.sortedRules {
			r := snap.sortedRules[i]
			if r.MachineID != sessionRouteMachineAll && s.canonical(r.MachineID) != canon {
				continue
			}
			if proto.DirPatternMatchedOn(sess.Cwd, home, homeReal, []string{r.Pattern}) == "" {
				continue
			}
			cp := r
			matchedRule = &cp
			break
		}
	}
	rulePool := ""
	if matchedRule != nil {
		rulePool = matchedRule.PoolID
	}

	// 1. Authoritative open supervised Todo wins over everything else.
	if s.todosLoaded() {
		if t, found := s.todoOfSession(ctx, canon, sess.SessionID); found && t.Supervision != nil {
			switch t.Supervision.state(t) {
			case reviewAccepted, reviewCancelled:
			default:
				sup := s.effectiveSupervisor(ctx, snap.settings, t)
				if sup != "" && snap.activeLeaders[sup] {
					return finish(sup, RouteSourceTodo, "", rulePool)
				}
				return finish("", RouteSourceTodoMain, "", rulePool)
			}
		}
	}

	// 2. Explicit owner filing (assistant.direction_sessions) wins over rules and triage.
	if snap.filings != nil {
		if entry, ok := snap.filings[[2]string{canon, sess.SessionID}]; ok && entry.live() {
			if entry.Direction == "" {
				return finish("", RouteSourceOwnerStandalone, "", rulePool)
			}
			if snap.activeLeaders[entry.Direction] {
				return finish(entry.Direction, RouteSourceOwnerFiling, "", rulePool)
			}
		}
	}

	// 3. Session explicitly spawned by an active Direction Lead.
	if snap.origins != nil {
		if origin, ok := snap.origins[sess.SessionID]; ok && origin.Origin == OriginSpawned && snap.activeLeaders[origin.Ref] {
			originMachine := s.canonical(cmp.Or(origin.MachineID, snap.settings.MachineID))
			if originMachine == "" || originMachine == canon {
				return finish(origin.Ref, RouteSourceLeaderSpawned, "", rulePool)
			}
		}
	}

	// 4. Level-1 Deterministic Directory Rules (reusing proto.DirPatternMatchedOn).
	if matchedRule != nil {
		if matchedRule.DirectionID == "" {
			return finish("", RouteSourceRuleMain, matchedRule.Pattern, matchedRule.PoolID)
		}
		if snap.activeLeaders[matchedRule.DirectionID] {
			return finish(matchedRule.DirectionID, RouteSourceRule, matchedRule.Pattern, matchedRule.PoolID)
		}
		// Rule points to an ended/removed leader: fall through safely to Main rather than black-holing.
	}

	// 5. Optional Knowledge-Base Project Directory Fallback.
	if snap.cfg.KBProjectFallback && len(snap.projectLeader) > 0 && strings.TrimSpace(sess.Cwd) != "" {
		if kb, err := s.kbGet(ctx); err == nil && kb != nil {
			for _, p := range kb.ProjectsForDir(canon, sess.Cwd) {
				if lead := snap.projectLeader[p.Slug]; lead != "" && snap.activeLeaders[lead] {
					return finish(lead, RouteSourceKBProject, p.Slug, rulePool)
				}
			}
		}
	}

	// 6. Level-1.5 Cached Stateless Triage Fallback (for unmapped sessions such as bare $HOME).
	if snap.cfg.AutoTriage && cls != nil && cls.DirectionID != "" && snap.activeLeaders[cls.DirectionID] {
		return finish(cls.DirectionID, RouteSourceTriage, "", rulePool)
	}

	return finish("", RouteSourceMain, "", rulePool)
}

// ResolveSessionRoute resolves Project Master ownership for sess on machine.
func (s *Service) ResolveSessionRoute(ctx context.Context, machine string, sess proto.Session) SessionRouteResolution {
	snap := s.newSessionRoutingSnapshot(ctx)
	return s.resolveSessionRouteWith(ctx, snap, machine, "", "", sess)
}

// routedMasterForSession returns the owning active Direction Lead conversation ID when
// session routing is enabled, or "" when the session belongs to Main or routing is off.
func (s *Service) routedMasterForSession(ctx context.Context, machine string, sess proto.Session) string {
	cfg := s.sessionRoutingConfig(ctx)
	if !cfg.Enabled {
		return ""
	}
	res := s.ResolveSessionRoute(ctx, machine, sess)
	if res.DirectionID == "" || res.DirectionID == sess.SessionID {
		return ""
	}
	return res.DirectionID
}

// routedMasterForSessionID resolves the owning active Direction Lead for (machine, sessionID)
// by inspecting the live session row (or falling back to filings/origins/triage cache).
func (s *Service) routedMasterForSessionID(ctx context.Context, machine, sessionID string) string {
	if machine == "" || sessionID == "" {
		return ""
	}
	cfg := s.sessionRoutingConfig(ctx)
	if !cfg.Enabled {
		return ""
	}
	canon := s.canonical(machine)
	sess, ok := s.decoratedSession(canon, sessionID)
	if !ok {
		sess, ok = s.session(ctx, canon, sessionID)
	}
	if !ok {
		sess = proto.Session{MachineID: canon, SessionID: sessionID}
	}
	return s.routedMasterForSession(ctx, canon, sess)
}

// routedPoolForWork resolves the default Node Execution Pool bound to a directory routing rule
// (or to the supervisor's rule / execution.topology ProjectRoute.DefaultPool) when session routing
// is enabled. Returns "" when routing is disabled or no saved node pool matches.
func (s *Service) routedPoolForWork(ctx context.Context, machine, cwd, supervisor string) string {
	cfg := s.sessionRoutingConfig(ctx)
	if !cfg.Enabled {
		return ""
	}
	canon := s.canonical(strings.TrimSpace(machine))
	cwd = strings.TrimSpace(cwd)
	rules := sortSessionRouteRules(cfg.Rules)
	pickValidNodePool := func(id string) string {
		id = strings.TrimSpace(id)
		if id == "" {
			return ""
		}
		if ep, ok := s.lookupEffectivePool(ctx, id); ok && ep.config.Kind == proto.ExecutionPoolNode {
			return ep.config.ID.String()
		}
		return ""
	}
	if cwd != "" && len(rules) > 0 {
		home, homeReal := "", ""
		if canon != "" {
			home, homeReal = s.resolveMachineHomes(ctx, canon, "", "")
		}
		for _, r := range rules {
			if r.PoolID == "" {
				continue
			}
			if canon != "" && r.MachineID != sessionRouteMachineAll && s.canonical(r.MachineID) != canon {
				continue
			}
			if proto.DirPatternMatchedOn(cwd, home, homeReal, []string{r.Pattern}) != "" {
				if pool := pickValidNodePool(r.PoolID); pool != "" {
					return pool
				}
			}
		}
	}
	if sup := strings.TrimSpace(supervisor); sup != "" {
		for _, r := range rules {
			if r.DirectionID == sup && r.PoolID != "" {
				if pool := pickValidNodePool(r.PoolID); pool != "" {
					return pool
				}
			}
		}
	}
	if cwd != "" {
		if pr, _ := s.resolveProjectPlacement(ctx, cwd); pr != nil && pr.DefaultPool != "" {
			if pool := pickValidNodePool(pr.DefaultPool.String()); pool != "" {
				return pool
			}
		}
	}
	return ""
}

func (s *Service) routingPoolSummaries(ctx context.Context) (apiPools, nodePools []routedPoolSummary) {
	apiPools = []routedPoolSummary{}
	nodePools = []routedPoolSummary{}
	for _, ep := range s.effectiveExecutionPools(ctx) {
		item := routedPoolSummary{
			ID:   ep.config.ID.String(),
			Name: cmp.Or(ep.config.Name, ep.config.ID.String()),
			Kind: string(ep.config.Kind),
		}
		switch ep.config.Kind {
		case proto.ExecutionPoolAPI:
			apiPools = append(apiPools, item)
		case proto.ExecutionPoolNode:
			nodePools = append(nodePools, item)
		}
	}
	return apiPools, nodePools
}

func (s *Service) activeRoutedLeaders(ctx context.Context) []routedLeaderSummary {
	cfg := s.settings(ctx)
	titles, _ := s.conversationTitles()
	pnames, pok := s.projectNames(ctx)
	s.directions.mu.Lock()
	loaded := s.directionsLocked(ctx)
	out := make([]routedLeaderSummary, 0, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		var d *direction
		if loaded {
			d = s.directions.m[id]
		}
		name := directionName(nil, titles[id].title, "")
		if d != nil {
			name = nameOf(d, titles[id].title, pnames, pok)
		}
		if name == "" {
			name = short(id)
		}
		item := routedLeaderSummary{
			ID:   id,
			Name: name,
		}
		if d != nil {
			item.Project = d.Project
			item.Notes = clip(oneLine(d.Notes), 200)
			item.Ended = d.EndedAt != nil
		}
		out = append(out, item)
	}
	s.directions.mu.Unlock()
	return out
}

type routedSessionRow struct {
	MachineID      string                       `json:"machine_id"`
	SessionID      string                       `json:"session_id"`
	Title          string                       `json:"title"`
	Cwd            string                       `json:"cwd,omitempty"`
	State          string                       `json:"state"`
	DirectionID    string                       `json:"direction_id"`
	DirectionName  string                       `json:"direction_name,omitempty"`
	DefaultPool    string                       `json:"default_pool,omitempty"`
	Source         string                       `json:"source"`
	MatchedPattern string                       `json:"matched_pattern,omitempty"`
	HiddenFromMain bool                         `json:"hidden_from_main"`
	Classification *SessionTriageClassification `json:"classification,omitempty"`
}

func (s *Service) listRoutedSessions(ctx context.Context) []routedSessionRow {
	snap := s.newSessionRoutingSnapshot(ctx)
	devices := s.devices(ctx)
	rows := make([]routedSessionRow, 0)
	for _, m := range devices {
		list, _, _ := s.sessionsMuted(ctx, m.ID)
		for _, c := range list {
			if c.Assistant || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			if s.excludedByContextDirFilterOn(ctx, m.ID, m.Home, m.HomeReal, c) {
				continue
			}
			res := s.resolveSessionRouteWith(ctx, snap, m.ID, m.Home, m.HomeReal, c)
			escalate := res.Classification != nil && res.Classification.Action == TriageActionEscalateMain
			hidden := snap.cfg.Enabled && snap.cfg.HideRoutedFromMain && res.DirectionID != "" && !escalate
			rows = append(rows, routedSessionRow{
				MachineID:      m.ID,
				SessionID:      c.SessionID,
				Title:          agentLabel(c),
				Cwd:            c.Cwd,
				State:          c.FoldedState(),
				DirectionID:    res.DirectionID,
				DirectionName:  res.DirectionName,
				DefaultPool:    res.DefaultPool,
				Source:         res.Source,
				MatchedPattern: res.MatchedPattern,
				HiddenFromMain: hidden,
				Classification: res.Classification,
			})
		}
	}
	return rows
}

func (s *Service) sessionRoutingRoutes() {
	s.handle("GET "+sessionRoutingRoute, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		cfg := s.sessionRoutingConfig(ctx)
		apiPools, nodePools := s.routingPoolSummaries(ctx)
		apierr.WriteJSON(w, map[string]any{
			"config":     cfg,
			"leaders":    s.activeRoutedLeaders(ctx),
			"api_pools":  apiPools,
			"node_pools": nodePools,
			"can_write":  fullRole(r),
		})
	})

	s.handle("PUT "+sessionRoutingRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may change session routing"))
			return
		}
		var in SessionRoutingConfig
		if err := decodeBody(w, r, &in, 128<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		saved, err := s.SetSessionRoutingConfig(r.Context(), in)
		if err != nil {
			if _, vErr := cleanSessionRoutingConfig(in); vErr != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apiPools, nodePools := s.routingPoolSummaries(r.Context())
		apierr.WriteJSON(w, map[string]any{
			"config":     saved,
			"leaders":    s.activeRoutedLeaders(r.Context()),
			"api_pools":  apiPools,
			"node_pools": nodePools,
			"can_write":  true,
		})
	})

	s.handle("GET "+sessionRoutingSessRoute, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		cfg := s.sessionRoutingConfig(ctx)
		apierr.WriteJSON(w, map[string]any{
			"enabled":  cfg.Enabled,
			"leaders":  s.activeRoutedLeaders(ctx),
			"sessions": s.listRoutedSessions(ctx),
		})
	})

	s.handle("POST "+sessionRoutingTriagePath, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may run session routing triage"))
			return
		}
		var req struct {
			DryRun    bool   `json:"dry_run"`
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
			Limit     int    `json:"limit"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeBody(w, r, &req, 16<<10); err != nil {
				writeBodyErr(w, err, err)
				return
			}
		}
		res, err := s.runSessionRoutingTriagePass(r.Context(), req.DryRun, req.MachineID, req.SessionID, req.Limit)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
}
