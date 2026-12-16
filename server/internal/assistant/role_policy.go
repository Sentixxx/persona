package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rolecap"
	"github.com/nwverse/persona/server/internal/rolecap/rolecapadapt"
)

// Role presets (docs/assistant/role-presets.md): one evaluator for every conversation role. The owner assigns a
// built-in preset to a conversation role (main, leader, background, ordinary) in the tool visibility settings, and may
// override the leader's for one project. The main chat and a project's leader are then the same assistant under two
// presets and two scopes: rolePolicyOf resolves the caller's policy, roleToolRefusal decides each Persona tool call
// with it, roleVisibleTools hides what it denies, and putWorkspaceExec tells the node the local execution level the
// process starts with (node/role_exec.go). A role without an assignment keeps exactly the checks it had before presets
// existed (projectToolRefusal and the rest of the chain), so nothing changes for an owner who configures none.

// roleCheckedKey marks a call whose role policy was already decided on its way in (mcpCallWithOrigin), so Service.tool
// does not decide, or ask the owner, a second time.
type roleCheckedKey struct{}

func withRoleChecked(ctx context.Context, machine, session, tool string) context.Context {
	return context.WithValue(ctx, roleCheckedKey{}, machine+"\x00"+session+"\x00"+tool)
}

func roleChecked(ctx context.Context, machine, session, tool string) bool {
	checked, _ := ctx.Value(roleCheckedKey{}).(string)
	return checked != "" && checked == machine+"\x00"+session+"\x00"+tool
}

// roleAssignment is the stored assignment for one caller, and the project it is scoped to ("" for global).
func roleAssignmentRecord(a assistantwire.RolePresetAssignment, project string) rolecapadapt.Record {
	return rolecapadapt.Record{Preset: a.Preset, Domains: a.Domains, Exec: a.WorkspaceExec, Project: project}
}

// roleCeiling is what every assignment other than the main chat's may reach: the main chat's own policy when it has
// one, else the global assistant preset. A child role never holds more than the role it works for.
func roleCeiling(policy *assistantwire.ToolVisibilityPolicies) (rolecap.Policy, error) {
	main, ok := policy.RolePresets[assistantwire.ToolRoleMain]
	if !ok {
		main = assistantwire.RolePresetAssignment{Preset: "global_assistant"}
	}
	ceiling, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(main, ""))
	if err != nil {
		return ceiling, fmt.Errorf("role preset for main: %w", err)
	}
	return ceiling, nil
}

// normalizeRolePresets checks every assignment when the owner saves the settings: known words, and no assignment
// above its ceiling (roleCeiling). A project override is checked in its project's scope.
func normalizeRolePresets(policy *assistantwire.ToolVisibilityPolicies) error {
	if len(policy.RolePresets) == 0 && len(policy.ProjectRolePresets) == 0 {
		return nil
	}
	ceiling, err := roleCeiling(policy)
	if err != nil {
		return err
	}
	roles := make([]string, 0, len(policy.RolePresets))
	for role := range policy.RolePresets {
		if !role.Valid() {
			return fmt.Errorf("unknown conversation role %q", role)
		}
		roles = append(roles, string(role))
	}
	slices.Sort(roles)
	for _, role := range roles {
		if role == string(assistantwire.ToolRoleMain) {
			continue // the ceiling itself, restored above
		}
		child, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(policy.RolePresets[assistantwire.ToolVisibilityRole(role)], ""))
		if err != nil {
			return fmt.Errorf("role preset for %s: %w", role, err)
		}
		if err := rolecapadapt.Delegate(ceiling, child); err != nil {
			return fmt.Errorf("role preset for %s exceeds the main chat's: %w", role, err)
		}
	}
	projects := make([]string, 0, len(policy.ProjectRolePresets))
	for id := range policy.ProjectRolePresets {
		if strings.TrimSpace(id) != id || id == "" {
			return fmt.Errorf("invalid project id %q in project role presets", id)
		}
		projects = append(projects, id)
	}
	slices.Sort(projects)
	for _, id := range projects {
		child, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(policy.ProjectRolePresets[id], id))
		if err != nil {
			return fmt.Errorf("role preset for project %s: %w", id, err)
		}
		if err := rolecapadapt.Delegate(ceiling, child); err != nil {
			return fmt.Errorf("role preset for project %s exceeds the main chat's: %w", id, err)
		}
		if leader, ok := policy.RolePresets[assistantwire.ToolRoleLeader]; ok {
			// A project's override narrows the leader assignment; it never widens it.
			parent, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(leader, id))
			if err != nil {
				return fmt.Errorf("role preset for leader: %w", err)
			}
			if err := rolecapadapt.Delegate(parent, child); err != nil {
				return fmt.Errorf("role preset for project %s exceeds the leader's: %w", id, err)
			}
		}
	}
	return nil
}

// errRolePolicyUnavailable is the cached settings being rewritten or unreadable. rolePolicyNow then reads the stored
// settings instead; putWorkspaceExec does the same.
var errRolePolicyUnavailable = errors.New("role policy unavailable")

// rolePolicyNow is rolePolicyOf that never lets a settings change through: while the cached settings are rewritten it
// decides with the stored ones, so a check that read the old settings and one that runs during the save agree. A store
// that cannot be read refuses with the visibility check's own words, the refusal every call path gave that state.
func (s *Service) rolePolicyNow(ctx context.Context, machine, session string) (callerRolePolicy, error) {
	caller, err := s.rolePolicyOf(ctx, machine, session)
	if !errors.Is(err, errRolePolicyUnavailable) {
		return caller, err
	}
	stored, err := s.readToolVisibility(ctx)
	if err != nil {
		return callerRolePolicy{}, i18n.Err("assistant-tool_visibility.refused")
	}
	return s.rolePolicyIn(ctx, stored, machine, session)
}

// callerRolePolicy is a caller's resolved role policy: its preset word for messages, and whether one is assigned.
type callerRolePolicy struct {
	policy     rolecap.Policy
	preset     string
	configured bool
}

// rolePolicyOf resolves the role policy of the conversation session on machine. configured is false when no preset is
// assigned to its role: the caller then keeps the checks it had before. An error (settings unreadable, a role that
// cannot be told) fails closed at the caller.
func (s *Service) rolePolicyOf(ctx context.Context, machine, session string) (callerRolePolicy, error) {
	policy, ok := s.toolVisibilityPolicies(ctx)
	if !ok || policy == nil {
		return callerRolePolicy{}, errRolePolicyUnavailable
	}
	return s.rolePolicyIn(ctx, policy, machine, session)
}

// rolePolicyIn is rolePolicyOf under the settings policy.
func (s *Service) rolePolicyIn(ctx context.Context, policy *assistantwire.ToolVisibilityPolicies, machine, session string) (callerRolePolicy, error) {
	if len(policy.RolePresets) == 0 && len(policy.ProjectRolePresets) == 0 {
		return callerRolePolicy{}, nil
	}
	if machine == "" || session == "" {
		return callerRolePolicy{}, nil // the hub's own calls carry no conversation; they are not a role's
	}
	role, known := s.toolVisibilityRole(ctx, machine, session)
	if !known {
		return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
	}
	assignment, assigned := policy.RolePresets[role]
	project, override := "", false
	if role == assistantwire.ToolRoleLeader && s.projects() != nil {
		if id, leads := s.projects().LeaderProjectID(ctx, machine, session); leads {
			if id == "" && (assigned || len(policy.ProjectRolePresets) > 0) {
				// It manages a project node no stored project anchors: neither its scope nor an override can be told.
				return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
			}
			project = id
			if a, ok := policy.ProjectRolePresets[id]; ok {
				assignment, assigned, override = a, true, true
			}
		}
	}
	if !assigned {
		return callerRolePolicy{}, nil
	}
	resolved, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(assignment, project))
	if err != nil {
		return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
	}
	if leader, ok := policy.RolePresets[assistantwire.ToolRoleLeader]; override && ok {
		base, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(leader, project))
		if err != nil {
			return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
		}
		resolved = resolved.Meet(base) // a project's override never widens the leader assignment
	}
	if role != assistantwire.ToolRoleMain {
		ceiling, err := roleCeiling(policy)
		if err != nil {
			return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
		}
		resolved = resolved.Meet(ceiling) // never more than the main chat's, whatever was stored
	}
	return callerRolePolicy{policy: resolved, preset: assignment.Preset, configured: true}, nil
}

// roleTargetProjects are the projects a call names in its arguments: project_id, project or parent_id, and id for the
// project tools that take the project's own id. None: the call acts in the caller's own scope.
func roleTargetProjects(tool string, args json.RawMessage) []string {
	var target struct {
		ProjectID any `json:"project_id"`
		Project   any `json:"project"`
		ParentID  any `json:"parent_id"`
		ID        any `json:"id"`
	}
	if len(args) == 0 || json.Unmarshal(args, &target) != nil {
		return nil
	}
	named := []any{target.ProjectID, target.Project, target.ParentID}
	if tool == projectUpdateTool {
		named = append(named, target.ID)
	}
	var out []string
	for _, v := range named {
		if id, ok := v.(string); ok && strings.TrimSpace(id) != "" && !slices.Contains(out, strings.TrimSpace(id)) {
			out = append(out, strings.TrimSpace(id))
		}
	}
	return out
}

// roleDecision is the strictest effect the caller's policy gives tool over every project the call names (its own
// scope when it names none), and the project that set it.
func roleDecision(caller callerRolePolicy, tool string, args json.RawMessage) (effect, project string) {
	effect = rolecapadapt.ToolEffect(caller.policy, tool, "").Effect
	rank := map[string]int{"deny": 0, "ask_owner": 1, "allow": 2}
	for _, target := range roleTargetProjects(tool, args) {
		if e := rolecapadapt.ToolEffect(caller.policy, tool, target).Effect; rank[e] < rank[effect] {
			effect, project = e, target
		}
	}
	return effect, project
}

// roleToolDomain is the word of the capability domain a tool belongs to, for messages.
func roleToolDomain(name string) string {
	tool, failure := kitoutcome.Unpack(rolecapadapt.Tool(name))
	if failure != nil {
		return "outward"
	}
	return rolecapadapt.DomainWord(tool).Domain
}

// roleToolRefusal is the role gate of a Persona tool call: the caller's preset decides it when one is assigned (deny
// refuses, ask_owner asks the owner on the phone first), and the project rules every conversation in a project keeps
// (projectToolRefusal) apply after it either way. The refusal tells the model which domain and role refused the call
// and what it can do instead, so it can correct itself once instead of retrying.
func (s *Service) roleToolRefusal(ctx context.Context, machine, session, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if !roleChecked(ctx, machine, session, name) {
		if res, refused := s.rolePresetRefusal(ctx, machine, session, name, args); refused {
			return res, true
		}
	}
	if err := s.projectToolRefusal(ctx, machine, session, name); err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true), true
	}
	return proto.ToolResult{}, false
}

// rolePresetRefusal is the preset part of roleToolRefusal alone, for a path that has a conversation's identity but
// never ran the project rules for it (an Agent's call the node attributes to a conversation only for visibility).
// An approval is decided again once the owner answers: a policy saved while the card waited still holds.
func (s *Service) rolePresetRefusal(ctx context.Context, machine, session, name string, args json.RawMessage) (proto.ToolResult, bool) {
	lang := s.lang(ctx)
	refusal := func(err error) (proto.ToolResult, bool) {
		return proto.TextResult(i18n.Localize(err, lang), true), true
	}
	caller, err := s.rolePolicyNow(ctx, machine, session)
	if err != nil {
		return refusal(err)
	}
	if !caller.configured {
		return proto.ToolResult{}, false
	}
	effect, project := roleDecision(caller, name, args)
	domain := roleToolDomain(name)
	if effect == "ask_owner" {
		allowed, err := s.confirmRoleAction(ctx, machine, session, name, domain, caller.preset, args)
		if err != nil {
			return refusal(i18n.Err("assistant-role_policy.ask_failed", i18n.Args{"tool": name}))
		}
		if !allowed {
			return refusal(i18n.Err("assistant-role_policy.ask_declined", i18n.Args{"tool": name}))
		}
		if caller, err = s.rolePolicyNow(ctx, machine, session); err != nil {
			return refusal(err)
		}
		if !caller.configured {
			return proto.ToolResult{}, false
		}
		if effect, project = roleDecision(caller, name, args); effect != "deny" {
			return proto.ToolResult{}, false // still allowed, or still the owner's call, which they just made
		}
	}
	if effect != "deny" {
		return proto.ToolResult{}, false
	}
	key := "assistant-role_policy.refused"
	if project != "" {
		key = "assistant-role_policy.refused_scope"
	}
	return refusal(i18n.Err(key, i18n.Args{"tool": name, "domain": domain, "preset": caller.preset, "project": project}))
}

// roleDenial is the refusal when the caller's preset denies tool outright, nil otherwise: for a path that carries out
// a call already decided (and, for ask_owner, approved) on its way in, which must not ask again.
func (s *Service) roleDenial(ctx context.Context, machine, session, name string) error {
	caller, err := s.rolePolicyNow(ctx, machine, session)
	if err != nil {
		return errors.New(i18n.Localize(err, s.lang(ctx)))
	}
	if !caller.configured || rolecapadapt.ToolEffect(caller.policy, name, "").Effect != "deny" {
		return nil
	}
	return errors.New(i18n.T(s.lang(ctx), "assistant-role_policy.refused", i18n.Args{"tool": name, "domain": roleToolDomain(name), "preset": caller.preset}))
}

// roleVisibleTools drops the tools the caller's preset denies in its own scope from a discovered list. ask_owner tools
// stay listed: the call asks the owner. A caller whose role cannot be told sees none.
func (s *Service) roleVisibleTools(ctx context.Context, machine, session string, tools []proto.Tool) []proto.Tool {
	caller, err := s.rolePolicyOf(ctx, machine, session)
	if err != nil {
		return []proto.Tool{}
	}
	if !caller.configured {
		return tools
	}
	return slices.DeleteFunc(tools, func(t proto.Tool) bool {
		return rolecapadapt.ToolEffect(caller.policy, compat.MCPToolIdentity(t.Name), "").Effect == "deny"
	})
}

// confirmRoleAction asks the owner on the phone whether the conversation may make this call its role leaves to them.
// One card per exact proposal: a repeat while it waits joins it, and an allowed one goes again without a card for a
// while (outboundOnce).
func (s *Service) confirmRoleAction(ctx context.Context, machine, session, tool, domain, preset string, input json.RawMessage) (bool, error) {
	key := outboundKey(session, tool, "role_policy", domain, preset, string(input))
	allowed, _, err := s.outbound.confirm(ctx, key, func() (bool, string, error) {
		now := time.Now().UTC()
		ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: tool,
			Summary:   i18n.T(s.lang(ctx), "assistant-role_policy.ask_summary", i18n.Args{"tool": tool, "domain": domain, "preset": preset}),
			ToolInput: input, SessionTitle: "Persona", CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
			OwnerProposal: true, Reason: "only_owner_knows: the conversation's role leaves this action to the owner"}
		if c, ok := s.session(ctx, machine, session); ok {
			ix.Cwd = c.Cwd
		}
		r, err := s.ask(withCard(ctx, cardSecretForm), ix)
		if err != nil {
			return false, "", err
		}
		return validInternalAnswer(ix, r), r.Outcome(), nil
	})
	return allowed, err
}

// putWorkspaceExec attests the local execution level of the conversation's role preset on a send to its node, and
// clears whatever a caller put there. No preset (or a caller the hub cannot place right now) sends nothing: the node
// then starts the tool list it always had, and the per-call gate above still decides every Persona tool.
func (s *Service) putWorkspaceExec(ctx context.Context, machine, session string, p map[string]any) {
	delete(p, "workspace_exec")
	// A decided level is always sent, "" for none: the node then tells "no preset" from "no decision" (an older manager,
	// or an answer that carries none), and keeps a conversation's saved level only for the latter.
	policy, ok := s.toolVisibilityPolicies(ctx)
	if !ok || policy == nil {
		// While the settings are rewritten, the stored settings still say the level: a process starts once, with it.
		stored, err := s.readToolVisibility(ctx)
		if err != nil {
			return
		}
		policy = stored
	}
	if session != "" {
		caller, err := s.rolePolicyIn(ctx, policy, machine, session)
		switch {
		case err != nil:
		case caller.configured:
			p["workspace_exec"] = rolecapadapt.ExecWord(caller.policy).Exec
		default:
			p["workspace_exec"] = ""
		}
		return
	}
	// A new conversation: the main chat when it starts as one, else an ordinary one until the manager makes it
	// something else.
	role := assistantwire.ToolRoleOrdinary
	if main, _ := p["is_main"].(bool); main {
		role = assistantwire.ToolRoleMain
	}
	a, assigned := policy.RolePresets[role]
	if !assigned {
		p["workspace_exec"] = ""
		return
	}
	resolved, err := rolecapadapt.RestorePolicy(roleAssignmentRecord(a, ""))
	if err != nil {
		return
	}
	if ceiling, err := roleCeiling(policy); err == nil {
		p["workspace_exec"] = rolecapadapt.ExecWord(resolved.Meet(ceiling)).Exec
	}
}

// roleAllowsWithoutAsking says whether the caller's preset lets it call tool in its own scope with no owner card: a
// check that must not ask (a listing, an automatic read) treats ask_owner as no.
func (s *Service) roleAllowsWithoutAsking(ctx context.Context, machine, session, name string) bool {
	caller, err := s.rolePolicyOf(ctx, machine, session)
	if err != nil {
		return false
	}
	return !caller.configured || rolecapadapt.ToolEffect(caller.policy, name, "").Effect == "allow"
}
