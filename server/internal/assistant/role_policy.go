package assistant

import (
	"context"
	"encoding/json"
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

func withRoleChecked(ctx context.Context, tool string) context.Context {
	return context.WithValue(ctx, roleCheckedKey{}, tool)
}

func roleChecked(ctx context.Context, tool string) bool {
	checked, _ := ctx.Value(roleCheckedKey{}).(string)
	return checked != "" && checked == tool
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
	}
	return nil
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
	if !ok || policy == nil || len(policy.RolePresets) == 0 && len(policy.ProjectRolePresets) == 0 {
		// A store being rewritten fails closed in toolVisibilityRefusal, before this check.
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
	project := ""
	if role == assistantwire.ToolRoleLeader && s.projects() != nil {
		if id, leads := s.projects().LeaderProjectID(ctx, machine, session); leads && id != "" {
			project = id
			if override, ok := policy.ProjectRolePresets[id]; ok {
				assignment, assigned = override, true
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
	if role != assistantwire.ToolRoleMain {
		ceiling, err := roleCeiling(policy)
		if err != nil {
			return callerRolePolicy{}, i18n.Err("assistant-role_policy.unresolved")
		}
		resolved = resolved.Meet(ceiling) // never more than the main chat's, whatever was stored
	}
	return callerRolePolicy{policy: resolved, preset: assignment.Preset, configured: true}, nil
}

// roleTargetProject is the project a call names in its arguments (project_id), "" when it names none: the call then
// acts in the caller's own scope.
func roleTargetProject(args json.RawMessage) string {
	var target struct {
		ProjectID string `json:"project_id"`
	}
	if len(args) == 0 || json.Unmarshal(args, &target) != nil {
		return ""
	}
	return strings.TrimSpace(target.ProjectID)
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
	lang := s.lang(ctx)
	if !roleChecked(ctx, name) {
		caller, err := s.rolePolicyOf(ctx, machine, session)
		if err != nil {
			return proto.TextResult(i18n.Localize(err, lang), true), true
		}
		if caller.configured {
			project := roleTargetProject(args)
			effect := rolecapadapt.ToolEffect(caller.policy, name, project).Effect
			domain := roleToolDomain(name)
			switch effect {
			case "allow":
			case "ask_owner":
				allowed, err := s.confirmRoleAction(ctx, machine, session, name, domain, caller.preset, args)
				if err != nil {
					return proto.TextResult(i18n.Localize(i18n.Err("assistant-role_policy.ask_failed", i18n.Args{"tool": name}), lang), true), true
				}
				if !allowed {
					return proto.TextResult(i18n.Localize(i18n.Err("assistant-role_policy.ask_declined", i18n.Args{"tool": name}), lang), true), true
				}
			default:
				key := "assistant-role_policy.refused"
				if project != "" && rolecapadapt.ToolEffect(caller.policy, name, "").Effect != "deny" {
					key = "assistant-role_policy.refused_scope"
				}
				return proto.TextResult(i18n.Localize(i18n.Err(key, i18n.Args{"tool": name, "domain": domain, "preset": caller.preset, "project": project}), lang), true), true
			}
		}
	}
	if err := s.projectToolRefusal(ctx, machine, session, name); err != nil {
		return proto.TextResult(i18n.Localize(err, lang), true), true
	}
	return proto.ToolResult{}, false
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
	if session == "" {
		return
	}
	if caller, err := s.rolePolicyOf(ctx, machine, session); err == nil && caller.configured {
		p["workspace_exec"] = rolecapadapt.ExecWord(caller.policy).Exec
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
