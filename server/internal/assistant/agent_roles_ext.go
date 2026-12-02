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
)

// Pluggable Agent Role extension (Remi-aligned, simplified):
//
// A Role is a declarative runtime bundle injected at session launch time:
//   - Extra AGENTS.md instructions (role duties, boundaries, quality bar)
//   - Specific Skills and MCP server references (credentials stay outside prompts/workspaces)
//   - Optional default Execution Pool and workspace mode (isolated_worktree | shared_ro)
//
// Two visibility scopes:
//   - "global": shared across every Project folder.
//   - "project": scoped to a single project_id, visible only inside that Project folder,
//     and overrides any global role with the same name (case-insensitive) or id.
//
// Core primitives remain decoupled: when no role is selected, Issue dispatch falls back
// cleanly to Project Master or direct Execution Pool launch.

const (
	agentRolesSettingKey = "assistant.agent_roles"

	roleScopeGlobal  = "global"
	roleScopeProject = "project"

	roleWorkspaceWorktree = "isolated_worktree"
	roleWorkspaceSharedRO = "shared_ro"

	maxStoredAgentRoles = 128
)

type agentRoleRecord struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	Scope         string    `json:"scope"` // global | project
	ProjectID     string    `json:"project_id,omitempty"`
	AgentsMD      string    `json:"agents_md,omitempty"`
	Skills        []string  `json:"skills,omitempty"`
	MCPServers    []string  `json:"mcp_servers,omitempty"`
	PoolID        string    `json:"pool_id,omitempty"`
	WorkspaceMode string    `json:"workspace_mode,omitempty"` // isolated_worktree | shared_ro
	Builtin       bool      `json:"builtin,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type agentRolesBook struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	loaded  bool
	gen     uint64
	roles   map[string]agentRoleRecord // keyed by role id
}

func builtinGlobalAgentRoles() []agentRoleRecord {
	return []agentRoleRecord{
		{
			ID:            "role_developer",
			Name:          "Developer",
			Description:   "Implements features and fixes in an isolated git worktree with tests.",
			Scope:         roleScopeGlobal,
			AgentsMD:      "Role: Developer.\n- Work in an isolated worktree and keep diffs minimal, tested, and focused on the Issue acceptance criteria.\n- Summarize changed files and verification results when ready for review.",
			WorkspaceMode: roleWorkspaceWorktree,
			Builtin:       true,
		},
		{
			ID:            "role_reviewer",
			Name:          "Reviewer",
			Description:   "Read-only code review for correctness, regressions, and edge cases.",
			Scope:         roleScopeGlobal,
			AgentsMD:      "Role: Code Reviewer (read-only).\n- Do not modify repository files.\n- Audit correctness, security boundaries, race conditions, and missing test coverage.",
			WorkspaceMode: roleWorkspaceSharedRO,
			Builtin:       true,
		},
		{
			ID:            "role_researcher",
			Name:          "Researcher",
			Description:   "Read-only codebase exploration and technical design analysis.",
			Scope:         roleScopeGlobal,
			AgentsMD:      "Role: Researcher (read-only).\n- Explore code and documentation to answer questions with file-backed evidence.\n- Separate verified facts from recommendations.",
			WorkspaceMode: roleWorkspaceSharedRO,
			Builtin:       true,
		},
	}
}

func cleanStringList(in []string, limit int) []string {
	var out []string
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func cloneAgentRole(r agentRoleRecord) agentRoleRecord {
	cp := r
	cp.Skills = slices.Clone(r.Skills)
	cp.MCPServers = slices.Clone(r.MCPServers)
	return cp
}

func (s *Service) storedAgentRolesMap(ctx context.Context) map[string]agentRoleRecord {
	s.agentRoles.mu.RLock()
	if s.agentRoles.loaded {
		out := make(map[string]agentRoleRecord, len(s.agentRoles.roles))
		for k, v := range s.agentRoles.roles {
			out[k] = cloneAgentRole(v)
		}
		s.agentRoles.mu.RUnlock()
		return out
	}
	gen := s.agentRoles.gen
	s.agentRoles.mu.RUnlock()

	loaded := map[string]agentRoleRecord{}
	if st := s.store(); st != nil {
		var decoded map[string]agentRoleRecord
		if found, err := st.Setting(ctx, agentRolesSettingKey, &decoded); err == nil && found && decoded != nil {
			loaded = decoded
		}
	}

	s.agentRoles.mu.Lock()
	if !s.agentRoles.loaded && s.agentRoles.gen == gen {
		s.agentRoles.roles = loaded
		s.agentRoles.loaded = true
	}
	out := make(map[string]agentRoleRecord, len(s.agentRoles.roles))
	for k, v := range s.agentRoles.roles {
		out[k] = cloneAgentRole(v)
	}
	s.agentRoles.mu.Unlock()
	return out
}

func (s *Service) saveAgentRolesMap(ctx context.Context, roles map[string]agentRoleRecord) error {
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, agentRolesSettingKey, roles); err != nil {
			return err
		}
	}
	s.agentRoles.mu.Lock()
	cp := make(map[string]agentRoleRecord, len(roles))
	for k, v := range roles {
		cp[k] = cloneAgentRole(v)
	}
	s.agentRoles.roles = cp
	s.agentRoles.loaded = true
	s.agentRoles.gen++
	s.agentRoles.mu.Unlock()
	return nil
}

// visibleRolesForProject returns (globalRoles, projectRoles, effectiveRoles) for projectID.
// Project-scoped roles are visible only in their own project and override global roles
// with the same ID or case-insensitive name.
func (s *Service) visibleRolesForProject(ctx context.Context, projectID string) ([]agentRoleRecord, []agentRoleRecord, []agentRoleRecord) {
	pid := strings.TrimSpace(projectID)
	stored := s.storedAgentRolesMap(ctx)

	globalByID := map[string]agentRoleRecord{}
	for _, b := range builtinGlobalAgentRoles() {
		globalByID[b.ID] = b
	}
	var projectRoles []agentRoleRecord
	for _, r := range stored {
		if r.Scope == roleScopeProject {
			if pid != "" && r.ProjectID == pid {
				projectRoles = append(projectRoles, cloneAgentRole(r))
			}
			continue
		}
		globalByID[r.ID] = cloneAgentRole(r)
	}

	globalRoles := make([]agentRoleRecord, 0, len(globalByID))
	for _, r := range globalByID {
		globalRoles = append(globalRoles, r)
	}

	sortRoles := func(list []agentRoleRecord) {
		slices.SortFunc(list, func(a, b agentRoleRecord) int {
			if a.Builtin != b.Builtin {
				if a.Builtin {
					return 1
				}
				return -1
			}
			if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	sortRoles(projectRoles)
	sortRoles(globalRoles)

	// Merge effective list: project roles first, then global roles not overridden by ID or name.
	overriddenID := map[string]bool{}
	overriddenName := map[string]bool{}
	effective := make([]agentRoleRecord, 0, len(projectRoles)+len(globalRoles))
	for _, pr := range projectRoles {
		overriddenID[pr.ID] = true
		overriddenName[strings.ToLower(strings.TrimSpace(pr.Name))] = true
		effective = append(effective, pr)
	}
	for _, gr := range globalRoles {
		if overriddenID[gr.ID] || overriddenName[strings.ToLower(strings.TrimSpace(gr.Name))] {
			continue
		}
		effective = append(effective, gr)
	}
	return globalRoles, projectRoles, effective
}

// resolveAgentRole looks up roleID within the visibility scope of projectID.
// A project-scoped role from a different project is never returned.
func (s *Service) resolveAgentRole(ctx context.Context, projectID, roleID string) (agentRoleRecord, bool) {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return agentRoleRecord{}, false
	}
	_, _, effective := s.visibleRolesForProject(ctx, projectID)
	for _, r := range effective {
		if r.ID == roleID {
			return r, true
		}
	}
	return agentRoleRecord{}, false
}

// formatRoleInjectionBlock renders the Role's extra AGENTS.md + Skills + MCP context block
// for session launch injection without modifying repository files.
func formatRoleInjectionBlock(role agentRoleRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n--- Agent Role Profile: %s (%s) ---\n", role.Name, role.Scope)
	if strings.TrimSpace(role.AgentsMD) != "" {
		b.WriteString(strings.TrimSpace(role.AgentsMD))
		b.WriteString("\n")
	}
	if len(role.Skills) > 0 {
		fmt.Fprintf(&b, "Required Skills: %s\n", strings.Join(role.Skills, ", "))
	}
	if len(role.MCPServers) > 0 {
		fmt.Fprintf(&b, "Allowed MCP Servers: %s\n", strings.Join(role.MCPServers, ", "))
	}
	if role.WorkspaceMode == roleWorkspaceSharedRO {
		b.WriteString("Workspace Mode: read-only (shared_ro) — do not modify repository files or commit.\n")
	}
	b.WriteString("--- End Agent Role Profile ---\n")
	return b.String()
}

func (s *Service) agentRoleRoutes() {
	// GET /api/v1/roles?project_id=<id>
	s.handle("GET /api/v1/roles", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		pid := strings.TrimSpace(r.URL.Query().Get("project_id"))
		globalRoles, projectRoles, effective := s.visibleRolesForProject(ctx, pid)
		if projectRoles == nil {
			projectRoles = []agentRoleRecord{}
		}
		apierr.WriteJSON(w, map[string]any{
			"project_id":      pid,
			"global_roles":    globalRoles,
			"project_roles":   projectRoles,
			"effective_roles": effective,
			"can_write":       fullRole(r),
		})
	})

	// POST /api/v1/roles — create or update a Global or Project-scoped Role.
	s.handle("POST /api/v1/roles", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may manage agent roles"))
			return
		}
		ctx := r.Context()
		var req struct {
			ID            string   `json:"id"`
			Name          string   `json:"name"`
			Description   string   `json:"description"`
			Scope         string   `json:"scope"`
			ProjectID     string   `json:"project_id"`
			AgentsMD      string   `json:"agents_md"`
			Skills        []string `json:"skills"`
			MCPServers    []string `json:"mcp_servers"`
			PoolID        string   `json:"pool_id"`
			WorkspaceMode string   `json:"workspace_mode"`
		}
		if err := decodeBody(w, r, &req, 64<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("role name is required"))
			return
		}
		scope := cmp.Or(strings.TrimSpace(req.Scope), roleScopeGlobal)
		if scope != roleScopeGlobal && scope != roleScopeProject {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid role scope %q (must be global or project)", scope))
			return
		}
		pid := strings.TrimSpace(req.ProjectID)
		if scope == roleScopeProject {
			if pid == "" || pid == projectFolderGeneralID {
				apierr.Write(w, http.StatusBadRequest, errors.New("project_id is required for project-scoped roles"))
				return
			}
			cfg := s.sessionRoutingConfig(ctx)
			if _, ok := s.findRoutingProject(cfg, pid); !ok {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("project %q not found", pid))
				return
			}
		} else {
			pid = ""
		}
		wsMode := cmp.Or(strings.TrimSpace(req.WorkspaceMode), roleWorkspaceWorktree)
		if wsMode != roleWorkspaceWorktree && wsMode != roleWorkspaceSharedRO {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid workspace_mode %q", wsMode))
			return
		}

		s.agentRoles.writeMu.Lock()
		defer s.agentRoles.writeMu.Unlock()
		all := s.storedAgentRolesMap(ctx)
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = "role_" + randomHex(6)
		}
		if _, exists := all[id]; !exists && len(all) >= maxStoredAgentRoles {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("maximum of %d custom roles reached", maxStoredAgentRoles))
			return
		}

		rec := agentRoleRecord{
			ID:            id,
			Name:          name,
			Description:   strings.TrimSpace(req.Description),
			Scope:         scope,
			ProjectID:     pid,
			AgentsMD:      strings.TrimSpace(req.AgentsMD),
			Skills:        cleanStringList(req.Skills, 32),
			MCPServers:    cleanStringList(req.MCPServers, 32),
			PoolID:        strings.TrimSpace(req.PoolID),
			WorkspaceMode: wsMode,
			UpdatedAt:     time.Now().UTC(),
		}
		all[id] = rec
		if err := s.saveAgentRolesMap(ctx, all); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"role": rec})
	})

	// DELETE /api/v1/roles/{id}
	s.handle("DELETE /api/v1/roles/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may delete agent roles"))
			return
		}
		ctx := r.Context()
		id := strings.TrimSpace(r.PathValue("id"))
		s.agentRoles.writeMu.Lock()
		defer s.agentRoles.writeMu.Unlock()
		all := s.storedAgentRolesMap(ctx)
		if _, ok := all[id]; !ok {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("custom role %q not found", id))
			return
		}
		delete(all, id)
		if err := s.saveAgentRolesMap(ctx, all); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"deleted": true, "id": id})
	})
}
