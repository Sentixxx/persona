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
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Hierarchical session routing, first-class Projects, Project Masters (Direction Leads),
// General / Unassigned Master fallback, and Routine (scheduled task) ownership.
//
// Architecture:
//   - Projects (RoutingProject) are the primary organizational unit: each Project has a
//     clear name, description, one or more folder patterns, a default Node Execution Pool,
//     a bound Project Master conversation (Direction Lead), escalation target Assistants,
//     and optional CC Assistants (report_to).
//   - A dedicated General Master (general_master_id) catches sessions and scheduled tasks
//     that do not belong to any specific project (falling back to Main when unset).
//   - Scheduled tasks & cron run conversations (OriginTask / "| 定时 |") are strictly
//     separated from human-facing Assistants and explicitly owned by a Project Master or
//     the General Master.
//   - Creating a Project or launching a new Master conversation returns immediately (<50ms)
//     while cold-starting the backing agent conversation asynchronously in the background.

const (
	sessionRoutingKey         = "assistant.session_routing"
	sessionRoutingTriageKey   = "assistant.session_routing_triage"
	sessionRoutingRoute       = "/api/v1/assistant/routing"
	sessionRoutingSessRoute   = "/api/v1/assistant/routing/sessions"
	sessionRoutingTriagePath  = "/api/v1/assistant/routing/triage"
	sessionRoutingMastersPath = "/api/v1/assistant/routing/masters"

	sessionRouteMachineAll = "*"
	generalMasterTargetKey = "general"
	maxSessionRouteRules   = 200
	maxRoutingProjects     = 64
	maxProjectFolders      = 32
	maxTriageCacheEntries  = 500
	maxTriagePromptRunes   = 1000
	maxReportToTargets     = 8

	RouteSourceExempt            = "exempt"
	RouteSourceTodo              = "todo"
	RouteSourceTodoMain          = "todo_main"
	RouteSourceOwnerFiling       = "owner_filing"
	RouteSourceOwnerStandalone   = "owner_standalone"
	RouteSourceProjectAssignment = "project_assignment"
	RouteSourceLeaderSpawned     = "leader_spawned"
	RouteSourceProject           = "project"
	RouteSourceRule              = "rule"
	RouteSourceRuleMain          = "rule_main"
	RouteSourceKBProject         = "kb_project"
	RouteSourceTriage            = "triage"
	RouteSourceGeneralMaster     = "general_master"
	RouteSourceRoutineAssigned   = "routine_assigned"
	RouteSourceMain              = "main"
)

// RoutingProject is a first-class project binding folders, default Node Execution Pool,
// a Project Master conversation (Direction Lead), escalation Assistants, and CC Assistants.
type RoutingProject struct {
	ID                string             `json:"id"`
	ProjectID         string             `json:"project_id,omitempty"`
	NodeKey           string             `json:"node_key,omitempty"`
	FolderRules       []SessionRouteRule `json:"folder_rules,omitempty"`
	Name              string             `json:"name"`
	Description       string             `json:"description,omitempty"`
	MachineID         string             `json:"machine_id,omitempty"`
	Folders           []string           `json:"folders,omitempty"`
	MasterID          string             `json:"master_id,omitempty"`
	DefaultPoolID     string             `json:"default_pool_id,omitempty"`
	EscalationTargets []string           `json:"escalation_targets,omitempty"`
	ReportTo          []string           `json:"report_to,omitempty"`
	Priority          int                `json:"priority,omitempty"`
	Enabled           bool               `json:"enabled"`
}

// SessionRouteRule maps a machine + directory/glob pattern to a Project Master
// (Direction Lead conversation ID, or "" to pin explicitly to the main conversation),
// optional additional Assistant/Master report_to targets (multi-assistant fan-out),
// and an optional default Node Execution Pool for tasks/workers in that project.
type SessionRouteRule struct {
	ID            string   `json:"id,omitempty"`
	Source        string   `json:"source,omitempty"`
	StorageRuleID string   `json:"storage_rule_id,omitempty"`
	MachineID     string   `json:"machine_id"`
	Pattern       string   `json:"pattern"`
	DirectionID   string   `json:"direction_id"`
	ProjectID     string   `json:"project_id,omitempty"`
	ProjectName   string   `json:"project_name,omitempty"`
	ReportTo      []string `json:"report_to,omitempty"`
	PoolID        string   `json:"pool_id,omitempty"`
	Enabled       bool     `json:"enabled"`
	Priority      int      `json:"priority,omitempty"`
}

// SessionRoutingConfig is persisted under assistant.session_routing.
// Enabled defaults to false so fresh installs and existing tests keep identical behavior.
type SessionRoutingConfig struct {
	treeProjects        bool
	archivedManagers    []string
	ProjectTreeRevision string              `json:"project_tree_revision,omitempty"`
	RulesetRevision     *int64              `json:"ruleset_revision,omitempty"`
	LegacyRuleOrder     [][2]string         `json:"legacy_rule_order,omitempty"`
	Enabled             bool                `json:"enabled"`
	HideRoutedFromMain  bool                `json:"hide_routed_from_main"`
	AutoTriage          bool                `json:"auto_triage"`
	KBProjectFallback   bool                `json:"kb_project_fallback"`
	TriagePoolID        string              `json:"triage_pool_id,omitempty"`
	TriagePrompt        string              `json:"triage_prompt,omitempty"`
	GeneralMasterID     string              `json:"general_master_id,omitempty"`
	GeneralEscalations  []string            `json:"general_escalations,omitempty"`
	Projects            []RoutingProject    `json:"projects,omitempty"`
	TaskAssignments     map[string]string   `json:"task_assignments,omitempty"`
	MasterEscalations   map[string][]string `json:"master_escalations,omitempty"`
	Rules               []SessionRouteRule  `json:"rules"`
}

// SessionTriageClassification stores the stateless Level-1.5 / Level-2 triage verdict
// and its explicit model judgment provenance for one session turn.
type SessionTriageClassification struct {
	MachineID   string    `json:"machine_id"`
	SessionID   string    `json:"session_id"`
	DirectionID string    `json:"direction_id,omitempty"`
	Category    string    `json:"category"`
	Topic       string    `json:"topic,omitempty"`
	Urgency     string    `json:"urgency"`
	Action      string    `json:"action"`
	Summary     string    `json:"summary,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	PoolUsed    string    `json:"pool_used,omitempty"`
	ModelUsed   string    `json:"model_used,omitempty"`
	Source      string    `json:"source"`
	TurnAt      time.Time `json:"turn_at"`
	At          time.Time `json:"at"`
}

// SessionRouteResolution is the resolved Project Master ownership, multi-assistant targets,
// default Node Execution Pool, explicit match reason, and Level-2 metadata for one session.
type SessionRouteResolution struct {
	ProjectID         string                       `json:"project_id,omitempty"`
	ProjectNodeKey    string                       `json:"project_node_key,omitempty"`
	ProjectName       string                       `json:"project_name,omitempty"`
	DirectionID       string                       `json:"direction_id"`
	DirectionName     string                       `json:"direction_name,omitempty"`
	IsGeneralMaster   bool                         `json:"is_general_master,omitempty"`
	ReportTo          []string                     `json:"report_to,omitempty"`
	EscalationTargets []string                     `json:"escalation_targets,omitempty"`
	DefaultPool       string                       `json:"default_pool,omitempty"`
	Source            string                       `json:"source"`
	MatchedRuleID     string                       `json:"matched_rule_id,omitempty"`
	MatchedPattern    string                       `json:"matched_pattern,omitempty"`
	MatchReason       string                       `json:"match_reason,omitempty"`
	Classification    *SessionTriageClassification `json:"classification,omitempty"`
}

// routedPoolSummary describes one saved Execution Pool (api or node) selectable in routing settings.
type routedPoolSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// routedLeaderSummary describes one active Project Master (Direction Lead) for topology view,
// rule targeting, and stateless triage prompts.
type routedLeaderSummary struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	MachineID         string   `json:"machine_id,omitempty"`
	Project           string   `json:"project,omitempty"`
	ProjectID         string   `json:"project_id,omitempty"`
	ProjectName       string   `json:"project_name,omitempty"`
	Folders           []string `json:"folders,omitempty"`
	Notes             string   `json:"notes,omitempty"`
	EscalationTargets []string `json:"escalation_targets,omitempty"`
	IsGeneral         bool     `json:"is_general,omitempty"`
	Ended             bool     `json:"ended,omitempty"`
}

// routedProjectView enriches RoutingProject with live Master status, counts, and effective escalations.
type routedProjectView struct {
	MasterSessionID string `json:"master_session_id,omitempty"`
	RoutingProject
	Manager              *assistantwire.ProjectManager `json:"manager,omitempty"`
	MasterName           string                        `json:"master_name,omitempty"`
	MasterMachineID      string                        `json:"master_machine_id,omitempty"`
	MasterStatus         string                        `json:"master_status"` // ready | starting | unassigned | error
	MasterError          string                        `json:"master_error,omitempty"`
	EffectiveEscalations []string                      `json:"effective_escalations,omitempty"`
	SessionCount         int                           `json:"session_count"`
	RoutineCount         int                           `json:"routine_count"`
	Derived              bool                          `json:"derived,omitempty"`
}

// routedGeneralMasterView describes the dedicated General / Unassigned Master slot.
type routedGeneralMasterView struct {
	ID                string   `json:"id,omitempty"`
	Name              string   `json:"name,omitempty"`
	MachineID         string   `json:"machine_id,omitempty"`
	Status            string   `json:"status"` // ready | starting | unassigned | error
	Error             string   `json:"error,omitempty"`
	EscalationTargets []string `json:"escalation_targets,omitempty"`
	SessionCount      int      `json:"session_count"`
	RoutineCount      int      `json:"routine_count"`
}

// routedRoutineRow describes a scheduled task definition or a live scheduled-run conversation,
// explicitly bound to a Project Master or the General Master instead of polluting Assistants.
type routedRoutineRow struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"` // task | run
	Title             string    `json:"title"`
	MachineID         string    `json:"machine_id,omitempty"`
	SessionID         string    `json:"session_id,omitempty"`
	Cwd               string    `json:"cwd,omitempty"`
	Schedule          string    `json:"schedule,omitempty"`
	Enabled           bool      `json:"enabled"`
	State             string    `json:"state,omitempty"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
	AssignedTarget    string    `json:"assigned_target,omitempty"` // "" (auto), "general", or project_id
	ProjectID         string    `json:"project_id,omitempty"`
	ProjectName       string    `json:"project_name,omitempty"`
	DirectionID       string    `json:"direction_id,omitempty"`
	DirectionName     string    `json:"direction_name,omitempty"`
	IsGeneralMaster   bool      `json:"is_general_master,omitempty"`
	EscalationTargets []string  `json:"escalation_targets,omitempty"`
	Source            string    `json:"source"`
	MatchReason       string    `json:"match_reason,omitempty"`
}

// routedAssistantNode describes a genuine human-facing Assistant coordinator conversation
// (Main or human-created side assistant, NEVER a scheduled task run).
type routedAssistantNode struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MachineID string `json:"machine_id,omitempty"`
	IsMain    bool   `json:"is_main,omitempty"`
}

// routedCandidateConversation describes an existing non-leader human-created Assistant side
// conversation that can be bound/promoted into a Project Master in one click.
type routedCandidateConversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	MachineID string    `json:"machine_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type routingMasterStartState struct {
	Status    string    `json:"status"` // starting | ready | error
	SessionID string    `json:"session_id,omitempty"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type sessionRoutingBook struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	loaded  bool
	gen     uint64
	stored  SessionRoutingConfig

	startMu      sync.Mutex
	masterStarts map[string]*routingMasterStartState // keyed by projectID or "general"

	triageWriteMu sync.Mutex
	triageMu      sync.RWMutex
	triageLoaded  bool
	triageGen     uint64
	triageRecords map[string]SessionTriageClassification // by runtimeListID(machine, session)
	triaging      map[[2]string]bool
}

func cloneSessionRoutingConfig(cfg SessionRoutingConfig) SessionRoutingConfig {
	out := cfg
	if len(cfg.GeneralEscalations) > 0 {
		out.GeneralEscalations = slices.Clone(cfg.GeneralEscalations)
	}
	if len(cfg.Projects) > 0 {
		out.Projects = make([]RoutingProject, len(cfg.Projects))
		for i, p := range cfg.Projects {
			cp := p
			cp.FolderRules = slices.Clone(p.FolderRules)
			if len(p.Folders) > 0 {
				cp.Folders = slices.Clone(p.Folders)
			}
			if len(p.EscalationTargets) > 0 {
				cp.EscalationTargets = slices.Clone(p.EscalationTargets)
			}
			if len(p.ReportTo) > 0 {
				cp.ReportTo = slices.Clone(p.ReportTo)
			}
			out.Projects[i] = cp
		}
	} else {
		out.Projects = []RoutingProject{}
	}
	if len(cfg.TaskAssignments) > 0 {
		out.TaskAssignments = make(map[string]string, len(cfg.TaskAssignments))
		for k, v := range cfg.TaskAssignments {
			out.TaskAssignments[k] = v
		}
	}
	if len(cfg.Rules) > 0 {
		out.Rules = make([]SessionRouteRule, len(cfg.Rules))
		for i, r := range cfg.Rules {
			cp := r
			if len(r.ReportTo) > 0 {
				cp.ReportTo = slices.Clone(r.ReportTo)
			}
			out.Rules[i] = cp
		}
	} else {
		out.Rules = []SessionRouteRule{}
	}
	if len(cfg.MasterEscalations) > 0 {
		out.MasterEscalations = make(map[string][]string, len(cfg.MasterEscalations))
		for k, list := range cfg.MasterEscalations {
			out.MasterEscalations[k] = slices.Clone(list)
		}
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
	cfg, err := s.readSessionRoutingConfig(ctx, false)
	if err != nil {
		s.logf("assistant: session routing read: %v", err)
	}
	return cfg
}

func (s *Service) readSessionRoutingConfig(ctx context.Context, refreshLegacy bool) (SessionRoutingConfig, error) {
	s.sessionRouting.mu.RLock()
	if s.sessionRouting.loaded && (!refreshLegacy || s.sessionRouting.stored.treeProjects || s.store() == nil) {
		out := cloneSessionRoutingConfig(s.sessionRouting.stored)
		s.sessionRouting.mu.RUnlock()
		return out, nil
	}
	readGen := s.sessionRouting.gen
	s.sessionRouting.mu.RUnlock()

	st := s.store()
	if st == nil {
		return SessionRoutingConfig{}, nil
	}
	var raw SessionRoutingConfig
	found, err := st.Setting(ctx, treeRoutingSettingsKey, &raw)
	if err == nil && found {
		raw.treeProjects = true
		if raw.LegacyRuleOrder == nil {
			// V2 saved before the order was recorded can recover it without
			// replaying legacy project or rule replacements.
			var legacy SessionRoutingConfig
			if _, e := st.Setting(ctx, sessionRoutingKey, &legacy); e == nil {
				raw.LegacyRuleOrder = routingRuleOrder(legacy)
			} else {
				s.logf("assistant: legacy routing order read: %v", e)
			}
		}
	} else if err == nil {
		found, err = st.Setting(ctx, sessionRoutingKey, &raw)
	}
	if err != nil {
		return SessionRoutingConfig{}, err
	}
	if !found || raw.Rules == nil {
		raw.Rules = []SessionRouteRule{}
	}
	if raw.Projects == nil {
		raw.Projects = []RoutingProject{}
	}
	s.sessionRouting.mu.Lock()
	if s.sessionRouting.gen == readGen {
		s.sessionRouting.stored = cloneSessionRoutingConfig(raw)
		s.sessionRouting.loaded = true
	} else {
		raw = cloneSessionRoutingConfig(s.sessionRouting.stored)
	}
	s.sessionRouting.mu.Unlock()
	return cloneSessionRoutingConfig(raw), nil
}

func cleanTargetIDList(in []string, exclude string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	var out []string
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || id == exclude {
			continue
		}
		if strings.ContainsAny(id, " \t\r\n") {
			return nil, fmt.Errorf("invalid target conversation id %q", raw)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
		if len(out) > maxReportToTargets {
			return nil, fmt.Errorf("at most %d report_to targets are allowed", maxReportToTargets)
		}
	}
	return out, nil
}

func slugProjectID(name string, index int) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 32 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return fmt.Sprintf("proj_%d", index+1)
	}
	return "proj_" + slug
}

func cleanSessionRoutingConfig(in SessionRoutingConfig) (SessionRoutingConfig, error) {
	if len(in.Rules) > maxSessionRouteRules {
		return SessionRoutingConfig{}, fmt.Errorf("at most %d routing rules are allowed", maxSessionRouteRules)
	}
	if len(in.Projects) > maxRoutingProjects {
		return SessionRoutingConfig{}, fmt.Errorf("at most %d routing projects are allowed", maxRoutingProjects)
	}
	triagePool := strings.TrimSpace(in.TriagePoolID)
	if triagePool != "" && !validPoolID(triagePool) {
		return SessionRoutingConfig{}, fmt.Errorf("invalid triage_pool_id %q", in.TriagePoolID)
	}
	triagePrompt := clip(strings.TrimSpace(in.TriagePrompt), maxTriagePromptRunes)
	generalMasterID := strings.TrimSpace(in.GeneralMasterID)
	if strings.ContainsAny(generalMasterID, " \t\r\n") {
		return SessionRoutingConfig{}, fmt.Errorf("invalid general_master_id %q", in.GeneralMasterID)
	}
	generalEsc, err := cleanTargetIDList(in.GeneralEscalations, generalMasterID)
	if err != nil {
		return SessionRoutingConfig{}, err
	}

	var escalations map[string][]string
	if len(in.MasterEscalations) > 0 {
		escalations = make(map[string][]string, len(in.MasterEscalations))
		for k, v := range in.MasterEscalations {
			masterID := strings.TrimSpace(k)
			if masterID == "" || strings.ContainsAny(masterID, " \t\r\n") {
				return SessionRoutingConfig{}, fmt.Errorf("invalid master escalation key %q", k)
			}
			targets, err := cleanTargetIDList(v, masterID)
			if err != nil {
				return SessionRoutingConfig{}, err
			}
			if len(targets) > 0 {
				escalations[masterID] = targets
			}
		}
		if len(escalations) == 0 {
			escalations = nil
		}
	}

	projects := make([]RoutingProject, 0, len(in.Projects))
	seenProjIDs := make(map[string]bool, len(in.Projects))
	for i, p := range in.Projects {
		name := clip(oneLine(strings.TrimSpace(p.Name)), directionNameMost)
		if name == "" {
			return SessionRoutingConfig{}, fmt.Errorf("project[%d]: name is required", i)
		}
		id := strings.TrimSpace(p.ID)
		if id == "" {
			id = slugProjectID(name, i)
		}
		if strings.ContainsAny(id, " \t\r\n") || id == generalMasterTargetKey {
			return SessionRoutingConfig{}, fmt.Errorf("invalid project id %q", p.ID)
		}
		for seenProjIDs[id] {
			id = fmt.Sprintf("%s_%d", id, i+1)
		}
		seenProjIDs[id] = true

		machine := strings.TrimSpace(p.MachineID)
		if machine == "" {
			machine = sessionRouteMachineAll
		}
		if strings.ContainsAny(machine, " \t\r\n") {
			return SessionRoutingConfig{}, fmt.Errorf("project %q: invalid machine_id %q", name, p.MachineID)
		}
		masterID := strings.TrimSpace(p.MasterID)
		if strings.ContainsAny(masterID, " \t\r\n") {
			return SessionRoutingConfig{}, fmt.Errorf("project %q: invalid master_id %q", name, p.MasterID)
		}
		poolID := strings.TrimSpace(p.DefaultPoolID)
		if poolID != "" && !validPoolID(poolID) {
			return SessionRoutingConfig{}, fmt.Errorf("project %q: invalid default_pool_id %q", name, p.DefaultPoolID)
		}
		if len(p.Folders) > maxProjectFolders {
			return SessionRoutingConfig{}, fmt.Errorf("project %q: at most %d folders are allowed", name, maxProjectFolders)
		}
		var folders []string
		for _, rawF := range p.Folders {
			f := strings.TrimSpace(rawF)
			if f == "" {
				continue
			}
			cleaned, ok := proto.CleanDirPattern(f)
			if !ok || !proto.ValidDirPattern(cleaned) {
				return SessionRoutingConfig{}, fmt.Errorf("project %q: invalid folder pattern %q: use a path or glob starting with / or ~/, or a folder name glob starting with *", name, rawF)
			}
			if !slices.Contains(folders, cleaned) {
				folders = append(folders, cleaned)
			}
		}
		escTargets, err := cleanTargetIDList(p.EscalationTargets, masterID)
		if err != nil {
			return SessionRoutingConfig{}, err
		}
		reportTo, err := cleanTargetIDList(p.ReportTo, masterID)
		if err != nil {
			return SessionRoutingConfig{}, err
		}
		projects = append(projects, RoutingProject{
			ID:                id,
			ProjectID:         strings.TrimSpace(p.ProjectID),
			NodeKey:           strings.TrimSpace(p.NodeKey),
			FolderRules:       slices.Clone(p.FolderRules),
			Name:              name,
			Description:       clip(strings.TrimSpace(p.Description), 300),
			MachineID:         machine,
			Folders:           folders,
			MasterID:          masterID,
			DefaultPoolID:     poolID,
			EscalationTargets: escTargets,
			ReportTo:          reportTo,
			Priority:          p.Priority,
			Enabled:           p.Enabled,
		})
	}

	var taskAssign map[string]string
	if len(in.TaskAssignments) > 0 {
		taskAssign = make(map[string]string, len(in.TaskAssignments))
		for k, v := range in.TaskAssignments {
			tid := strings.TrimSpace(k)
			target := strings.TrimSpace(v)
			if tid == "" || target == "" {
				continue
			}
			if strings.ContainsAny(tid, " \t\r\n") || strings.ContainsAny(target, " \t\r\n") {
				return SessionRoutingConfig{}, fmt.Errorf("invalid task assignment %q -> %q", k, v)
			}
			taskAssign[tid] = target
		}
		if len(taskAssign) == 0 {
			taskAssign = nil
		}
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
		reportTo, err := cleanTargetIDList(r.ReportTo, dirID)
		if err != nil {
			return SessionRoutingConfig{}, err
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
			ProjectID:   strings.TrimSpace(r.ProjectID),
			ProjectName: strings.TrimSpace(r.ProjectName),
			ReportTo:    reportTo,
			PoolID:      poolID,
			Enabled:     r.Enabled,
			Priority:    r.Priority,
		})
	}
	if in.Projects == nil {
		projects = nil
	}
	if in.Rules == nil {
		rules = nil
	}
	return SessionRoutingConfig{
		Enabled:             in.Enabled,
		HideRoutedFromMain:  in.HideRoutedFromMain,
		AutoTriage:          in.AutoTriage,
		KBProjectFallback:   in.KBProjectFallback,
		TriagePoolID:        triagePool,
		TriagePrompt:        triagePrompt,
		GeneralMasterID:     generalMasterID,
		GeneralEscalations:  generalEsc,
		Projects:            projects,
		TaskAssignments:     taskAssign,
		MasterEscalations:   escalations,
		Rules:               rules,
		ProjectTreeRevision: in.ProjectTreeRevision,
		RulesetRevision:     in.RulesetRevision,
	}, nil
}

// SetSessionRoutingConfig validates, persists, and activates the session routing policy.
func (s *Service) SetSessionRoutingConfig(ctx context.Context, in SessionRoutingConfig) (SessionRoutingConfig, error) {
	return s.setSessionRoutingConfig(ctx, in, false)
}

func (s *Service) setSessionRoutingConfig(ctx context.Context, in SessionRoutingConfig, requireRevisions bool) (SessionRoutingConfig, error) {
	cleaned, err := cleanSessionRoutingConfig(in)
	if err != nil {
		return SessionRoutingConfig{}, err
	}
	s.sessionRouting.writeMu.Lock()
	defer s.sessionRouting.writeMu.Unlock()
	if err := s.repairProjectRoutingLocked(ctx); err != nil {
		return SessionRoutingConfig{}, err
	}
	if err := s.saveTreeRoutingLocked(ctx, cleaned, false, requireRevisions); err != nil {
		return SessionRoutingConfig{}, err
	}
	saved, _ := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	return saved, nil
}

// compiledRouteRules merges explicit standalone Rules with folder rules declared on
// enabled RoutingProjects (standalone rules keep precedence on exact (machine, pattern) ties).
func compiledRouteRules(cfg SessionRoutingConfig) []SessionRouteRule {
	out := make([]SessionRouteRule, 0, len(cfg.Rules)+len(cfg.Projects)*2)
	seen := make(map[[2]string]bool, len(cfg.Rules))
	for _, r := range cfg.Rules {
		if !r.Enabled {
			continue
		}
		out = append(out, r)
		seen[[2]string{r.MachineID, r.Pattern}] = true
	}
	for _, p := range cfg.Projects {
		if !p.Enabled {
			continue
		}
		machine := cmp.Or(strings.TrimSpace(p.MachineID), sessionRouteMachineAll)
		for idx, folder := range p.Folders {
			key := [2]string{machine, folder}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, SessionRouteRule{
				ID:          fmt.Sprintf("%s:f%d", p.ID, idx+1),
				MachineID:   machine,
				Pattern:     folder,
				DirectionID: p.MasterID,
				ProjectID:   p.ID,
				ProjectName: p.Name,
				ReportTo:    p.ReportTo,
				PoolID:      p.DefaultPoolID,
				Enabled:     true,
				Priority:    p.Priority,
			})
		}
	}
	return sortSessionRouteRules(out)
}

// sessionRoutingSnapshot holds preloaded lookup tables so snapshotAgents and API
// listings resolve hundreds of sessions without repeated store/lock overhead.
type sessionRoutingSnapshot struct {
	cfg             SessionRoutingConfig
	settings        Settings
	activeLeaders   map[string]bool
	leaderNames     map[string]string
	projectsByID    map[string]RoutingProject
	projectByLead   map[string]RoutingProject
	projectLeader   map[string]string // unique KB project slug -> active leader id
	filings         map[[2]string]directionEntry
	origins         map[string]convOrigin
	triage          map[string]SessionTriageClassification
	sortedRules     []SessionRouteRule
	routingProjects map[assistantwire.ProjectID]assistantwire.ProjectRecord
	sessionProjects map[sessiontree.NodeKey]assistantwire.ProjectEffective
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
	cfg, rules := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	settings := s.settings(ctx)
	active := make(map[string]bool, len(settings.Leaders))
	for _, id := range settings.Leaders {
		if id != "" && id != settings.Main && !slices.Contains(cfg.archivedManagers, id) {
			active[id] = true
		}
	}
	projByID := make(map[string]RoutingProject, len(cfg.Projects))
	projByLead := make(map[string]RoutingProject, len(cfg.Projects))
	for _, p := range cfg.Projects {
		if cfg.treeProjects && p.MasterID != "" {
			active[p.MasterID] = p.Enabled
		}
		projByID[p.ID] = p
		if p.MasterID != "" {
			projByLead[p.MasterID] = p
		}
	}
	snap := &sessionRoutingSnapshot{
		cfg:           cfg,
		settings:      settings,
		activeLeaders: active,
		leaderNames:   s.leaderNames(ctx, settings.Leaders),
		projectsByID:  projByID,
		projectByLead: projByLead,
		projectLeader: map[string]string{},
		sortedRules:   rules,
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

func (snap *sessionRoutingSnapshot) escalationsForMaster(dirID string) []string {
	if dirID == "" {
		return nil
	}
	if dirID == snap.cfg.GeneralMasterID && len(snap.cfg.GeneralEscalations) > 0 {
		return slices.Clone(snap.cfg.GeneralEscalations)
	}
	if p, ok := snap.projectByLead[dirID]; ok && len(p.EscalationTargets) > 0 {
		return slices.Clone(p.EscalationTargets)
	}
	if custom := snap.cfg.MasterEscalations[dirID]; len(custom) > 0 {
		return slices.Clone(custom)
	}
	if snap.settings.Main != "" {
		return []string{snap.settings.Main}
	}
	return nil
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
	finish := func(projID, projName, dirID, source, ruleID, pattern, poolID, reason string, reportTo []string) SessionRouteResolution {
		if projID == "" && dirID != "" {
			if p, ok := snap.projectByLead[dirID]; ok {
				projID, projName = p.ID, p.Name
				if poolID == "" {
					poolID = p.DefaultPoolID
				}
				if len(reportTo) == 0 && len(p.ReportTo) > 0 {
					reportTo = p.ReportTo
				}
			}
		}
		if poolID == "" && strings.TrimSpace(sess.Cwd) != "" {
			if pr, _ := s.resolveProjectPlacement(ctx, sess.Cwd); pr != nil && pr.DefaultPool != "" {
				poolID = pr.DefaultPool.String()
			}
		}
		escTargets := snap.escalationsForMaster(dirID)
		res := SessionRouteResolution{
			ProjectID:         projID,
			ProjectName:       projName,
			DirectionID:       dirID,
			IsGeneralMaster:   dirID != "" && dirID == snap.cfg.GeneralMasterID,
			ReportTo:          slices.Clone(reportTo),
			EscalationTargets: escTargets,
			DefaultPool:       poolID,
			Source:            source,
			MatchedRuleID:     ruleID,
			MatchedPattern:    pattern,
			MatchReason:       reason,
			Classification:    cls,
		}
		if dirID != "" {
			res.DirectionName = cmp.Or(snap.leaderNames[dirID], projName, short(dirID))
		}
		return res
	}

	// Pre-match project/directory rule once so Todo/Owner filings can still inherit DefaultPool and report_to.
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
	var ruleReportTo []string
	if matchedRule != nil {
		rulePool = matchedRule.PoolID
		ruleReportTo = matchedRule.ReportTo
	}

	// 1. Authoritative open supervised Todo wins over everything else.
	if s.todosLoaded() {
		if t, found := s.todoOfSession(ctx, canon, sess.SessionID); found && t.Supervision != nil {
			switch t.Supervision.state(t) {
			case reviewAccepted, reviewCancelled:
			default:
				sup := s.effectiveSupervisor(ctx, snap.settings, t)
				if sup != "" && snap.activeLeaders[sup] {
					return finish("", "", sup, RouteSourceTodo, "", "", rulePool, fmt.Sprintf("open supervised todo %s", t.ID), ruleReportTo)
				}
				return finish("", "", "", RouteSourceTodoMain, "", "", rulePool, fmt.Sprintf("open todo %s supervised by main", t.ID), ruleReportTo)
			}
		}
	}

	// 2. Explicit owner filing (assistant.direction_sessions) wins over rules and triage.
	if snap.filings != nil {
		if entry, ok := snap.filings[[2]string{canon, sess.SessionID}]; ok && entry.live() {
			if entry.Direction == "" {
				return finish("", "", "", RouteSourceOwnerStandalone, "", "", rulePool, "pinned standalone to main by owner", nil)
			}
			if snap.activeLeaders[entry.Direction] {
				return finish("", "", entry.Direction, RouteSourceOwnerFiling, "", "", rulePool, "assigned to master by owner override", ruleReportTo)
			}
		}
	}

	if snap.sessionProjects == nil {
		sess.MachineID = machine
		s.loadSessionProjectRoutes(ctx, snap, []proto.Session{sess}, false)
	}
	key := sessiontree.NodeKey{MachineID: canon, SessionID: sess.SessionID}
	effective := snap.sessionProjects[key]
	if p, ok := snap.routingProjects[effective.ProjectID]; ok {
		var direction string
		if snap.activeLeaders[string(p.MasterDirectionID)] {
			direction = string(p.MasterDirectionID)
		}
		res := finish(string(p.ID), p.Name, direction, RouteSourceProjectAssignment, "", "",
			cmp.Or(p.DefaultPool, rulePool), "filed under a project manager", p.ReportTo)
		if len(p.EscalationTargets) != 0 {
			res.EscalationTargets = slices.Clone(p.EscalationTargets)
		}
		res.ProjectNodeKey = p.NodeKey
		return res
	}

	// 3. Session explicitly spawned by an active Direction Lead.
	if snap.origins != nil {
		if origin, ok := snap.origins[sess.SessionID]; ok && origin.Origin == OriginSpawned && snap.activeLeaders[origin.Ref] {
			originMachine := s.canonical(cmp.Or(origin.MachineID, snap.settings.MachineID))
			if originMachine == "" || originMachine == canon {
				return finish("", "", origin.Ref, RouteSourceLeaderSpawned, "", "", rulePool, "spawned directly by project master", ruleReportTo)
			}
		}
	}

	// 4. Level-1 Deterministic Project / Directory Rules.
	endedRuleNote := ""
	if matchedRule != nil {
		if matchedRule.ProjectID != "" {
			if matchedRule.DirectionID != "" && snap.activeLeaders[matchedRule.DirectionID] {
				reason := fmt.Sprintf("matched project %q folder %s", matchedRule.ProjectName, matchedRule.Pattern)
				if matchedRule.Source == RouteSourceRule {
					reason = fmt.Sprintf("matched rule %s (%s on %s, priority %d)", matchedRule.ID, matchedRule.Pattern, matchedRule.MachineID, matchedRule.Priority)
				}
				res := finish(matchedRule.ProjectID, matchedRule.ProjectName, matchedRule.DirectionID, cmp.Or(matchedRule.Source, RouteSourceProject), matchedRule.ID, matchedRule.Pattern, matchedRule.PoolID,
					reason, matchedRule.ReportTo)
				if p := snap.projectsByID[matchedRule.ProjectID]; p.NodeKey != "" && effective.Path != "held_out" {
					res.ProjectNodeKey = p.NodeKey
				}
				return res
			}
			endedRuleNote = fmt.Sprintf("matched project %q (%s), waiting for project master", matchedRule.ProjectName, matchedRule.Pattern)
		} else if matchedRule.DirectionID == "" {
			return finish("", "", "", RouteSourceRuleMain, matchedRule.ID, matchedRule.Pattern, matchedRule.PoolID,
				fmt.Sprintf("matched rule %s (%s on %s, priority %d) -> main", matchedRule.ID, matchedRule.Pattern, matchedRule.MachineID, matchedRule.Priority),
				matchedRule.ReportTo)
		} else if snap.activeLeaders[matchedRule.DirectionID] {
			return finish("", "", matchedRule.DirectionID, RouteSourceRule, matchedRule.ID, matchedRule.Pattern, matchedRule.PoolID,
				fmt.Sprintf("matched rule %s (%s on %s, priority %d)", matchedRule.ID, matchedRule.Pattern, matchedRule.MachineID, matchedRule.Priority),
				matchedRule.ReportTo)
		} else {
			endedRuleNote = fmt.Sprintf("rule %s (%s) targeted ended master %s; fell back safely", matchedRule.ID, matchedRule.Pattern, short(matchedRule.DirectionID))
		}
	}

	// 5. Optional Knowledge-Base Project Directory Fallback.
	if snap.cfg.KBProjectFallback && len(snap.projectLeader) > 0 && strings.TrimSpace(sess.Cwd) != "" {
		if kb, err := s.kbGet(ctx); err == nil && kb != nil {
			for _, p := range kb.ProjectsForDir(canon, sess.Cwd) {
				if lead := snap.projectLeader[p.Slug]; lead != "" && snap.activeLeaders[lead] {
					return finish("", p.Name, lead, RouteSourceKBProject, "", p.Slug, rulePool, fmt.Sprintf("matched knowledge-base project %s", p.Slug), ruleReportTo)
				}
			}
		}
	}

	// 6. Level-1.5 Cached Stateless Triage Fallback.
	if snap.cfg.AutoTriage && cls != nil && cls.DirectionID != "" && snap.activeLeaders[cls.DirectionID] {
		reason := "classified by stateless model triage"
		if cls.Reason != "" {
			reason = cls.Reason
		}
		return finish("", "", cls.DirectionID, RouteSourceTriage, "", "", rulePool, reason, ruleReportTo)
	}

	// 7. Dedicated General / Unassigned Master catches sessions outside any specific project.
	if genID := snap.cfg.GeneralMasterID; genID != "" && snap.activeLeaders[genID] {
		genName := cmp.Or(snap.leaderNames[genID], short(genID))
		reason := fmt.Sprintf("unassigned to any project; routed to general master %s", genName)
		if endedRuleNote != "" {
			reason = endedRuleNote + "; routed to general master " + genName
		} else if cls != nil && cls.Reason != "" {
			reason = cls.Reason
		}
		return finish("", "", genID, RouteSourceGeneralMaster, "", "", rulePool, reason, ruleReportTo)
	}

	fallbackReason := "no project or folder rule matched; routed to main"
	if endedRuleNote != "" {
		fallbackReason = endedRuleNote
	} else if cls != nil && cls.Reason != "" {
		fallbackReason = cls.Reason
	}
	return finish("", "", "", RouteSourceMain, "", "", rulePool, fallbackReason, ruleReportTo)
}

// ResolveSessionRoute resolves Project Master ownership for sess on machine.
func (s *Service) ResolveSessionRoute(ctx context.Context, machine string, sess proto.Session) SessionRouteResolution {
	snap := s.newSessionRoutingSnapshot(ctx)
	return s.resolveSessionRouteWith(ctx, snap, machine, "", "", sess)
}

// routedMasterForSession resolves an active project manager on demand, or the
// owning Direction Lead when legacy session routing is enabled.
func (s *Service) routedMasterForSession(ctx context.Context, machine string, sess proto.Session) string {
	cfg := s.sessionRoutingConfig(ctx)
	res := s.ResolveSessionRoute(ctx, machine, sess)
	if res.ProjectNodeKey != "" {
		if p, err := s.projectStore().GetProject(ctx, assistantwire.ProjectID(res.ProjectID)); err == nil && p.Status == "active" {
			if res.Source != RouteSourceProjectAssignment && res.MatchedRuleID != "" &&
				res.DirectionID == p.MasterDirectionID.String() && res.DirectionID != projectNodeKey(p.NodeKey).SessionID {
				// A standalone folder route still addresses the existing direction,
				// even when the node does not currently publish its conversation.
				if cfg.Enabled && res.DirectionID != sess.SessionID {
					return res.DirectionID
				}
				return ""
			}
			if n, err := s.activateProject(ctx, p); err == nil {
				return n.ResumeHandle
			}
		}
		return ""
	}
	if !cfg.Enabled || res.DirectionID == "" || res.DirectionID == sess.SessionID {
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

// routedPoolForWork resolves the default Node Execution Pool bound to a project/directory rule
// (or to the supervisor's project/rule / execution.topology ProjectRoute.DefaultPool) when session
// routing is enabled.
func (s *Service) routedPoolForWork(ctx context.Context, machine, cwd, supervisor string) string {
	cfg, rules := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	if !cfg.Enabled {
		return ""
	}
	canon := s.canonical(strings.TrimSpace(machine))
	cwd = strings.TrimSpace(cwd)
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
		for _, p := range cfg.Projects {
			if p.Enabled && p.MasterID == sup && p.DefaultPoolID != "" {
				if pool := pickValidNodePool(p.DefaultPoolID); pool != "" {
					return pool
				}
			}
		}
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
	routingCfg, _ := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	titles, _ := s.conversationTitles()
	pnames, pok := s.projectNames(ctx)
	projByLead := make(map[string]RoutingProject, len(routingCfg.Projects))
	for _, p := range routingCfg.Projects {
		if p.MasterID != "" {
			projByLead[p.MasterID] = p
		}
	}
	s.directions.mu.Lock()
	loaded := s.directionsLocked(ctx)
	out := make([]routedLeaderSummary, 0, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main || slices.Contains(routingCfg.archivedManagers, id) {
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
		proj, hasProj := projByLead[id]
		if name == "" {
			name = cmp.Or(proj.Name, short(id))
		}
		isGeneral := id == routingCfg.GeneralMasterID
		var esc []string
		if isGeneral && len(routingCfg.GeneralEscalations) > 0 {
			esc = slices.Clone(routingCfg.GeneralEscalations)
		} else if hasProj && len(proj.EscalationTargets) > 0 {
			esc = slices.Clone(proj.EscalationTargets)
		} else if custom := routingCfg.MasterEscalations[id]; len(custom) > 0 {
			esc = slices.Clone(custom)
		} else if cfg.Main != "" {
			esc = []string{cfg.Main}
		}
		item := routedLeaderSummary{
			ID:                id,
			Name:              name,
			MachineID:         cfg.MachineID,
			EscalationTargets: esc,
			IsGeneral:         isGeneral,
		}
		if hasProj {
			item.ProjectID = proj.ID
			item.ProjectName = proj.Name
			item.Folders = slices.Clone(proj.Folders)
			if proj.Description != "" {
				item.Notes = proj.Description
			}
		}
		if d != nil {
			if d.MachineID != "" {
				item.MachineID = d.MachineID
			}
			item.Project = d.Project
			if item.Notes == "" {
				item.Notes = clip(oneLine(d.Notes), 200)
			}
			item.Ended = d.EndedAt != nil
		}
		out = append(out, item)
	}
	s.directions.mu.Unlock()
	return out
}

// isScheduledTitle detects legacy or system-prefixed scheduled routine conversation titles
// (e.g. "1202 | 定时 | ...", "1202 | Routine | ...", "1202 | 定期 | ...").
func isScheduledTitle(title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "| 定时 |") ||
		strings.Contains(lower, "| 定期 |") ||
		strings.Contains(lower, "| routine |") ||
		strings.Contains(lower, "| scheduled |") ||
		strings.HasPrefix(lower, "定时 |") ||
		strings.HasPrefix(lower, "routine |")
}

// isRoutineOrAutomatedConversation returns (isRoutine, isAutomatedNonHuman) for a side assistant conversation.
// Scheduled task runs (OriginTask, task RunSessionID/LastSessionID, or "| 定时 |" title) belong under
// Project Masters or the General Master, NEVER in the human-facing Assistants or promotable Candidates lists.
func isRoutineOrAutomatedConversation(c proto.Session, title string, origins map[string]convOrigin, taskRunSessions map[string]string) (isRoutine bool, isAutomated bool) {
	if _, ok := taskRunSessions[c.SessionID]; ok {
		return true, true
	}
	origin := c.Origin
	if origin == "" && origins != nil {
		if rec, ok := origins[c.SessionID]; ok {
			origin = rec.Origin
		}
	}
	switch origin {
	case OriginTask:
		return true, true
	case OriginInbox, OriginSpawned, OriginExtension, OriginLarkAgent:
		return false, true
	}
	if isScheduledTitle(title) || isScheduledTitle(c.Title) {
		return true, true
	}
	return false, false
}

func (s *Service) taskRunSessionIndex(ctx context.Context) ([]Task, map[string]string) {
	tasks := s.tasksView(ctx, nil)
	bySession := make(map[string]string, len(tasks)*2)
	for _, t := range tasks {
		if t.RunSessionID != "" {
			bySession[t.RunSessionID] = t.ID
		}
		if t.LastSessionID != "" {
			bySession[t.LastSessionID] = t.ID
		}
	}
	return tasks, bySession
}

// routedAssistantNodesAndCandidates lists:
//  1. assistants: Main conversation + genuine human-created non-leader side Assistant conversations
//     (strictly excluding scheduled task runs, inbox AI twins, spawned agents, and extension chats).
//  2. candidates: existing genuine non-leader side Assistant conversations promotable to Project Master.
//  3. routineRuns: live/recent scheduled-run assistant conversations so they can be routed to Project
//     Masters or the General Master instead of masquerading as Assistants.
func (s *Service) routedAssistantNodesAndCandidates(ctx context.Context, origins map[string]convOrigin, taskRunSessions map[string]string) ([]routedAssistantNode, []routedCandidateConversation, []struct {
	machine string
	sess    proto.Session
	title   string
	taskID  string
}) {
	cfg := s.settings(ctx)
	titles, _ := s.conversationTitles()
	assistants := make([]routedAssistantNode, 0, 4)
	candidates := make([]routedCandidateConversation, 0, 8)
	var routineRuns []struct {
		machine string
		sess    proto.Session
		title   string
		taskID  string
	}
	seen := map[string]bool{}
	if cfg.Main != "" {
		mainName := strings.TrimSpace(titles[cfg.Main].title)
		if mainName == "" {
			mainName = "Main"
		}
		assistants = append(assistants, routedAssistantNode{
			ID:        cfg.Main,
			Name:      mainName,
			MachineID: cfg.mainRouteMachine(),
			IsMain:    true,
		})
		seen[cfg.Main] = true
	}
	machines := make([]string, 0, 2)
	for _, mid := range []string{cfg.MachineID, cfg.MainMachineID} {
		mid = strings.TrimSpace(mid)
		if mid != "" && !slices.Contains(machines, mid) {
			machines = append(machines, mid)
		}
	}
	if len(machines) == 0 {
		return assistants, candidates, routineRuns
	}
	type sideRow struct {
		machine string
		sess    proto.Session
	}
	var sides []sideRow
	for _, mid := range machines {
		list, err := s.sessions(ctx, mid)
		if err != nil {
			continue
		}
		for _, c := range list {
			if !c.Assistant || c.IsDeleted() || c.Archived || c.SessionID == "" {
				continue
			}
			if c.SessionID == cfg.Main || c.SessionID == cfg.BackgroundSupervisor || spaceOf(c) != "" {
				continue
			}
			sides = append(sides, sideRow{machine: mid, sess: c})
		}
	}
	slices.SortFunc(sides, func(a, b sideRow) int {
		return b.sess.UpdatedAt.Compare(a.sess.UpdatedAt)
	})
	for _, row := range sides {
		c := row.sess
		title := strings.TrimSpace(cmp.Or(titles[c.SessionID].title, agentLabel(c), short(c.SessionID)))
		isRoutine, isAutomated := isRoutineOrAutomatedConversation(c, title, origins, taskRunSessions)
		if isRoutine {
			if !seen[c.SessionID] {
				seen[c.SessionID] = true
				routineRuns = append(routineRuns, struct {
					machine string
					sess    proto.Session
					title   string
					taskID  string
				}{
					machine: row.machine,
					sess:    c,
					title:   title,
					taskID:  taskRunSessions[c.SessionID],
				})
			}
			continue
		}
		if isAutomated {
			continue
		}
		if !seen[c.SessionID] && !slices.Contains(cfg.Leaders, c.SessionID) {
			seen[c.SessionID] = true
			assistants = append(assistants, routedAssistantNode{
				ID:        c.SessionID,
				Name:      title,
				MachineID: row.machine,
			})
			if len(candidates) < 30 {
				candidates = append(candidates, routedCandidateConversation{
					ID:        c.SessionID,
					Title:     title,
					MachineID: row.machine,
					UpdatedAt: c.UpdatedAt,
				})
			}
		}
	}
	return assistants, candidates, routineRuns
}

func (s *Service) resolveRoutineOwnership(ctx context.Context, snap *sessionRoutingSnapshot, keyID, machine, cwd, sourceSessionID string) (assignedTarget, projID, projName, dirID, dirName string, isGeneral bool, esc []string, source, reason string) {
	resolveTarget := func(target, label string) bool {
		if target == "" {
			return false
		}
		if target == generalMasterTargetKey {
			if genID := snap.cfg.GeneralMasterID; genID != "" && snap.activeLeaders[genID] {
				dirID = genID
				dirName = cmp.Or(snap.leaderNames[genID], short(genID))
				isGeneral = true
				esc = snap.escalationsForMaster(genID)
				source = RouteSourceRoutineAssigned
				reason = fmt.Sprintf("%s -> general master %s", label, dirName)
				return true
			}
			source = RouteSourceRoutineAssigned
			reason = label + " -> general master (not started yet; fallback main)"
			return true
		}
		if p, ok := snap.projectsByID[target]; ok {
			projID, projName = p.ID, p.Name
			if p.MasterID != "" && snap.activeLeaders[p.MasterID] {
				dirID = p.MasterID
				dirName = cmp.Or(snap.leaderNames[p.MasterID], p.Name, short(p.MasterID))
				esc = snap.escalationsForMaster(p.MasterID)
				source = RouteSourceRoutineAssigned
				reason = fmt.Sprintf("%s -> project %q", label, p.Name)
				return true
			}
			source = RouteSourceRoutineAssigned
			reason = fmt.Sprintf("%s -> project %q (master pending)", label, p.Name)
			return true
		}
		if snap.activeLeaders[target] {
			dirID = target
			dirName = cmp.Or(snap.leaderNames[target], short(target))
			if p, ok := snap.projectByLead[target]; ok {
				projID, projName = p.ID, p.Name
			}
			isGeneral = target == snap.cfg.GeneralMasterID
			esc = snap.escalationsForMaster(target)
			source = RouteSourceRoutineAssigned
			reason = fmt.Sprintf("%s -> master %s", label, dirName)
			return true
		}
		return false
	}

	// 1. Explicit assignment in cfg.TaskAssignments.
	if target := strings.TrimSpace(snap.cfg.TaskAssignments[keyID]); target != "" {
		assignedTarget = target
		if resolveTarget(target, "assigned explicitly") {
			return
		}
	}
	// 2. Scheduled from an active Project Master conversation directly.
	if sourceSessionID != "" && snap.activeLeaders[sourceSessionID] {
		if resolveTarget(sourceSessionID, "scheduled inside master conversation") {
			return
		}
	}
	// 3. Working directory matches a Project or folder rule.
	if strings.TrimSpace(cwd) != "" && len(snap.sortedRules) > 0 {
		canon := s.canonical(machine)
		home, homeReal := s.resolveMachineHomes(ctx, canon, "", "")
		for _, r := range snap.sortedRules {
			if canon != "" && r.MachineID != sessionRouteMachineAll && s.canonical(r.MachineID) != canon {
				continue
			}
			if proto.DirPatternMatchedOn(cwd, home, homeReal, []string{r.Pattern}) == "" {
				continue
			}
			if r.ProjectID != "" {
				projID, projName = r.ProjectID, r.ProjectName
			}
			if r.DirectionID != "" && snap.activeLeaders[r.DirectionID] {
				dirID = r.DirectionID
				dirName = cmp.Or(snap.leaderNames[dirID], projName, short(dirID))
				isGeneral = dirID == snap.cfg.GeneralMasterID
				esc = snap.escalationsForMaster(dirID)
				source = RouteSourceProject
				if projName != "" {
					reason = fmt.Sprintf("matched project %q folder %s", projName, r.Pattern)
				} else {
					reason = fmt.Sprintf("matched folder rule %s", r.Pattern)
				}
				return
			}
			break
		}
	}
	// 4. Dedicated General / Unassigned Master catches routines outside any project.
	if genID := snap.cfg.GeneralMasterID; genID != "" && snap.activeLeaders[genID] {
		dirID = genID
		dirName = cmp.Or(snap.leaderNames[genID], short(genID))
		isGeneral = true
		esc = snap.escalationsForMaster(genID)
		source = RouteSourceGeneralMaster
		reason = fmt.Sprintf("unprojectized routine; routed to general master %s", dirName)
		return
	}
	source = RouteSourceMain
	reason = "unprojectized routine; routed to main (no general master set)"
	return
}

func formatTaskScheduleSummary(t Task) string {
	switch t.Repeat {
	case repeatDaily:
		if t.Time != "" {
			return "daily " + t.Time
		}
		return "daily"
	case repeatInterval:
		if t.EveryMinutes > 0 {
			return fmt.Sprintf("every %dm", t.EveryMinutes)
		}
		return "interval"
	case repeatCron:
		return cmp.Or(t.CronText, t.Cron, "cron")
	default:
		return "once"
	}
}

type routedSessionRow struct {
	MachineID         string                       `json:"machine_id"`
	SessionID         string                       `json:"session_id"`
	Title             string                       `json:"title"`
	Cwd               string                       `json:"cwd,omitempty"`
	State             string                       `json:"state"`
	IsRoutine         bool                         `json:"is_routine,omitempty"`
	ProjectID         string                       `json:"project_id,omitempty"`
	ProjectName       string                       `json:"project_name,omitempty"`
	DirectionID       string                       `json:"direction_id"`
	DirectionName     string                       `json:"direction_name,omitempty"`
	IsGeneralMaster   bool                         `json:"is_general_master,omitempty"`
	ReportTo          []string                     `json:"report_to,omitempty"`
	EscalationTargets []string                     `json:"escalation_targets,omitempty"`
	DefaultPool       string                       `json:"default_pool,omitempty"`
	Source            string                       `json:"source"`
	MatchedRuleID     string                       `json:"matched_rule_id,omitempty"`
	MatchedPattern    string                       `json:"matched_pattern,omitempty"`
	MatchReason       string                       `json:"match_reason,omitempty"`
	HiddenFromMain    bool                         `json:"hidden_from_main"`
	Classification    *SessionTriageClassification `json:"classification,omitempty"`
}

func (s *Service) listRoutedSessions(ctx context.Context) []routedSessionRow {
	snap := s.newSessionRoutingSnapshot(ctx)
	rows := make([]routedSessionRow, 0)
	for _, m := range s.sessionRoutingInventory(ctx, snap, s.devices(ctx)) {
		for _, c := range m.sessions {
			if c.Assistant || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			if s.excludedByContextDirFilterOn(ctx, m.ID, m.Home, m.HomeReal, c) {
				continue
			}
			res := s.resolveSessionRouteWith(ctx, snap, m.ID, m.Home, m.HomeReal, c)
			escalate := res.Classification != nil && res.Classification.Action == TriageActionEscalateMain
			reportsMain := snap.settings.Main != "" && slices.Contains(res.ReportTo, snap.settings.Main)
			hidden := snap.cfg.Enabled && snap.cfg.HideRoutedFromMain && res.DirectionID != "" && !escalate && !reportsMain
			rows = append(rows, routedSessionRow{
				MachineID:         m.ID,
				SessionID:         c.SessionID,
				Title:             agentLabel(c),
				Cwd:               c.Cwd,
				State:             c.FoldedState(),
				ProjectID:         res.ProjectID,
				ProjectName:       res.ProjectName,
				DirectionID:       res.DirectionID,
				DirectionName:     res.DirectionName,
				IsGeneralMaster:   res.IsGeneralMaster,
				ReportTo:          res.ReportTo,
				EscalationTargets: res.EscalationTargets,
				DefaultPool:       res.DefaultPool,
				Source:            res.Source,
				MatchedRuleID:     res.MatchedRuleID,
				MatchedPattern:    res.MatchedPattern,
				MatchReason:       res.MatchReason,
				HiddenFromMain:    hidden,
				Classification:    res.Classification,
			})
		}
	}
	// Also include active/recent scheduled-run conversations so users can observe & reassign them.
	_, taskRunSessions := s.taskRunSessionIndex(ctx)
	_, _, routineRuns := s.routedAssistantNodesAndCandidates(ctx, snap.origins, taskRunSessions)
	for _, rr := range routineRuns {
		assignKey := cmp.Or(rr.taskID, rr.sess.SessionID)
		_, projID, projName, dirID, dirName, isGen, esc, src, reason := s.resolveRoutineOwnership(ctx, snap, assignKey, rr.machine, rr.sess.Cwd, "")
		rows = append(rows, routedSessionRow{
			MachineID:         rr.machine,
			SessionID:         rr.sess.SessionID,
			Title:             rr.title,
			Cwd:               rr.sess.Cwd,
			State:             rr.sess.FoldedState(),
			IsRoutine:         true,
			ProjectID:         projID,
			ProjectName:       projName,
			DirectionID:       dirID,
			DirectionName:     dirName,
			IsGeneralMaster:   isGen,
			EscalationTargets: esc,
			Source:            src,
			MatchReason:       reason,
		})
	}
	return rows
}

func (s *Service) masterStartState(key string) *routingMasterStartState {
	s.sessionRouting.startMu.Lock()
	defer s.sessionRouting.startMu.Unlock()
	if s.sessionRouting.masterStarts == nil {
		return nil
	}
	st := s.sessionRouting.masterStarts[key]
	if st == nil {
		return nil
	}
	cp := *st
	return &cp
}

func (s *Service) setMasterStartState(key string, st *routingMasterStartState) {
	s.sessionRouting.startMu.Lock()
	if s.sessionRouting.masterStarts == nil {
		s.sessionRouting.masterStarts = map[string]*routingMasterStartState{}
	}
	if st == nil {
		delete(s.sessionRouting.masterStarts, key)
	} else {
		cp := *st
		s.sessionRouting.masterStarts[key] = &cp
	}
	s.sessionRouting.startMu.Unlock()
}

func (s *Service) routingResponsePayload(ctx context.Context, cfg SessionRoutingConfig, canWrite bool) map[string]any {
	snap := s.newSessionRoutingSnapshot(ctx)
	cfg = snap.cfg
	apiPools, nodePools := s.routingPoolSummaries(ctx)
	leaders := s.activeRoutedLeaders(ctx)
	leaderByID := make(map[string]routedLeaderSummary, len(leaders))
	for _, l := range leaders {
		leaderByID[l.ID] = l
	}

	tasks, taskRunSessions := s.taskRunSessionIndex(ctx)
	assistants, candidates, routineRuns := s.routedAssistantNodesAndCandidates(ctx, snap.origins, taskRunSessions)

	// Build routines list (configured scheduled tasks + live scheduled-run conversations).
	routines := make([]routedRoutineRow, 0, len(tasks)+len(routineRuns))
	seenRoutineIDs := map[string]bool{}
	routineCountByProj := map[string]int{}
	routineCountByDir := map[string]int{}
	for _, t := range tasks {
		assigned, projID, projName, dirID, dirName, isGen, esc, src, reason := s.resolveRoutineOwnership(ctx, snap, t.ID, cmp.Or(t.ExecutionMachineID, t.MachineID), t.Cwd, t.SessionID)
		routines = append(routines, routedRoutineRow{
			ID:                t.ID,
			Kind:              "task",
			Title:             t.label(),
			MachineID:         cmp.Or(t.ExecutionMachineID, t.MachineID),
			SessionID:         cmp.Or(t.RunSessionID, t.LastSessionID, t.SessionID),
			Cwd:               t.Cwd,
			Schedule:          formatTaskScheduleSummary(t),
			Enabled:           t.Enabled,
			State:             cmp.Or(t.LastStatus, "scheduled"),
			UpdatedAt:         t.LastRun,
			AssignedTarget:    assigned,
			ProjectID:         projID,
			ProjectName:       projName,
			DirectionID:       dirID,
			DirectionName:     dirName,
			IsGeneralMaster:   isGen,
			EscalationTargets: esc,
			Source:            src,
			MatchReason:       reason,
		})
		seenRoutineIDs[t.ID] = true
		if projID != "" {
			routineCountByProj[projID]++
		}
		if dirID != "" {
			routineCountByDir[dirID]++
		}
	}
	for _, rr := range routineRuns {
		if rr.taskID != "" && seenRoutineIDs[rr.taskID] {
			continue
		}
		assigned, projID, projName, dirID, dirName, isGen, esc, src, reason := s.resolveRoutineOwnership(ctx, snap, rr.sess.SessionID, rr.machine, rr.sess.Cwd, "")
		routines = append(routines, routedRoutineRow{
			ID:                rr.sess.SessionID,
			Kind:              "run",
			Title:             rr.title,
			MachineID:         rr.machine,
			SessionID:         rr.sess.SessionID,
			Cwd:               rr.sess.Cwd,
			Enabled:           true,
			State:             rr.sess.FoldedState(),
			UpdatedAt:         rr.sess.UpdatedAt,
			AssignedTarget:    assigned,
			ProjectID:         projID,
			ProjectName:       projName,
			DirectionID:       dirID,
			DirectionName:     dirName,
			IsGeneralMaster:   isGen,
			EscalationTargets: esc,
			Source:            src,
			MatchReason:       reason,
		})
		if projID != "" {
			routineCountByProj[projID]++
		}
		if dirID != "" {
			routineCountByDir[dirID]++
		}
	}

	treeProjectRecords := make(map[string]assistantwire.ProjectRecord)
	if cfg.treeProjects {
		if records, err := s.projectStore().ListProjects(ctx); err == nil {
			for _, record := range records {
				treeProjectRecords[string(record.ID)] = record
			}
		}
	}
	// Build enriched project views (configured RoutingProjects + any legacy active leader not yet wrapped in a project).
	projects := make([]routedProjectView, 0, len(cfg.Projects)+len(leaders))
	coveredLeaders := map[string]bool{}
	if cfg.GeneralMasterID != "" {
		coveredLeaders[cfg.GeneralMasterID] = true
	}
	for _, p := range cfg.Projects {
		if p.MasterID != "" {
			coveredLeaders[p.MasterID] = true
		}
		status := "unassigned"
		masterErr := ""
		masterName := ""
		masterMachine := ""
		var managerSession string
		var manager *assistantwire.ProjectManager
		if cfg.treeProjects {
			if record, ok := treeProjectRecords[p.ID]; ok {
				manager = s.projectManagerRecord(ctx, record).Manager
				masterName, masterMachine = manager.Name, manager.MachineID.String()
				managerSession = manager.SessionID.String()
				status = string(manager.State)
				if manager.State == assistantwire.ProjectManagerRunning {
					status = "ready"
				}
			}
		} else if p.MasterID != "" && snap.activeLeaders[p.MasterID] {
			status = "ready"
			if l, ok := leaderByID[p.MasterID]; ok {
				masterName = l.Name
				masterMachine = l.MachineID
			} else {
				masterName = cmp.Or(snap.leaderNames[p.MasterID], short(p.MasterID))
			}
		} else if st := s.masterStartState(p.ID); st != nil {
			status = st.Status
			masterErr = st.Error
		}
		effEsc := slices.Clone(p.EscalationTargets)
		if len(effEsc) == 0 && p.MasterID != "" {
			effEsc = snap.escalationsForMaster(p.MasterID)
		} else if len(effEsc) == 0 && snap.settings.Main != "" {
			effEsc = []string{snap.settings.Main}
		}
		projects = append(projects, routedProjectView{
			RoutingProject:       p,
			Manager:              manager,
			MasterName:           masterName,
			MasterSessionID:      managerSession,
			MasterMachineID:      masterMachine,
			MasterStatus:         status,
			MasterError:          masterErr,
			EffectiveEscalations: effEsc,
			RoutineCount:         routineCountByProj[p.ID] + routineCountByDir[p.MasterID],
		})
	}
	if !cfg.treeProjects {
		for _, l := range leaders {
			if coveredLeaders[l.ID] {
				continue
			}
			var folders []string
			poolID := ""
			var reportTo []string
			for _, r := range cfg.Rules {
				if r.DirectionID == l.ID {
					if !slices.Contains(folders, r.Pattern) {
						folders = append(folders, r.Pattern)
					}
					if poolID == "" && r.PoolID != "" {
						poolID = r.PoolID
					}
					for _, rt := range r.ReportTo {
						if !slices.Contains(reportTo, rt) {
							reportTo = append(reportTo, rt)
						}
					}
				}
			}
			projects = append(projects, routedProjectView{
				RoutingProject: RoutingProject{
					ID:                "lead_" + l.ID,
					Name:              l.Name,
					Description:       l.Notes,
					MachineID:         sessionRouteMachineAll,
					Folders:           folders,
					MasterID:          l.ID,
					DefaultPoolID:     poolID,
					EscalationTargets: l.EscalationTargets,
					ReportTo:          reportTo,
					Enabled:           true,
				},
				MasterName:           l.Name,
				MasterMachineID:      l.MachineID,
				MasterStatus:         "ready",
				EffectiveEscalations: l.EscalationTargets,
				RoutineCount:         routineCountByDir[l.ID],
				Derived:              true,
			})
		}
	}

	// Build General / Unassigned Master view.
	genView := routedGeneralMasterView{
		ID:                cfg.GeneralMasterID,
		Status:            "unassigned",
		EscalationTargets: slices.Clone(cfg.GeneralEscalations),
	}
	if len(genView.EscalationTargets) == 0 && snap.settings.Main != "" {
		genView.EscalationTargets = []string{snap.settings.Main}
	}
	if cfg.GeneralMasterID != "" && snap.activeLeaders[cfg.GeneralMasterID] {
		genView.Status = "ready"
		if l, ok := leaderByID[cfg.GeneralMasterID]; ok {
			genView.Name = l.Name
			genView.MachineID = l.MachineID
		} else {
			genView.Name = cmp.Or(snap.leaderNames[cfg.GeneralMasterID], short(cfg.GeneralMasterID))
		}
		genView.RoutineCount = routineCountByDir[cfg.GeneralMasterID]
	} else if st := s.masterStartState(generalMasterTargetKey); st != nil {
		genView.Status = st.Status
		genView.Error = st.Error
	}

	cfg.LegacyRuleOrder = nil
	return map[string]any{
		"config":         cfg,
		"projects":       projects,
		"general_master": genView,
		"leaders":        leaders,
		"assistants":     assistants,
		"candidates":     candidates,
		"routines":       routines,
		"api_pools":      apiPools,
		"node_pools":     nodePools,
		"can_write":      canWrite,
		"project_tree":   cfg.treeProjects,
	}
}

type createRoutingMasterRequest struct {
	ProjectID         string   `json:"project_id,omitempty"`
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	ConversationID    string   `json:"conversation_id,omitempty"`
	IsGeneral         bool     `json:"is_general,omitempty"`
	StartNow          *bool    `json:"start_now,omitempty"`
	PoolID            string   `json:"pool_id,omitempty"`
	MachineID         string   `json:"machine_id,omitempty"`
	Pattern           string   `json:"pattern,omitempty"`
	Folders           []string `json:"folders,omitempty"`
	Notes             string   `json:"notes,omitempty"`
	EscalationTargets []string `json:"escalation_targets,omitempty"`
	ReportTo          []string `json:"report_to,omitempty"`
}

func (s *Service) startGeneralMasterAsync(name, description, notes, poolID string, escTargets []string) {
	key := generalMasterTargetKey
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	fail := func(err error) {
		s.logf("routing master async start %s: %v", key, err)
		s.setMasterStartState(key, &routingMasterStartState{
			Status:    "error",
			Error:     err.Error(),
			StartedAt: time.Now().UTC(),
		})
	}

	cfg := s.settings(ctx)
	if cfg.MachineID == "" {
		fail(errors.New("assistant machine is not configured"))
		return
	}

	var initPrompt string
	isZH := strings.HasPrefix(strings.ToLower(string(s.lang(ctx))), "zh")
	if isZH {
		initPrompt = fmt.Sprintf("你是「%s」（无项目/通用统一主管），负责承接不属于具体项目的散落会话与通用定时巡检任务，自行督办、答疑与收敛噪音；仅在需要主人拍板、跨项目冲突或高风险动作时升级给上级助理。", name)
	} else {
		initPrompt = fmt.Sprintf("You are %q, the General Master for unprojectized sessions and standalone scheduled routines. Triage, supervise, and answer routine questions; escalate to upper assistants only for owner decisions, cross-project conflicts, or high-risk actions.", name)
	}
	if extra := strings.TrimSpace(cmp.Or(description, notes)); extra != "" {
		initPrompt += "\n\n" + extra
	}

	startParams := StartParams{
		Text:      initPrompt,
		MachineID: cfg.MachineID,
		Origin:    OriginUser,
	}
	if poolID != "" {
		if ep, ok := s.lookupEffectivePool(ctx, poolID); ok && ep.config.Kind == proto.ExecutionPoolNode {
			if res, rerr := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool:            poolID,
				StickyMachine:   cfg.MachineID,
				AllowedMachines: []string{cfg.MachineID},
			}, s.lang(ctx)); rerr == nil && res.Verdict.Level != proto.CombinationBlocked {
				startParams.Launcher = res.Launcher
				startParams.Model = cmp.Or(res.Verdict.WireModel, res.Spec.Model)
				startParams.Effort = cmp.Or(res.Verdict.WireEffort, res.Spec.Effort)
				startParams.ServiceTier = res.Speed
			}
		}
	}

	sess, serr := s.Start(ctx, startParams)
	if serr != nil {
		fail(fmt.Errorf("start general master conversation: %w", serr))
		return
	}
	convID := sess.SessionID
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if c, ok := s.session(ctx, cfg.MachineID, convID); ok && c.Assistant {
			break
		}
		select {
		case <-ctx.Done():
			fail(ctx.Err())
			return
		case <-time.After(150 * time.Millisecond):
		}
	}

	if _, err := s.makeDirection(ctx, convID, "", "", name); err != nil {
		fail(err)
		return
	}
	if noteText := strings.TrimSpace(cmp.Or(notes, description)); noteText != "" {
		if _, _, nerr := s.setCurrentDirectionNotes(ctx, convID, noteText, nil); nerr != nil {
			s.logf("routing master %s notes: %v", short(convID), nerr)
		}
	}

	routingCfg, _ := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	routingCfg.Projects, routingCfg.Rules = nil, nil
	routingCfg.GeneralMasterID = convID
	if len(escTargets) > 0 {
		routingCfg.GeneralEscalations, _ = cleanTargetIDList(escTargets, convID)
	}
	if _, err := s.SetSessionRoutingConfig(ctx, routingCfg); err != nil {
		fail(err)
		return
	}
	s.setMasterStartState(key, &routingMasterStartState{
		Status:    "ready",
		SessionID: convID,
		StartedAt: time.Now().UTC(),
	})
}

// createOrPromoteRoutingMaster creates or updates a Project (or the General Master)
// without blocking on startup. Projects receive a bound identity immediately; an
// explicit request to start the Unsorted manager can launch asynchronously.
func (s *Service) createOrPromoteRoutingMaster(ctx context.Context, req createRoutingMasterRequest) (*leaderView, SessionRoutingConfig, string, error) {
	name := clip(oneLine(strings.TrimSpace(req.Name)), directionNameMost)
	description := clip(strings.TrimSpace(cmp.Or(req.Description, req.Notes)), 300)
	convID := strings.TrimSpace(req.ConversationID)
	projID := strings.TrimSpace(req.ProjectID)

	if req.IsGeneral && name == "" {
		name = "通用主管"
	}
	if convID == "" && name == "" && projID == "" {
		return nil, SessionRoutingConfig{}, "", errors.New("project or master name is required")
	}
	poolID := strings.TrimSpace(req.PoolID)
	if poolID != "" && !validPoolID(poolID) {
		return nil, SessionRoutingConfig{}, "", fmt.Errorf("invalid pool_id %q", req.PoolID)
	}

	rawFolders := slices.Clone(req.Folders)
	if p := strings.TrimSpace(req.Pattern); p != "" && !slices.Contains(rawFolders, p) {
		rawFolders = append(rawFolders, p)
	}
	var folders []string
	for _, rawF := range rawFolders {
		f := strings.TrimSpace(rawF)
		if f == "" {
			continue
		}
		cleaned, ok := proto.CleanDirPattern(f)
		if !ok || !proto.ValidDirPattern(cleaned) {
			return nil, SessionRoutingConfig{}, "", fmt.Errorf("invalid pattern %q: use a path or glob starting with / or ~/, or a folder name glob starting with *", rawF)
		}
		if !slices.Contains(folders, cleaned) {
			folders = append(folders, cleaned)
		}
	}

	machineID := strings.TrimSpace(req.MachineID)
	if machineID == "" {
		machineID = sessionRouteMachineAll
	}
	escTargets, err := cleanTargetIDList(req.EscalationTargets, convID)
	if err != nil {
		return nil, SessionRoutingConfig{}, "", err
	}
	reportTo, err := cleanTargetIDList(req.ReportTo, convID)
	if err != nil {
		return nil, SessionRoutingConfig{}, "", err
	}

	startNow := true
	if req.StartNow != nil {
		startNow = *req.StartNow
	}

	routingCfg, _ := s.projectRoutingView(ctx, s.sessionRoutingConfig(ctx))
	var view *leaderView
	masterStatus := "unassigned"

	// 1. If promoting/binding an existing conversation, promote synchronously (fast DB write, no process spawn).
	if convID != "" && projID != "" && !req.IsGeneral {
		for _, p := range routingCfg.Projects {
			if p.ID == projID && p.MasterID != convID {
				return nil, routingCfg, "", i18n.Err("project.manager_bound")
			}
		}
	}
	if convID != "" {
		v, merr := s.makeDirection(ctx, convID, "", "", name)
		if merr != nil {
			return nil, SessionRoutingConfig{}, "", merr
		}
		view = v
		if description != "" {
			if _, _, nerr := s.setCurrentDirectionNotes(ctx, convID, description, nil); nerr != nil {
				s.logf("routing master %s notes: %v", short(convID), nerr)
			}
		}
		masterStatus = "ready"
	}

	// 2. General / Unassigned Master branch.
	if req.IsGeneral {
		routingCfg.Projects, routingCfg.Rules = nil, nil
		if convID != "" {
			routingCfg.GeneralMasterID = convID
			if len(escTargets) > 0 {
				routingCfg.GeneralEscalations, _ = cleanTargetIDList(escTargets, convID)
			}
			s.setMasterStartState(generalMasterTargetKey, nil)
		} else {
			if len(escTargets) > 0 {
				routingCfg.GeneralEscalations = escTargets
			}
			if startNow {
				if s.settings(ctx).MachineID == "" {
					return nil, SessionRoutingConfig{}, "", errors.New("assistant machine is not configured")
				}
				masterStatus = "starting"
				s.setMasterStartState(generalMasterTargetKey, &routingMasterStartState{
					Status:    "starting",
					StartedAt: time.Now().UTC(),
				})
				go s.startGeneralMasterAsync(name, description, req.Notes, poolID, escTargets)
			}
		}
		saved, serr := s.SetSessionRoutingConfig(ctx, routingCfg)
		if serr != nil {
			return view, routingCfg, masterStatus, serr
		}
		return view, saved, masterStatus, nil
	}

	// 3. First-class Project branch (create or update existing project).
	idx := -1
	if projID != "" {
		for i := range routingCfg.Projects {
			if routingCfg.Projects[i].ID == projID {
				idx = i
				break
			}
		}
	}

	var proj RoutingProject
	if idx >= 0 {
		proj = routingCfg.Projects[idx]
		if name != "" {
			proj.Name = name
		}
		if description != "" {
			proj.Description = description
		}
		if len(folders) > 0 {
			for _, f := range folders {
				if !slices.Contains(proj.Folders, f) {
					proj.Folders = append(proj.Folders, f)
				}
			}
		}
		if poolID != "" {
			proj.DefaultPoolID = poolID
		}
		if len(escTargets) > 0 {
			proj.EscalationTargets = escTargets
		}
		if len(reportTo) > 0 {
			proj.ReportTo = reportTo
		}
		if convID != "" {
			proj.MasterID = convID
		}
		proj.Enabled = true
		routingCfg.Projects[idx] = proj
	} else {
		if name == "" && view != nil {
			name = cmp.Or(view.Name, view.Title, short(convID))
		}
		proj = RoutingProject{
			ID:                cmp.Or(projID, slugProjectID(name, len(routingCfg.Projects))),
			Name:              name,
			Description:       description,
			MachineID:         machineID,
			Folders:           folders,
			MasterID:          convID,
			DefaultPoolID:     poolID,
			EscalationTargets: escTargets,
			ReportTo:          reportTo,
			Enabled:           true,
		}
		routingCfg.Projects = append(routingCfg.Projects, proj)
		idx = len(routingCfg.Projects) - 1
	}

	if convID != "" && len(escTargets) > 0 {
		if routingCfg.MasterEscalations == nil {
			routingCfg.MasterEscalations = map[string][]string{}
		}
		routingCfg.MasterEscalations[convID], _ = cleanTargetIDList(escTargets, convID)
	}

	routingCfg.Rules = nil
	saved, serr := s.setSessionRoutingConfig(ctx, routingCfg, true)
	if serr != nil {
		return view, routingCfg, masterStatus, serr
	}
	// The project already owns its manager. Opening, messaging, or a report
	// starts a process if needed.
	if convID == "" {
		masterStatus = "not_started"
	}
	return view, saved, masterStatus, nil
}

func (s *Service) sessionRoutingRoutes() {
	s.handle("GET "+sessionRoutingRoute, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := s.repairProjectRouting(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		cfg := s.sessionRoutingConfig(ctx)
		apierr.WriteJSON(w, s.routingResponsePayload(ctx, cfg, fullRole(r)))
	})

	s.handle("PUT "+sessionRoutingRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may change session routing"))
			return
		}
		var in SessionRoutingConfig
		if err := decodeBody(w, r, &in, 256<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		saved, err := s.setSessionRoutingConfig(r.Context(), in, true)
		if err != nil {
			if errors.Is(err, db.ErrProjectConflict) {
				apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
				return
			}
			if _, vErr := cleanSessionRoutingConfig(in); vErr != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, s.routingResponsePayload(r.Context(), saved, true))
	})

	s.handle("POST "+sessionRoutingMastersPath, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may create or promote project masters"))
			return
		}
		var in createRoutingMasterRequest
		if err := decodeBody(w, r, &in, 32<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if err := s.repairProjectRouting(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		view, savedCfg, status, err := s.createOrPromoteRoutingMaster(r.Context(), in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		payload := s.routingResponsePayload(r.Context(), savedCfg, true)
		payload["leader"] = view
		payload["master_status"] = status
		apierr.WriteJSON(w, payload)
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
