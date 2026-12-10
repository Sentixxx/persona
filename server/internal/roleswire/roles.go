package roleswire

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

// Node kinds owned by the roles module.
const (
	NodeKindRole     nodegraphwire.NodeKind = "role"
	NodeKindOrgSpace nodegraphwire.NodeKind = "org_space"
)

// Connection kinds owned or reserved by the roles module.
const (
	ConnRoleReportsTo    nodegraphwire.ConnectionKind = "role_reports_to"
	ConnRoleBindsSession nodegraphwire.ConnectionKind = "role_binds_session"
	ConnRoleInSpace      nodegraphwire.ConnectionKind = "role_in_space"
	ConnSpaceAttachedTo  nodegraphwire.ConnectionKind = "space_attached_to"
	ConnRolePeer         nodegraphwire.ConnectionKind = "role_peer"
	ConnRoleSubscribes   nodegraphwire.ConnectionKind = "role_subscribes"
	ConnRoleCompetesIn   nodegraphwire.ConnectionKind = "role_competes_in"
	ConnRoleJudges       nodegraphwire.ConnectionKind = "role_judges"
	ConnRoleMemberOf     nodegraphwire.ConnectionKind = "role_member_of"
	ConnRoleModerates    nodegraphwire.ConnectionKind = "role_moderates"
)

// Signal kinds owned by the roles module.
const (
	SignalRoleDelegate nodegraphwire.SignalKind = "role.delegate"
	SignalRoleReport   nodegraphwire.SignalKind = "role.report"
	SignalRoleWake     nodegraphwire.SignalKind = "role.wake"
)

// Label keys used by role and organization-space graph nodes.
const (
	LabelScopeKind = "scope_kind"
	LabelScopeID   = "scope_id"
	LabelSlug      = "slug"
	LabelResidency = "residency"
	LabelTopology  = "topology"
	LabelStatus    = "status"
	LabelResident  = "resident"
)

// RoleNodeID builds the canonical graph ID for a role within a scope.
func RoleNodeID(scopeID, roleSlug string) nodegraphwire.NodeID {
	return nodegraphwire.NewNodeID(NodeKindRole, nodegraphwire.ScopeID(strings.TrimSpace(scopeID)), nodegraphwire.EntityID(strings.TrimSpace(roleSlug)))
}

// OrgSpaceNodeID builds the canonical graph ID for a scoped organization space.
func OrgSpaceNodeID(scopeKind ScopeKind, scopeID string) nodegraphwire.NodeID {
	return nodegraphwire.NewNodeID(NodeKindOrgSpace, nodegraphwire.ScopeID(strings.TrimSpace(string(scopeKind))), nodegraphwire.EntityID(strings.TrimSpace(scopeID)))
}

// Named identifier types used across role contracts.
type (
	RoleID    string
	ScopeID   string
	SpaceID   string
	MachineID string
	SessionID string
)

// ScopeKind names the kind of scope that owns a role or organization space.
type ScopeKind string

const ScopeKindProject ScopeKind = "project"

// ProjectManagerRoleSlug is reserved for the coordinator managed by Projects.
const ProjectManagerRoleSlug = "project-manager"

// RuntimeState is the reported state of a role's bound session.
type RuntimeState string

const (
	RuntimeStarting   RuntimeState = "starting"
	RuntimeOffline    RuntimeState = "offline"
	RuntimeHibernated RuntimeState = "hibernated"
)

// SessionAvailability distinguishes a session that can be used from one whose absence is confirmed.
type SessionAvailability string

const (
	SessionUnavailable SessionAvailability = "unavailable"
	SessionLive        SessionAvailability = "live"
	SessionGone        SessionAvailability = "gone"
)

// RoleResidency describes whether a role has a continuously resident session or starts on demand.
type RoleResidency string

const (
	RoleResidencyResident RoleResidency = "resident"
	RoleResidencyOnDemand RoleResidency = "on_demand"
)

// Valid reports whether r is a supported role residency.
func (r RoleResidency) Valid() bool {
	return r == RoleResidencyResident || r == RoleResidencyOnDemand
}

// RoleStatus is a role's lifecycle state.
type RoleStatus string

const (
	RoleStatusActive   RoleStatus = "active"
	RoleStatusPaused   RoleStatus = "paused"
	RoleStatusArchived RoleStatus = "archived"
)

// Valid reports whether s is a supported role status.
func (s RoleStatus) Valid() bool {
	return s == RoleStatusActive || s == RoleStatusPaused || s == RoleStatusArchived
}

// TopologyKind describes how roles in a space relate to one another.
type TopologyKind string

const (
	TopologyHierarchy   TopologyKind = "hierarchy"
	TopologySwarm       TopologyKind = "swarm"
	TopologyCompetition TopologyKind = "competition"
	TopologyGroup       TopologyKind = "group"
)

// Valid reports whether t is a supported topology kind.
func (t TopologyKind) Valid() bool {
	switch t {
	case TopologyHierarchy, TopologySwarm, TopologyCompetition, TopologyGroup:
		return true
	default:
		return false
	}
}

// RoleCapabilities is the capability set a role can exercise within its policy ceiling.
type RoleCapabilities struct {
	CanSpawn          bool `json:"can_spawn"`
	CanDelegate       bool `json:"can_delegate"`
	AllowWrite        bool `json:"allow_write"`
	AllowOutbound     bool `json:"allow_outbound"`
	MaxActiveChildren int  `json:"max_active_children"`
}

// RolePolicyCeiling is the maximum tree policy a role can grant to its descendants.
type RolePolicyCeiling struct {
	AllowWrite        bool `json:"allow_write"`
	AllowOutbound     bool `json:"allow_outbound"`
	MaxDepth          int  `json:"max_depth"`
	MaxActiveChildren int  `json:"max_active_children"`
	MaxTreeActive     int  `json:"max_tree_active"`
}

// RoleSpec is the configurable definition of a role.
type RoleSpec struct {
	ScopeKind      ScopeKind                     `json:"scope_kind"`
	ScopeID        ScopeID                       `json:"scope_id"`
	Slug           string                        `json:"slug"`
	Name           string                        `json:"name"`
	Description    string                        `json:"description,omitempty"`
	Charter        string                        `json:"charter,omitempty"`
	Archetype      string                        `json:"archetype,omitempty"`
	Residency      RoleResidency                 `json:"residency"`
	Status         RoleStatus                    `json:"status"`
	MaxInstances   int                           `json:"max_instances,omitempty"`
	RulebookSlugs  []string                      `json:"rulebook_slugs,omitempty"`
	Skills         []string                      `json:"skills,omitempty"`
	MCPServers     []string                      `json:"mcp_servers,omitempty"`
	LaunchSettings *assistantwire.LeaderSettings `json:"launch_settings,omitempty"`
	WorkspaceMode  string                        `json:"workspace_mode,omitempty"`
	PolicyCeiling  *RolePolicyCeiling            `json:"policy_ceiling,omitempty"`
	Capabilities   RoleCapabilities              `json:"capabilities"`
	ReportsTo      RoleID                        `json:"reports_to,omitempty"`
	VisibleRoles   []RoleID                      `json:"visible_roles,omitempty"`
	SpaceID        SpaceID                       `json:"space_id,omitempty"`
	LockedRoot     bool                          `json:"locked_root,omitempty"`
}

// RoleRecord is a role definition and its current session binding.
type RoleRecord struct {
	ID              RoleID       `json:"id"`
	Spec            RoleSpec     `json:"spec"`
	BoundSessionKey string       `json:"bound_session_key,omitempty"`
	BoundMachineID  MachineID    `json:"bound_machine_id,omitempty"`
	BoundSessionID  SessionID    `json:"bound_session_id,omitempty"`
	RuntimeState    RuntimeState `json:"runtime_state,omitempty"`
	Revision        int64        `json:"revision"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// OrgSpaceSpec defines one topology space within an external or local scope.
type OrgSpaceSpec struct {
	ScopeKind         ScopeKind    `json:"scope_kind"`
	ScopeID           ScopeID      `json:"scope_id"`
	Name              string       `json:"name"`
	Topology          TopologyKind `json:"topology"`
	CoordinatorRoleID RoleID       `json:"coordinator_role_id,omitempty"`
	ExternalScopeRef  string       `json:"external_scope_ref,omitempty"`
}

// RoleContextBlock is the topology and role guidance supplied to a role session.
type RoleContextBlock struct {
	RoleID        RoleID        `json:"role_id"`
	Slug          string        `json:"slug"`
	Name          string        `json:"name"`
	Charter       string        `json:"charter,omitempty"`
	Residency     RoleResidency `json:"residency"`
	Topology      TopologyKind  `json:"topology"`
	Superior      *RoleRef      `json:"superior,omitempty"`
	Subordinates  []RoleRef     `json:"subordinates,omitempty"`
	Peers         []RoleRef     `json:"peers,omitempty"`
	RulebookSlugs []string      `json:"rulebook_slugs,omitempty"`
}

// RoleRef is a compact role identity used in role topology projections.
type RoleRef struct {
	ID              RoleID        `json:"id"`
	Slug            string        `json:"slug"`
	Name            string        `json:"name"`
	Residency       RoleResidency `json:"residency"`
	Status          RoleStatus    `json:"status"`
	BoundSessionKey string        `json:"bound_session_key,omitempty"`
}

// ScopeClient is the optional host-to-roles integration boundary.
type ScopeClient interface {
	EnsureOrgSpace(ctx context.Context, spec OrgSpaceSpec) error
	EnsureRootRole(ctx context.Context, spec RoleSpec) error
	ListRolesByScope(ctx context.Context, scopeKind ScopeKind, scopeID ScopeID) ([]RoleRecord, error)
	RetireScopeRoles(ctx context.Context, scopeKind ScopeKind, scopeID ScopeID) error
}

// ScopeOpener opens a registered role through the Roles module's normal lifecycle.
type ScopeOpener interface {
	OpenRole(context.Context, RoleID) (RoleRecord, error)
}

// ValidateRoleSlug validates a role slug using the node graph name grammar.
func ValidateRoleSlug(raw string) (string, error) {
	slug := strings.TrimSpace(raw)
	if !nodegraphwire.ValidName(slug) {
		return "", fmt.Errorf("invalid role slug %q", raw)
	}
	return slug, nil
}

// ValidateScopeID validates a scope identifier using the node graph name grammar.
func ValidateScopeID(raw string) (ScopeID, error) {
	scopeID := strings.TrimSpace(raw)
	if !nodegraphwire.ValidName(scopeID) {
		return "", fmt.Errorf("invalid scope id %q", raw)
	}
	return ScopeID(scopeID), nil
}

// ValidateRoleWorkspace checks the workspace modes supported by role conversations.
func ValidateRoleWorkspace(spec RoleSpec) error {
	switch mode := strings.TrimSpace(spec.WorkspaceMode); mode {
	case "", "shared_ro":
		return nil
	case "isolated_worktree":
		return fmt.Errorf("role %q needs an isolated worktree, which Assistant launches cannot enforce", spec.Slug)
	default:
		return fmt.Errorf("unsupported workspace mode %q for role %q", mode, spec.Slug)
	}
}

// ValidateRoleSpec validates the identifying and required lifecycle fields of a role definition.
func ValidateRoleSpec(spec RoleSpec) error {
	if !nodegraphwire.ValidName(strings.TrimSpace(string(spec.ScopeKind))) {
		return fmt.Errorf("invalid scope kind %q", spec.ScopeKind)
	}
	if _, err := ValidateScopeID(string(spec.ScopeID)); err != nil {
		return err
	}
	if _, err := ValidateRoleSlug(spec.Slug); err != nil {
		return err
	}
	if strings.TrimSpace(spec.Name) == "" {
		return fmt.Errorf("role name is required")
	}
	if !spec.Residency.Valid() {
		return fmt.Errorf("invalid role residency %q", spec.Residency)
	}
	if !spec.Status.Valid() {
		return fmt.Errorf("invalid role status %q", spec.Status)
	}
	if spec.MaxInstances < 0 {
		return fmt.Errorf("max instances cannot be negative")
	}
	return nil
}

// Role routes.
const (
	RouteRoleList     = "GET /api/v1/roles"
	RouteRoleCreate   = "POST /api/v1/roles"
	RouteRoleGet      = "GET /api/v1/roles/{scope}/{slug}"
	RouteRoleUpdate   = "PUT /api/v1/roles/{scope}/{slug}"
	RouteRoleDelete   = "DELETE /api/v1/roles/{scope}/{slug}"
	RouteRoleOpen     = "POST /api/v1/roles/{scope}/{slug}/open"
	RouteRoleMessage  = "POST /api/v1/roles/{scope}/{slug}/message"
	RouteRoleTopology = "GET /api/v1/roles/topology"
)
